package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/UseTrace-SI/trace-brain/internal/embed"
	"github.com/UseTrace-SI/trace-brain/internal/redact"
	_ "modernc.org/sqlite"
)

func Open(path string) (*sql.DB, error) {
	// Imports read fingerprints before writing. Reserve the writer at BEGIN
	// so another process cannot invalidate that read snapshot before the write.
	options := url.Values{"_txlock": {"immediate"}, "_pragma": {"busy_timeout(30000)", "foreign_keys(1)", "journal_mode(WAL)"}}
	dsn := path + "?" + options.Encode()
	if path != ":memory:" {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		u := url.URL{Scheme: "file", Path: absolute, RawQuery: options.Encode()}
		dsn = u.String()
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// A learned semantic scan can hold a read connection for a long time. WAL
	// allows concurrent readers and a single writer, so keep a small pool:
	// writes remain serialized by the IMMEDIATE transactions requested in the
	// DSN, while reads never starve other MCP tools on one connection.
	// In-memory databases are per-connection, so they must stay single.
	if path == ":memory:" {
		db.SetMaxOpenConns(1)
	} else {
		db.SetMaxOpenConns(8)
	}
	// Concurrent first opens can collide while enabling WAL, before SQLite's
	// busy handler can wait. Retry only this idempotent initialization step.
	var initializeErr error
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, initializeErr = db.Exec("PRAGMA busy_timeout=30000; PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON")
		var sqliteError interface{ Code() int }
		if initializeErr == nil || !errors.As(initializeErr, &sqliteError) || sqliteError.Code()&255 != 5 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if initializeErr != nil {
		db.Close()
		return nil, fmt.Errorf("initializing database: %w", initializeErr)
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// SchemaVersion is the PRAGMA user_version written by this binary. Databases
// created before schema versioning report 0 and are upgraded in place.
const SchemaVersion = 8

// migration upgrades a database from version-1 to version inside the single
// IMMEDIATE transaction opened by migrate. Steps must be safe to apply to any
// database that reached the previous version, including pre-versioning files
// written by older releases.
type migration struct {
	version int
	name    string
	apply   func(*sql.Tx) error
}

var migrations = []migration{
	{1, "baseline schema", migrateBaseline},
	{2, "porter-stemmed keyword index", migrateStemmedKeywordIndex},
	{3, "stored content fingerprints", migrateContentHash},
	{4, "keyed-marker content fingerprints", migrateRefingerprint},
	{5, "restore cleared content fingerprints", backfillContentHashes},
	{6, "memory scope and updated_at columns", migrateMemoryColumns},
	{7, "webhooks and patterns", migrateWebhooksPatterns},
	{8, "redact-v4 re-redaction and fingerprints", migrateRedactV4},
}

// ErrNewerSchema reports a database written by a newer release.
var ErrNewerSchema = errors.New("memory database was written by a newer trace-brain; upgrade trace-brain")

// CheckReadableSchema lets read-only opens, which never migrate, refuse a
// database whose schema is newer than this binary understands instead of
// misreading it. Older schemas stay readable.
func CheckReadableSchema(ctx context.Context, db *sql.DB) error {
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("reading schema version: %w", err)
	}
	if version > SchemaVersion {
		return fmt.Errorf("%w (schema %d, supported %d)", ErrNewerSchema, version, SchemaVersion)
	}
	return nil
}

// migrate brings the database to SchemaVersion. An up-to-date database needs
// only a header read, so ordinary opens no longer rewrite schema objects or
// prune revisions. Concurrent openers serialize on the IMMEDIATE transaction
// and re-read the version inside it, so each step runs exactly once.
func migrate(db *sql.DB) error {
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("reading schema version: %w", err)
	}
	if version == SchemaVersion {
		return nil
	}
	if version > SchemaVersion {
		return fmt.Errorf("%w (schema %d, supported %d)", ErrNewerSchema, version, SchemaVersion)
	}
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("migrating: %w", err)
	}
	defer tx.Rollback()
	if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("reading schema version: %w", err)
	}
	if version > SchemaVersion {
		return fmt.Errorf("%w (schema %d, supported %d)", ErrNewerSchema, version, SchemaVersion)
	}
	for _, step := range migrations {
		if step.version <= version {
			continue
		}
		if err := step.apply(tx); err != nil {
			return fmt.Errorf("migrating to schema %d (%s): %w", step.version, step.name, err)
		}
		// PRAGMA arguments cannot be bound; the version is a trusted integer.
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version=%d", step.version)); err != nil {
			return fmt.Errorf("recording schema %d: %w", step.version, err)
		}
	}
	return tx.Commit()
}

