package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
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
	if extract {
		return extractSessions(ctx, out, src, db, path, agentCmd)
	}
	return importHistory(ctx, out, src, db, targetDB, path, agentCmd)
}

// importEntity is a session or turn of the source as it is stored.
type importEntity struct {
	source, kind, id, session, turn string
	at                              sql.NullInt64 // when a turn or session began
	// changed is not set when only the time is new; the rest is empty then.
	changed                    bool
	content, fingerprint, hash string
	vector                     []byte
}

// setContent also computes what is stored beside the content, so that no
// transaction waits for it.
func (e *importEntity) setContent(content, fingerprint string) {
	e.changed, e.content, e.fingerprint = true, content, fingerprint
	e.hash, e.vector = redact.Fingerprint(content), embed.Encode(embed.Embed(content))
}

// write stores the entity and its import record in tx.
func (e importEntity) write(ctx context.Context, tx *sql.Tx, path string) error {
	id := importMemoryID(path, e.source, e.kind, e.id)
	now := time.Now().UnixMilli()
	if _, err := tx.ExecContext(ctx, `INSERT INTO memories(id,scope,content,source,session_id,turn_id,created_at,updated_at,content_hash) VALUES(?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET content=excluded.content,content_hash=excluded.content_hash,updated_at=excluded.updated_at`, id, e.kind, e.content, e.source, e.session, e.turn, now, now, e.hash); err != nil {
		return err
	}
	// A content change that leaves the fingerprint unchanged (only marker
	// digests differ) fires the reset trigger, which cannot tell it from
	// an external write; set the fingerprint again so it is never left
	// NULL. Updating only content_hash does not fire the trigger.
	if _, err := tx.ExecContext(ctx, "UPDATE memories SET content_hash=? WHERE id=? AND content_hash IS NULL", e.hash, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO memory_imports(source_db,source,entity_kind,entity_id,fingerprint,memory_id) VALUES(?,?,?,?,?,?)
ON CONFLICT(source_db,source,entity_kind,entity_id) DO UPDATE SET fingerprint=excluded.fingerprint,memory_id=excluded.memory_id`, path, e.source, e.kind, e.id, e.fingerprint, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO embeddings(memory_id,dim,vector) VALUES(?,?,?)`,
		id, embed.Dim, e.vector)
	return err
}

// importedFingerprint is the fingerprint an entity was last stored with, or
// "" when it was not.
func importedFingerprint(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, path, source, kind, id string) (string, error) {
	var fingerprint string
	err := q.QueryRowContext(ctx, "SELECT fingerprint FROM memory_imports WHERE source_db=? AND source=? AND entity_kind=? AND entity_id=?", path, source, kind, id).Scan(&fingerprint)
	if err == sql.ErrNoRows {
		err = nil
	}
	return fingerprint, err
}

// importUnchanged compares content with the stored fingerprint.
// Fingerprints compare the redacted text with marker digests elided, so a
// process using an ephemeral marker key (the shared key file is unavailable)
// does not see every secret-bearing entity as changed. The exact form written
// by earlier releases is still accepted for entities without secrets;
// secret-bearing ones re-import once and pick up keyed markers.
func importUnchanged(stored, content, agentCmd string) (fingerprint string, unchanged bool) {
	fingerprint, legacy := importFingerprints(content, agentCmd)
	return fingerprint, stored == fingerprint || stored == legacy
}

const (
	// A batch of changed entities is one short write transaction, so that a
	// note saved meanwhile waits for one batch and not for the whole import.
	importBatchRows  = 32
	importBatchBytes = 1 << 20
	// importLockWait equals the wait of a writer for the database.
	importLockWait = 30 * time.Second
)

// importBatchHook runs after each committed batch; tests use it.
var importBatchHook func()

