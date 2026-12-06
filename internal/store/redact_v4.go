package store

import (
	"database/sql"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/UseTrace-SI/trace-brain/internal/embed"
	"github.com/UseTrace-SI/trace-brain/internal/redact"
)

// MigrationLog receives one-line notices from schema migrations, such as how
// many stored memories a redaction upgrade changed. Standard output stays
// reserved for command results and the MCP protocol.
var MigrationLog io.Writer = os.Stderr

// migrateRedactV4 re-applies redaction to stored memories and revisions after
// the redactor adopted trace-cli's rules (redact-v4). Earlier releases kept,
// for example, the password of a URL with an empty user name
// (redis://:password@host). Reads already re-redact, so this removes such
// secrets at rest and from the keyword index. Redaction only adds markers, so
// rows without a newly recognized secret are unchanged. Captured fact
// evidence is immutable and hash-bound; it stays as captured and is
// re-redacted on read. Every fingerprint is then recomputed for the new
// algorithm version.
func migrateRedactV4(tx *sql.Tx) error {
	memories, err := reRedactRows(tx, "memories", true)
	if err != nil {
		return err
	}
	if _, err := reRedactRows(tx, "memory_revisions", false); err != nil {
		return err
	}
	if memories > 0 && MigrationLog != nil {
		fmt.Fprintf(MigrationLog, "trace-brain: re-redacted %d stored memories for the updated redaction rules\n", memories)
	}
	return migrateRefingerprint(tx)
}

// reRedactRows redacts the content and scope of every row of table again, in
// rowid batches, and returns how many rows changed. For memories it also
// refreshes the hashed-word embedding derived from the content.
func reRedactRows(tx *sql.Tx, table string, embeddings bool) (int, error) {
	type row struct {
		rowid          int64
		id             string
		scope, content string
	}
	idColumn := "''"
	if embeddings {
		idColumn = "id"
	}
	r := redact.Redactor{}
	changed := 0
	last := int64(math.MinInt64)
	for {
		// The table and column names are constants of this package.
		rows, err := tx.Query("SELECT rowid,"+idColumn+",scope,content FROM "+table+" WHERE rowid>? ORDER BY rowid LIMIT 500", last)
		if err != nil {
			return 0, err
		}
		batch := []row{}
		for rows.Next() {
			var item row
			var scope, content sql.NullString
			if err := rows.Scan(&item.rowid, &item.id, &scope, &content); err != nil {
				rows.Close()
				return 0, err
			}
			item.scope, item.content = scope.String, content.String
			batch = append(batch, item)
		}
		if err := rows.Close(); err != nil {
			return 0, err
		}
		if err := rows.Err(); err != nil {
			return 0, err
		}
		if len(batch) == 0 {
			return changed, nil
		}
		for _, item := range batch {
			last = item.rowid
			scope, content := r.Text(item.scope), r.Text(item.content)
			if scope == item.scope && content == item.content {
				continue
			}
			if len(content) > maxMemoryContentBytes {
				if content, err = BoundImportedContent(content); err != nil {
					return 0, err
				}
			}
			scope = truncateValidUTF8(scope, maxMemoryScopeBytes)
			if _, err := tx.Exec("UPDATE "+table+" SET scope=?,content=? WHERE rowid=?", scope, content, item.rowid); err != nil {
				return 0, err
			}
			if embeddings {
				if _, err := tx.Exec("UPDATE embeddings SET dim=?,vector=? WHERE memory_id=?", embed.Dim, embed.Encode(embed.Embed(content)), item.id); err != nil {
					return 0, err
				}
			}
			changed++
		}
	}
}

// truncateValidUTF8 cuts s to at most n bytes at a rune boundary.
func truncateValidUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.ToValidUTF8(s[:n], "")
}