// migrateBaseline creates the schema as it stood before versioning. Every
// statement is idempotent, so it also completes pre-versioning databases that
// were created by older releases and lack later tables, and it prunes
// revisions beyond the retained window once.
func migrateBaseline(tx *sql.Tx) error {
	// Older or hand-written databases may have a memories table that predates
	// the scope column (or the updated_at column). Add them before the schema
	// statements below reference them, so the migration stays idempotent.
	var tableExists int
	if err := tx.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='memories'").Scan(&tableExists); err == nil && tableExists > 0 {
		var scopeExists int
		if err := tx.QueryRow("SELECT count(*) FROM pragma_table_info('memories') WHERE name='scope'").Scan(&scopeExists); err == nil && scopeExists == 0 {
			if _, err := tx.Exec("ALTER TABLE memories ADD COLUMN scope TEXT NOT NULL DEFAULT 'project'"); err != nil {
				return err
			}
		}
		var updatedExists int
		if err := tx.QueryRow("SELECT count(*) FROM pragma_table_info('memories') WHERE name='updated_at'").Scan(&updatedExists); err == nil && updatedExists == 0 {
			if _, err := tx.Exec("ALTER TABLE memories ADD COLUMN updated_at INTEGER"); err != nil {
				return err
			}
		}
	}
	schema := fmt.Sprintf(`
CREATE TABLE IF NOT EXISTS memories (id TEXT PRIMARY KEY, scope TEXT NOT NULL, content TEXT NOT NULL,
  source TEXT, session_id TEXT, turn_id TEXT, created_at INTEGER NOT NULL, updated_at INTEGER);
CREATE VIRTUAL TABLE IF NOT EXISTS memory_fts USING fts5(content, content='memories', content_rowid='rowid');
CREATE TRIGGER IF NOT EXISTS memories_ai AFTER INSERT ON memories BEGIN
  INSERT INTO memory_fts(rowid,content) VALUES(new.rowid,new.content);
END;
CREATE TRIGGER IF NOT EXISTS memories_ad AFTER DELETE ON memories BEGIN
  INSERT INTO memory_fts(memory_fts,rowid,content) VALUES('delete',old.rowid,old.content);
END;
CREATE TRIGGER IF NOT EXISTS memories_au AFTER UPDATE ON memories BEGIN
 INSERT INTO memory_fts(memory_fts,rowid,content) VALUES('delete',old.rowid,old.content);
 INSERT INTO memory_fts(rowid,content) VALUES(new.rowid,new.content);
END;
CREATE TABLE IF NOT EXISTS memory_imports (
 source_db TEXT NOT NULL, source TEXT NOT NULL, entity_kind TEXT NOT NULL, entity_id TEXT NOT NULL,
 fingerprint TEXT NOT NULL, memory_id TEXT NOT NULL,
 PRIMARY KEY(source_db,source,entity_kind,entity_id));
CREATE INDEX IF NOT EXISTS memories_scope ON memories(scope, created_at DESC);
CREATE INDEX IF NOT EXISTS memory_imports_memory ON memory_imports(memory_id,source_db);
CREATE TABLE IF NOT EXISTS embeddings (memory_id TEXT PRIMARY KEY REFERENCES memories(id) ON DELETE CASCADE,
  dim INTEGER NOT NULL, vector BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS memory_revisions (
  memory_id TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
  revision INTEGER NOT NULL, scope TEXT NOT NULL, content TEXT NOT NULL,
  recorded_at INTEGER NOT NULL, PRIMARY KEY(memory_id,revision));
CREATE TABLE IF NOT EXISTS semantic_embeddings (
 memory_id TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
 endpoint TEXT NOT NULL, model TEXT NOT NULL, digest TEXT NOT NULL,
 content_hash TEXT NOT NULL, dim INTEGER NOT NULL, vector BLOB NOT NULL,
 PRIMARY KEY(memory_id,endpoint,model,digest));
CREATE TABLE IF NOT EXISTS document_sources (
 root TEXT NOT NULL,path TEXT NOT NULL,fingerprint TEXT NOT NULL,scope TEXT NOT NULL,
 chunk_count INTEGER NOT NULL,imported_at INTEGER NOT NULL,PRIMARY KEY(root,path));
CREATE TABLE IF NOT EXISTS document_chunks (
 root TEXT NOT NULL,path TEXT NOT NULL,ordinal INTEGER NOT NULL,
 memory_id TEXT NOT NULL UNIQUE REFERENCES memories(id) ON DELETE CASCADE,
 PRIMARY KEY(root,path,ordinal),FOREIGN KEY(root,path) REFERENCES document_sources(root,path) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS facts (
 id TEXT PRIMARY KEY,scope TEXT NOT NULL,subject TEXT NOT NULL,predicate TEXT NOT NULL,object TEXT NOT NULL,
 valid_from INTEGER NOT NULL,valid_to INTEGER,recorded_at INTEGER NOT NULL,retracted_at INTEGER,
 evidence_id TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,evidence_hash TEXT NOT NULL,
 is_exclusive INTEGER NOT NULL CHECK(is_exclusive IN (0,1)),CHECK(valid_to IS NULL OR valid_to>valid_from));
CREATE INDEX IF NOT EXISTS facts_subject ON facts(scope,subject,predicate,valid_from,recorded_at);
CREATE INDEX IF NOT EXISTS facts_object ON facts(scope,object,valid_from,recorded_at);
CREATE TRIGGER IF NOT EXISTS facts_budget BEFORE INSERT ON facts WHEN (SELECT count(*) FROM facts)>=10000 BEGIN
 SELECT RAISE(ABORT,'fact_budget_exceeded');
END;
CREATE TABLE IF NOT EXISTS fact_evidence_usage (
 id INTEGER PRIMARY KEY CHECK(id=1),reserved_bytes INTEGER NOT NULL CHECK(reserved_bytes>=0),
 limit_bytes INTEGER NOT NULL CHECK(limit_bytes>=0));
INSERT INTO fact_evidence_usage VALUES(1,0,33554432) ON CONFLICT(id) DO NOTHING;
CREATE TABLE IF NOT EXISTS fact_evidence (
 fact_id TEXT PRIMARY KEY REFERENCES facts(id) ON DELETE CASCADE,
 content TEXT NOT NULL,captured_at INTEGER NOT NULL CHECK(captured_at>=0),
 reserved_bytes INTEGER NOT NULL CHECK(reserved_bytes=length(CAST(content AS BLOB))+1024),
 CHECK(length(CAST(content AS BLOB))<=65536));
CREATE TRIGGER IF NOT EXISTS fact_evidence_limit BEFORE INSERT ON fact_evidence
 WHEN NEW.reserved_bytes+(SELECT reserved_bytes FROM fact_evidence_usage WHERE id=1)>
 (SELECT limit_bytes FROM fact_evidence_usage WHERE id=1) BEGIN
 SELECT RAISE(ABORT,'fact_evidence_budget_exceeded');
END;
CREATE TRIGGER IF NOT EXISTS fact_evidence_add AFTER INSERT ON fact_evidence BEGIN
 UPDATE fact_evidence_usage SET reserved_bytes=reserved_bytes+NEW.reserved_bytes WHERE id=1;
END;
CREATE TRIGGER IF NOT EXISTS fact_evidence_remove AFTER DELETE ON fact_evidence BEGIN
 UPDATE fact_evidence_usage SET reserved_bytes=reserved_bytes-OLD.reserved_bytes WHERE id=1;
END;
CREATE TRIGGER IF NOT EXISTS fact_evidence_immutable BEFORE UPDATE ON fact_evidence BEGIN
 SELECT RAISE(ABORT,'fact_evidence_is_immutable');
END;
CREATE TRIGGER IF NOT EXISTS fact_evidence_usage_keep BEFORE DELETE ON fact_evidence_usage BEGIN
 SELECT RAISE(ABORT,'fact_evidence_usage_required');
END;
CREATE INDEX IF NOT EXISTS facts_evidence ON facts(evidence_id);
CREATE INDEX IF NOT EXISTS facts_exclusive ON facts(scope,subject,predicate,is_exclusive,valid_from);
CREATE INDEX IF NOT EXISTS facts_value ON facts(scope,subject,predicate,object,valid_from);
CREATE TABLE IF NOT EXISTS fact_sources (
 fact_id TEXT PRIMARY KEY REFERENCES facts(id) ON DELETE CASCADE,
 extractor TEXT NOT NULL CHECK(extractor IN ('rules','ollama')),
 version TEXT NOT NULL CHECK(length(version) BETWEEN 1 AND 512),
 quote TEXT NOT NULL CHECK(length(CAST(quote AS BLOB)) BETWEEN 1 AND 512));
CREATE TABLE IF NOT EXISTS fact_extraction_state (
 memory_id TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
 extractor TEXT NOT NULL,version TEXT NOT NULL,content_hash TEXT NOT NULL,
 claims INTEGER NOT NULL,extracted_at INTEGER NOT NULL,PRIMARY KEY(memory_id,extractor));
CREATE TABLE IF NOT EXISTS memory_source_times (
 memory_id TEXT PRIMARY KEY REFERENCES memories(id) ON DELETE CASCADE,
 source_at INTEGER NOT NULL CHECK(source_at>=0));
CREATE TRIGGER IF NOT EXISTS memories_extraction_changed AFTER UPDATE OF content,scope ON memories
 WHEN old.content IS NOT new.content OR old.scope IS NOT new.scope BEGIN
 DELETE FROM fact_extraction_state WHERE memory_id=new.id;
END;
CREATE TRIGGER IF NOT EXISTS memory_revisions_cap AFTER INSERT ON memory_revisions BEGIN
  DELETE FROM memory_revisions WHERE memory_id=NEW.memory_id AND revision NOT IN
    (SELECT revision FROM memory_revisions WHERE memory_id=NEW.memory_id ORDER BY revision DESC LIMIT %d);
END;
DELETE FROM memory_revisions WHERE rowid IN (
  SELECT rowid FROM (
    SELECT rowid, row_number() OVER (PARTITION BY memory_id ORDER BY revision DESC) AS retention_rank
    FROM memory_revisions
  ) WHERE retention_rank > %d
);

CREATE TABLE IF NOT EXISTS webhooks (
 id TEXT PRIMARY KEY, url TEXT NOT NULL, secret TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS webhooks_url ON webhooks(url);
CREATE TABLE IF NOT EXISTS patterns (
 id TEXT PRIMARY KEY, kind TEXT NOT NULL, pattern TEXT NOT NULL, count INTEGER NOT NULL,
 example TEXT, created_at INTEGER NOT NULL, UNIQUE(kind,pattern));
`, maxMemoryRevisions, maxMemoryRevisions)
	_, err := tx.Exec(schema)
	return err
}