// lockImport lets one import at a time write to a database. Without it, one
// that read the source earlier could overwrite or remove what a later one
// stored. A crash releases the lock.
func lockImport(ctx context.Context, targetDB string) (func(), error) {
	lock, err := platform.OpenLockFile(targetDB + ".import.lock")
	if err != nil {
		return nil, fmt.Errorf("locking the import: %w", err)
	}
	deadline := time.Now().Add(importLockWait)
	for {
		err := platform.TryLock(lock)
		if err == nil {
			return func() { _ = platform.Unlock(lock); lock.Close() }, nil
		}
		if !platform.LockHeld(err) || time.Now().After(deadline) {
			lock.Close()
			return nil, fmt.Errorf("another import into this database is running: %w", err)
		}
		select {
		case <-ctx.Done():
			lock.Close()
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

type importKey struct{ kind, id string }

// importRecord is what the last import stored for an entity.
type importRecord struct {
	fingerprint, memoryID string
	at                    sql.NullInt64
	stored                bool // its memory exists
}

func importRecords(ctx context.Context, db *sql.DB, path, source string) (map[importKey]importRecord, error) {
	rows, err := db.QueryContext(ctx, `SELECT i.entity_kind,i.entity_id,i.fingerprint,i.memory_id,t.source_at,m.id IS NOT NULL FROM memory_imports i
LEFT JOIN memories m ON m.id=i.memory_id LEFT JOIN memory_source_times t ON t.memory_id=i.memory_id WHERE i.source_db=? AND i.source=?`, path, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := map[importKey]importRecord{}
	for rows.Next() {
		var key importKey
		var record importRecord
		if err := rows.Scan(&key.kind, &key.id, &record.fingerprint, &record.memoryID, &record.at, &record.stored); err != nil {
			return nil, err
		}
		records[key] = record
	}
	return records, rows.Err()
}

// historyImport writes the sessions and turns that changed. Reading,
// redacting and comparing happen outside of any write transaction. Every
// batch is complete in itself: an import that stops midway keeps what it
// stored, and the next one continues with the rest.
type historyImport struct {
	db              *sql.DB
	path, agentCmd  string
	records         map[importKey]importRecord
	seen            map[importKey]bool
	batch           []importEntity
	batchBytes      int
	sessions, turns int
}

func importHistory(ctx context.Context, out io.Writer, src, db *sql.DB, targetDB, path, agentCmd string) error {
	unlock, err := lockImport(ctx, targetDB)
	if err != nil {
		return err
	}
	defer unlock()
	h := &historyImport{db: db, path: path, agentCmd: agentCmd, seen: map[importKey]bool{}}
	if h.records, err = importRecords(ctx, db, path, "trace-import"); err != nil {
		return err
	}
	summaries, err := importRecords(ctx, db, path, "agent-extract")
	if err != nil {
		return err
	}
	// One read transaction shows one state of the source, so what is missing
	// from it is really gone.
	source, err := src.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer source.Rollback()
	// Comparing what is stored already can take longer than Trace waits for a
	// refresh. What is new comes first, so that every run gets further.
	for _, stored := range []bool{false, true} {
		if err := h.readSessions(ctx, source, stored); err != nil {
			return err
		}
		if err := h.readTurns(ctx, source, stored); err != nil {
			return err
		}
	}
	if err := h.flush(ctx); err != nil {
		return err
	}
	if err := h.prune(ctx, "trace-import"); err != nil {
		return err
	}
	h.records = summaries
	if err := h.prune(ctx, "agent-extract"); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "imported %d sessions\nimported %d turns\n", h.sessions, h.turns)
	return err
}

// wants reports an entity that the last import stored, or one that it did not.
func (h *historyImport) wants(kind, id string, stored bool) bool {
	_, known := h.records[importKey{kind, id}]
	return known == stored
}

func (h *historyImport) readSessions(ctx context.Context, source *sql.Tx, stored bool) error {
	red := redact.Redactor{}
	rows, err := source.QueryContext(ctx, "SELECT id, agent, worktree, started_at FROM sessions")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var sid, agent, worktree string
		var started int64
		if err := rows.Scan(&sid, &agent, &worktree, &started); err != nil {
			return err
		}
		if !h.wants("sessions", sid, stored) {
			continue
		}
		content := fmt.Sprintf("Session %s: agent=%s worktree=%s started=%d", red.Text(sid), red.Text(agent), red.Text(worktree), started)
		if err := h.add(ctx, importEntity{kind: "sessions", id: sid, session: sid, at: sql.NullInt64{Int64: max(started, 0), Valid: started >= 0}}, content); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (h *historyImport) readTurns(ctx context.Context, source *sql.Tx, stored bool) error {
	// Claims derived from a turn are valid from when it was recorded,
	// not from when this import ran. Older Trace schemas lack the column.
	started := "NULL"
	var hasStarted int
	if err := source.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info('turns') WHERE name='started_at'").Scan(&hasStarted); err != nil {
		return err
	}
	if hasStarted == 1 {
		started = "started_at"
	}
	red := redact.Redactor{}
	rows, err := source.QueryContext(ctx, "SELECT id, session_id, seq, prompt, reasoning, "+started+" FROM turns")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var tid, sid string
		var seq int
		var prompt, reasoning sql.NullString
		var startedAt sql.NullInt64
		if err := rows.Scan(&tid, &sid, &seq, &prompt, &reasoning, &startedAt); err != nil {
			return err
		}
		if !h.wants("turns", tid, stored) {
			continue
		}
		// BoundImportedContent handles <private> spans, PEM private keys,
		// and boundary-collapse fallback across the 512 KiB window and
		// redacts the bounded content once, avoiding double redaction of
		// huge unbounded turns here.
		content := fmt.Sprintf("Turn %s (session %s, seq %d): %s", red.Text(tid), red.Text(sid), seq, prompt.String)
		if reasoning.String != "" {
			content += " | reasoning: " + reasoning.String
		}
		if startedAt.Int64 < 0 {
			startedAt = sql.NullInt64{}
		}
		if err := h.add(ctx, importEntity{kind: "turns", id: tid, session: sid, turn: tid, at: startedAt}, content); err != nil {
			return err
		}
	}
	return rows.Err()
}

// add queues an entity that differs from what the last import stored.
func (h *historyImport) add(ctx context.Context, e importEntity, content string) error {
	e.source = "trace-import"
	key := importKey{e.kind, e.id}
	h.seen[key] = true
	// One oversized or malformed history entry must not block every
	// later import; bound it explicitly instead of rejecting it.
	content, err := store.BoundImportedContent(content)
	if err != nil {
		return err
	}
	record := h.records[key]
	fingerprint, unchanged := importUnchanged(record.fingerprint, content, h.agentCmd)
	if !unchanged {
		e.setContent(content, fingerprint)
	} else if !record.stored || record.at == e.at {
		return nil
	}
	h.batch = append(h.batch, e)
	h.batchBytes += len(e.content)
	if len(h.batch) < importBatchRows && h.batchBytes < importBatchBytes {
		return nil
	}
	return h.flush(ctx)
}

// flush commits the queued entities.
func (h *historyImport) flush(ctx context.Context) error {
	if len(h.batch) == 0 {
		return nil
	}
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	sessions, turns := 0, 0
	for _, e := range h.batch {
		if e.changed {
			// Another process can have forgotten or stored it since the
			// records were read. The next import looks at it again.
			stored, err := importedFingerprint(ctx, tx, h.path, e.source, e.kind, e.id)
			if err != nil {
				return err
			}
			if stored != h.records[importKey{e.kind, e.id}].fingerprint {
				continue
			}
			if err := e.write(ctx, tx, h.path); err != nil {
				return err
			}
			if e.kind == "sessions" {
				sessions++
			} else {
				turns++
			}
		}
		record := h.records[importKey{e.kind, e.id}]
		if record.at != e.at {
			id := importMemoryID(h.path, e.source, e.kind, e.id)
			if e.at.Valid {
				_, err = tx.ExecContext(ctx, `INSERT INTO memory_source_times(memory_id,source_at) SELECT id,? FROM memories WHERE id=?
ON CONFLICT(memory_id) DO UPDATE SET source_at=excluded.source_at`, e.at.Int64, id)
			} else {
				_, err = tx.ExecContext(ctx, "DELETE FROM memory_source_times WHERE memory_id=?", id)
			}
			if err != nil {
				return err
			}
			// A timestamp correction can change which decision is current even
			// when the statement itself is unchanged.
			if record.stored && e.kind == "turns" {
				if _, err := tx.ExecContext(ctx, "DELETE FROM fact_extraction_state WHERE memory_id=?", id); err != nil {
					return err
				}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	h.sessions, h.turns = h.sessions+sessions, h.turns+turns
	h.batch, h.batchBytes = nil, 0
	if importBatchHook != nil {
		importBatchHook()
	}
	return nil
}

// prune removes what earlier imports stored and the source no longer has. It
// runs only after the whole source was read.
func (h *historyImport) prune(ctx context.Context, source string) error {
	var gone []importKey
	for key, record := range h.records {
		if !h.seen[key] || !record.stored {
			gone = append(gone, key)
		}
	}
	for len(gone) > 0 {
		n := min(len(gone), importBatchRows)
		if err := h.remove(ctx, source, gone[:n]); err != nil {
			return err
		}
		gone = gone[n:]
	}
	return nil
}

func (h *historyImport) remove(ctx context.Context, source string, keys []importKey) error {
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, key := range keys {
		if !h.seen[key] {
			// An extraction may have committed a newer summary since our
			// scan began. Only remove the exact record we read beforehand.
			record := h.records[key]
			if _, err := tx.ExecContext(ctx, `DELETE FROM memories WHERE id=? AND source=? AND EXISTS(
 SELECT 1 FROM memory_imports i WHERE i.source_db=? AND i.source=memories.source AND i.entity_kind=? AND i.entity_id=?
 AND i.memory_id=memories.id AND i.fingerprint=?)`, record.memoryID, source, h.path, key.kind, key.id, record.fingerprint); err != nil {
				return err
			}
		}
		// An entity whose memory is gone is imported again next time.
		if _, err := tx.ExecContext(ctx, `DELETE FROM memory_imports WHERE source_db=? AND source=? AND entity_kind=? AND entity_id=?
AND NOT EXISTS(SELECT 1 FROM memories m WHERE m.id=memory_imports.memory_id)`, h.path, source, key.kind, key.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// extractSessions turns each new or changed session into one memory written
// by the agent command. No transaction is open while the command runs.
func extractSessions(ctx context.Context, out io.Writer, src, db *sql.DB, path, agentCmd string) error {
	records, err := importRecords(ctx, db, path, "agent-extract")
	if err != nil {
		return err
	}
	h := historyImport{db: db, path: path, records: records, seen: map[importKey]bool{}}
	// Closing the source cursor before the first command also allows us to
	// see edits to later sessions on a fresh connection.
	rows, err := src.QueryContext(ctx, "SELECT id FROM sessions")
	if err != nil {
		return err
	}
	var sessions []string
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			rows.Close()
			return err
		}
		h.seen[importKey{"sessions", sid}] = true
		sessions = append(sessions, sid)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	extracted, deferred := 0, 0
	for _, sid := range sessions {
		changed, err := extractSession(ctx, src, db, path, agentCmd, sid)
		if err == errSessionChanged {
			deferred++
			continue
		}
		if err != nil {
			return err
		}
		if changed {
			extracted++
		}
	}
	if err := h.prune(ctx, "agent-extract"); err != nil {
		return err
	}
	if deferred > 0 {
		if _, err := fmt.Fprintf(out, "deferred %d changed sessions until the next extraction\n", deferred); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(out, "extracted %d memories\n", extracted)
	return err
}

var errSessionChanged = errors.New("session changed during extraction")

func extractSession(ctx context.Context, src, db *sql.DB, path, agentCmd, sid string) (bool, error) {
	e := importEntity{source: "agent-extract", kind: "sessions", id: sid, session: sid}
	old, err := importedFingerprint(ctx, db, path, e.source, e.kind, e.id)
	if err != nil {
		return false, err
	}
	content, err := sampleSession(ctx, src, path, sid)
	if err == sql.ErrNoRows {
		return false, errSessionChanged
	}
	if err != nil {
		return false, err
	}
	fingerprint, unchanged := importUnchanged(old, content, agentCmd)
	if unchanged {
		return false, nil
	}
	if agentCmd != "" {
		if content, err = runExtractor(ctx, agentCmd, content); err != nil {
			return false, fmt.Errorf("extracting session %s: %w", sid, err)
		}
		// The Trace database may have changed without any other extraction.
		// Re-sample the same bounded input before accepting this answer.
		current, err := sampleSession(ctx, src, path, sid)
		if err == sql.ErrNoRows {
			return false, errSessionChanged
		}
		if err != nil {
			return false, err
		}
		if _, ok := importUnchanged(fingerprint, current, agentCmd); !ok {
			return false, errSessionChanged
		}
	}
	e.setContent(content, fingerprint)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// The fingerprint was sampled before the external agent ran. A
	// concurrent refresh can change the sampled evidence while the
	// agent is working, so re-read it inside the write transaction and
	// skip the now-stale extraction instead of committing it.
	current, err := importedFingerprint(ctx, tx, path, e.source, e.kind, e.id)
	if err != nil || current != old {
		return false, err
	}
	if err := e.write(ctx, tx, path); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// runExtractor gives the agent command a session and returns its memory.
func runExtractor(ctx context.Context, agentCmd, content string) (string, error) {
	agentCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c, err := platform.ShellCommand(agentCtx, agentCmd)
	if err != nil {
		return "", err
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
		return "", fmt.Errorf("output exceeds limit")
	}
	if err != nil {
		return "", err
	}
	return store.RedactImportedContent(strings.TrimSpace(output.String()))
}

// importFingerprints returns the current fingerprint of redacted import
// content (marker digests elided) and the exact form earlier releases stored.
func importFingerprints(content, agentCmd string) (current, legacy string) {
	current = fmt.Sprintf("%x", sha256.Sum256([]byte("import-v2\x00"+redact.Canonical(content)+"\x00"+agentCmd)))
	legacy = fmt.Sprintf("%x", sha256.Sum256([]byte(content+"\x00"+agentCmd)))
	return current, legacy
}

// importMemoryID is the stable ID of the memory derived from a source entity.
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
