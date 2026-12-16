package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/embed"
	"github.com/UseTrace-SI/trace-brain/internal/platform"
	"github.com/UseTrace-SI/trace-brain/internal/redact"
	"github.com/UseTrace-SI/trace-brain/internal/store"
)

func importTrace(ctx context.Context, out io.Writer, path, agentCmd string, extract bool) error {
	return importTraceTo(ctx, out, dbPath, path, agentCmd, extract)
}

func importTraceTo(ctx context.Context, out io.Writer, targetDB, path, agentCmd string, extract bool) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("opening Trace source: %w", err)
	}
	src, err := sql.Open("sqlite", platform.FileURI(path, "mode=ro&_pragma=busy_timeout(2000)"))
	if err != nil {
		return err
	}
	defer src.Close()
	db, err := openDBAt(targetDB)
	if err != nil {
		return err
	}
	defer closeDB(db)
	var tx *sql.Tx
	if !extract {
		tx, err = db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
	}
	if !extract {
		if _, err := tx.ExecContext(ctx, "CREATE TEMP TABLE IF NOT EXISTS import_seen(kind TEXT,id TEXT,PRIMARY KEY(kind,id)); DELETE FROM import_seen"); err != nil {
			return err
		}
	}
	source := "trace-import"
	if extract {
		source = "agent-extract"
	}
	save := func(kind, entityID, sid, tid, content string) (bool, error) {
		var err error
		if !extract {
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO import_seen VALUES(?,?)", kind, entityID); err != nil {
				return false, err
			}
		}
		if extract {
			content, err = store.RedactImportedContent(content)
		} else {
			// One oversized or malformed history entry must not block every
			// later import; bound it explicitly instead of rejecting it.
			content, err = store.BoundImportedContent(content)
		}
		if err != nil {
			return false, err
		}
		// Fingerprints compare the redacted text with marker digests elided,
		// so a process using an ephemeral marker key (the shared key file is
		// unavailable) does not see every secret-bearing entity as changed.
		// The exact form written by earlier releases is still accepted for
		// entities without secrets; secret-bearing ones re-import once and
		// pick up keyed markers.
		fingerprint, legacyFingerprint := importFingerprints(content, agentCmd)
		var old string
		if extract {
			err = db.QueryRowContext(ctx, "SELECT fingerprint FROM memory_imports WHERE source_db=? AND source=? AND entity_kind=? AND entity_id=?", path, source, kind, entityID).Scan(&old)
		} else {
			err = tx.QueryRowContext(ctx, "SELECT fingerprint FROM memory_imports WHERE source_db=? AND source=? AND entity_kind=? AND entity_id=?", path, source, kind, entityID).Scan(&old)
		}
		if err != nil && err != sql.ErrNoRows {
			return false, err
		}
		if old == fingerprint || old == legacyFingerprint {
			return false, nil
		}
		if extract && agentCmd != "" {
			agentCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			c, err := platform.ShellCommand(agentCtx, agentCmd)
			if err != nil {
				return false, fmt.Errorf("extracting session %s: %w", sid, err)
			}
			c.WaitDelay = time.Second
			c.Stdin = strings.NewReader("Extract a concise memory (one sentence) about this session: " + content)
			output := &extractBuffer{limit: 65536, cancel: cancel}
			stderr := &extractBuffer{limit: 4096, cancel: cancel}
			c.Stdout = output
			c.Stderr = stderr
			// Cancellation ends the shell together with every process it
			// started, including the agent. Ending only the shell can leave
			// its children holding stdout open and prevent watcher shutdown
			// indefinitely.
			err = platform.RunTree(c)
			if output.exceeded || stderr.exceeded {
				return false, fmt.Errorf("extracting session %s: output exceeds limit", sid)
			}
			if err != nil {
				return false, fmt.Errorf("extracting session %s: %w", sid, err)
			}
			content, err = store.RedactImportedContent(strings.TrimSpace(output.String()))
			if err != nil {
				return false, fmt.Errorf("extracting session %s: %w", sid, err)
			}
		}
		writeTx := tx
		if extract {
			writeTx, err = db.BeginTx(ctx, nil)
			if err != nil {
				return false, err
			}
			defer writeTx.Rollback()
			// The fingerprint was sampled before the external agent ran. A
			// concurrent refresh can change the sampled evidence while the
			// agent is working, so re-read it inside the write transaction and
			// skip the now-stale extraction instead of committing it.
			var current string
			err = writeTx.QueryRowContext(ctx, "SELECT fingerprint FROM memory_imports WHERE source_db=? AND source=? AND entity_kind=? AND entity_id=?", path, source, kind, entityID).Scan(&current)
			if err != nil && err != sql.ErrNoRows {
				return false, err
			}
			if current != old {
				return false, nil
			}
		}
		id := importMemoryID(path, source, kind, entityID)
		hash := redact.Fingerprint(content)
		now := time.Now().UnixMilli()
		if _, err := writeTx.ExecContext(ctx, `INSERT INTO memories(id,scope,content,source,session_id,turn_id,created_at,updated_at,content_hash) VALUES(?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET content=excluded.content,content_hash=excluded.content_hash,updated_at=excluded.updated_at`, id, kind, content, source, sid, tid, now, now, hash); err != nil {
			return false, err
		}
		// A content change that leaves the fingerprint unchanged (only marker
		// digests differ) fires the reset trigger, which cannot tell it from
		// an external write; set the fingerprint again so it is never left
		// NULL. Updating only content_hash does not fire the trigger.
		if _, err := writeTx.ExecContext(ctx, "UPDATE memories SET content_hash=? WHERE id=? AND content_hash IS NULL", hash, id); err != nil {
			return false, err
		}
		_, err = writeTx.ExecContext(ctx, `INSERT INTO memory_imports(source_db,source,entity_kind,entity_id,fingerprint,memory_id) VALUES(?,?,?,?,?,?)
ON CONFLICT(source_db,source,entity_kind,entity_id) DO UPDATE SET fingerprint=excluded.fingerprint,memory_id=excluded.memory_id`, path, source, kind, entityID, fingerprint, id)
		if err != nil {
			return false, err
		}
		_, err = writeTx.ExecContext(ctx, `INSERT OR REPLACE INTO embeddings(memory_id,dim,vector) VALUES(?,?,?)`,
			id, embed.Dim, embed.Encode(embed.Embed(content)))
		if err != nil {
			return false, err
		}
		if extract {
			if err = writeTx.Commit(); err != nil {
				return false, err
			}
		}
		return true, nil
	}
	red := redact.Redactor{}
	rows, err := src.QueryContext(ctx, "SELECT id, agent, worktree, started_at FROM sessions")
	if err != nil {
		return err
	}
	sessions := 0
	for rows.Next() {
		var sid, agent, worktree string
		var started int64
		if err := rows.Scan(&sid, &agent, &worktree, &started); err != nil {
			rows.Close()
			return err
		}
		content := fmt.Sprintf("Session %s: agent=%s worktree=%s started=%d", red.Text(sid), red.Text(agent), red.Text(worktree), started)
		if extract {
			evidence, err := sessionEvidence(ctx, src, sid, agent, started, changeExclusions(path))
			if err != nil {
				rows.Close()
				return err
			}
			content = evidence
		}
		changed, err := save("sessions", sid, sid, "", content)
		if err != nil {
			rows.Close()
			return err
		}
		if changed {
			sessions++
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	turns := 0
	if !extract {
		// Claims derived from a turn are valid from when it was recorded,
		// not from when this import ran. Older Trace schemas lack the column.
		started := "NULL"
		var hasStarted int
		if err := src.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info('turns') WHERE name='started_at'").Scan(&hasStarted); err != nil {
			return err
		}
		if hasStarted == 1 {
			started = "started_at"
		}
		rows, err := src.QueryContext(ctx, "SELECT id, session_id, seq, prompt, reasoning, "+started+" FROM turns")
		if err != nil {
			return err
		}
		for rows.Next() {
			var tid, sid string
			var seq int
			var prompt, reasoning sql.NullString
			var startedAt sql.NullInt64
			if err := rows.Scan(&tid, &sid, &seq, &prompt, &reasoning, &startedAt); err != nil {
				rows.Close()
				return err
			}
			// BoundImportedContent handles <private> spans, PEM private keys,
			// and boundary-collapse fallback across the 512 KiB window and
			// redacts the bounded content once, avoiding double redaction of
			// huge unbounded turns here.
			content := fmt.Sprintf("Turn %s (session %s, seq %d): %s", red.Text(tid), red.Text(sid), seq, prompt.String)
			if reasoning.String != "" {
				content += " | reasoning: " + reasoning.String
			}
			changed, err := save("turns", tid, sid, tid, content)
			if err != nil {
				rows.Close()
				return err
			}
			if changed {
				turns++
			}
			if startedAt.Valid && startedAt.Int64 >= 0 {
				if _, err := tx.ExecContext(ctx, `INSERT INTO memory_source_times(memory_id,source_at) SELECT id,? FROM memories WHERE id=?
ON CONFLICT(memory_id) DO UPDATE SET source_at=excluded.source_at WHERE source_at IS NOT excluded.source_at`, startedAt.Int64, importMemoryID(path, source, "turns", tid)); err != nil {
					rows.Close()
					return err
				}
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	if !extract {
		if _, err := tx.ExecContext(ctx, `DELETE FROM memories WHERE id IN (SELECT i.memory_id FROM memory_imports i WHERE i.source_db=? AND i.source='trace-import' AND NOT EXISTS(SELECT 1 FROM import_seen s WHERE s.kind=i.entity_kind AND s.id=i.entity_id))`, path); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM memory_imports WHERE source_db=? AND source='trace-import' AND NOT EXISTS(SELECT 1 FROM memories m WHERE m.id=memory_imports.memory_id)", path); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	if extract {
		_, err = fmt.Fprintf(out, "extracted %d memories\n", sessions)
	} else {
		_, err = fmt.Fprintf(out, "imported %d sessions\nimported %d turns\n", sessions, turns)
	}
	return err
}

// importMemoryID is the stable ID of the memory derived from a source entity.
// importFingerprints returns the current fingerprint of redacted import
// content (marker digests elided) and the exact form earlier releases stored.
func importFingerprints(content, agentCmd string) (current, legacy string) {
	current = fmt.Sprintf("%x", sha256.Sum256([]byte("import-v2\x00"+redact.Canonical(content)+"\x00"+agentCmd)))
	legacy = fmt.Sprintf("%x", sha256.Sum256([]byte(content+"\x00"+agentCmd)))
	return current, legacy
}

func importMemoryID(path, source, kind, entityID string) string {
	return fmt.Sprintf("import-%x", sha256.Sum256([]byte(path+"\x00"+source+"\x00"+kind+"\x00"+entityID)))
}

// Stop a noisy subprocess before it can exhaust the watcher process.
type extractBuffer struct {
	bytes.Buffer
	limit    int
	cancel   context.CancelFunc
	exceeded bool
}

func (b *extractBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.Len() {
		b.exceeded = true
		b.cancel()
		return 0, fmt.Errorf("extraction output limit exceeded")
	}
	return b.Buffer.Write(p)
}