// migrateStemmedKeywordIndex rebuilds the external-content keyword index with
// the Porter stemmer over unicode61, so "test" matches "tests" and "decide"
// matches "decided". The index holds no data of its own: it is rebuilt from
// memories, and the existing triggers keep maintaining it by name.
func migrateStemmedKeywordIndex(tx *sql.Tx) error {
	_, err := tx.Exec(`DROP TABLE IF EXISTS memory_fts;
CREATE VIRTUAL TABLE memory_fts USING fts5(content, content='memories', content_rowid='rowid', tokenize='porter unicode61');
INSERT INTO memory_fts(memory_fts) VALUES('rebuild');`)
	return err
}

// migrateContentHash stores each memory's learned-embedding fingerprint
// (redact.Fingerprint of its content) so learned search can compare cached
// vectors in SQL instead of hashing every memory per query. Writers in this
// package set it; a content change that does not also set it (an older
// release or an external tool) clears it, and readers treat NULL as unknown
// and verify the content themselves.
func migrateContentHash(tx *sql.Tx) error {
	// Tolerate a column that already exists (a database whose version was
	// reset), so the step stays idempotent like the baseline.
	var exists int
	if err := tx.QueryRow("SELECT count(*) FROM pragma_table_info('memories') WHERE name='content_hash'").Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		if _, err := tx.Exec("ALTER TABLE memories ADD COLUMN content_hash TEXT"); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DROP TRIGGER IF EXISTS memories_au;
CREATE TRIGGER memories_au AFTER UPDATE OF content ON memories BEGIN
 INSERT INTO memory_fts(memory_fts,rowid,content) VALUES('delete',old.rowid,old.content);
 INSERT INTO memory_fts(rowid,content) VALUES(new.rowid,new.content);
END;
DROP TRIGGER IF EXISTS memories_content_hash_reset;
CREATE TRIGGER memories_content_hash_reset AFTER UPDATE OF content ON memories
 WHEN new.content IS NOT old.content AND new.content_hash IS old.content_hash BEGIN
 UPDATE memories SET content_hash=NULL WHERE rowid=new.rowid;
END;`); err != nil {
		return err
	}
	return backfillContentHashes(tx)
}

// backfillContentHashes fingerprints memories whose content_hash is NULL, in
// rowid batches so no statement is open while rows are updated. Schema 5
// runs it again: before writers restored the fingerprint after the reset
// trigger fired, a re-import or update that changed only marker digests left
// it NULL (still correct, since readers verify such rows from content, but
// slower).
func backfillContentHashes(tx *sql.Tx) error {
	type pending struct {
		rowid   int64
		content sql.NullString
	}
	last := int64(math.MinInt64)
	for {
		rows, err := tx.Query("SELECT rowid, content FROM memories WHERE rowid>? AND content_hash IS NULL ORDER BY rowid LIMIT 500", last)
		if err != nil {
			return err
		}
		batch := []pending{}
		for rows.Next() {
			var p pending
			if err := rows.Scan(&p.rowid, &p.content); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, p)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		for _, p := range batch {
			last = p.rowid
			if !p.content.Valid {
				continue
			}
			if _, err := tx.Exec("UPDATE memories SET content_hash=? WHERE rowid=?", redact.Fingerprint(p.content.String), p.rowid); err != nil {
				return err
			}
		}
	}
}

// migrateRefingerprint recomputes every stored fingerprint after a change of
// redact.AlgorithmVersion (redact-v3: keyed markers, digest-free
// fingerprints). Cached learned vectors fingerprinted under the previous
// version become stale and are re-embedded by the next explicit embed run.
func migrateRefingerprint(tx *sql.Tx) error {
	if _, err := tx.Exec("UPDATE memories SET content_hash=NULL WHERE content_hash IS NOT NULL"); err != nil {
		return err
	}
	return backfillContentHashes(tx)
}

// migrateWebhooksPatterns creates webhook and pattern storage for older databases.
func migrateWebhooksPatterns(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS webhooks (
 id TEXT PRIMARY KEY, url TEXT NOT NULL, secret TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS webhooks_url ON webhooks(url);
CREATE TABLE IF NOT EXISTS patterns (
 id TEXT PRIMARY KEY, kind TEXT NOT NULL, pattern TEXT NOT NULL, count INTEGER NOT NULL,
 example TEXT, created_at INTEGER NOT NULL, UNIQUE(kind,pattern));`)
	return err
}

// migrateMemoryColumns ensures older databases gain the scope and updated_at
// columns even when the memories table already existed without them. Scope
// defaults to "project" for legacy rows; updated_at is backfilled from
// created_at so recency ranking is stable after the upgrade.
func migrateMemoryColumns(tx *sql.Tx) error {
	var exists int
	if err := tx.QueryRow("SELECT count(*) FROM pragma_table_info('memories') WHERE name='scope'").Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		if _, err := tx.Exec("ALTER TABLE memories ADD COLUMN scope TEXT NOT NULL DEFAULT 'project'"); err != nil {
			return err
		}
	}
	if err := tx.QueryRow("SELECT count(*) FROM pragma_table_info('memories') WHERE name='updated_at'").Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		if _, err := tx.Exec("ALTER TABLE memories ADD COLUMN updated_at INTEGER"); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("UPDATE memories SET scope='project' WHERE scope IS NULL"); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE memories SET updated_at=created_at WHERE updated_at IS NULL"); err != nil {
		return err
	}
	return nil
}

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
