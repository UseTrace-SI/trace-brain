package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/UseTrace-SI/trace-brain/internal/embed"
	"github.com/UseTrace-SI/trace-brain/internal/redact"
)

// maxMemoryRevisions bounds stored versions per memory. History reads the same
// number of most-recent revisions, so older versions are unreachable and are
// pruned at write time (and at migration time for pre-existing databases).
const maxMemoryRevisions = 50

type Memory struct {
	ID        string `json:"id"`
	Scope     string `json:"scope"`
	Content   string `json:"content"`
	Source    string `json:"source"`
	SessionID string `json:"session_id,omitempty"`
	TurnID    string `json:"turn_id,omitempty"`
	CreatedAt int64  `json:"created_at"`
}
type Revision struct {
	Revision         int    `json:"revision"`
	Scope            string `json:"scope"`
	Content          string `json:"content"`
	RecordedAt       int64  `json:"recorded_at"`
	ContentTruncated bool   `json:"content_truncated,omitempty"`
}

func Get(ctx context.Context, db *sql.DB, id string) (Memory, error) {
	return readMemory(ctx, db, id, false)
}

// GetMetadata reads the identifiers for a local source comparison without
// reading a turn's content. Its JSON shape matches Get with empty content.
func GetMetadata(ctx context.Context, db *sql.DB, id string) (Memory, error) {
	return readMemory(ctx, db, id, true)
}

func readMemory(ctx context.Context, db *sql.DB, id string, metadataOnly bool) (Memory, error) {
	var m Memory
	err := db.QueryRowContext(ctx, `SELECT id,scope,CASE WHEN ? THEN '' ELSE substr(content,1,65536) END,COALESCE(source,''),COALESCE(session_id,''),COALESCE(turn_id,''),created_at FROM memories WHERE id=?`, metadataOnly, id).Scan(&m.ID, &m.Scope, &m.Content, &m.Source, &m.SessionID, &m.TurnID, &m.CreatedAt)
	m.Content = (redact.Redactor{}).Text(m.Content)
	m.Scope = (redact.Redactor{}).Text(m.Scope)
	return m, err
}

// Update revises user-authored memories atomically with their search vector.
// Derived memories remain owned by their source and cannot be silently edited.
func Update(ctx context.Context, db *sql.DB, id, scope, content string, at int64) error {
	if strings.TrimSpace(content) == "" || len(content) > maxMemoryContentBytes || len(scope) > maxMemoryScopeBytes {
		return fmt.Errorf("memory must contain 1–65536 bytes and scope at most 1024 bytes")
	}
	content = (redact.Redactor{}).Text(content)
	if len(content) > maxMemoryContentBytes || !utf8.ValidString(content) {
		return fmt.Errorf("redacted memory exceeds the 64 KiB content budget")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var oldContent, oldScope, source string
	var created int64
	if err := tx.QueryRowContext(ctx, "SELECT content,scope,COALESCE(source,''),created_at FROM memories WHERE id=?", id).Scan(&oldContent, &oldScope, &source, &created); err != nil {
		return err
	}
	if source != "manual" && source != "mcp" {
		return fmt.Errorf("derived memory is source-owned; save a manual memory instead")
	}
	if scope == "" {
		scope = oldScope
	}
	scope = (redact.Redactor{}).Text(scope)
	if len(scope) > maxMemoryScopeBytes || !utf8.ValidString(scope) {
		return fmt.Errorf("redacted memory exceeds the 1 KiB scope budget")
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO memory_revisions(memory_id,revision,scope,content,recorded_at) VALUES(?,1,?,?,?) ON CONFLICT(memory_id,revision) DO NOTHING", id, (redact.Redactor{}).Text(oldScope), (redact.Redactor{}).Text(oldContent), created); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO memory_revisions(memory_id,revision,scope,content,recorded_at) SELECT ?,coalesce(max(revision),0)+1,?,?,? FROM memory_revisions WHERE memory_id=?", id, scope, content, at, id); err != nil {
		return err
	}
	hash := redact.Fingerprint(content)
	if _, err := tx.ExecContext(ctx, "UPDATE memories SET scope=?,content=?,content_hash=?,updated_at=? WHERE id=?", scope, content, hash, at, id); err != nil {
		return err
	}
	// The reset trigger clears an unchanged fingerprint when only marker
	// digests differ; restore it (this update does not fire the trigger).
	if _, err := tx.ExecContext(ctx, "UPDATE memories SET content_hash=? WHERE id=? AND content_hash IS NULL", hash, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM semantic_embeddings WHERE memory_id=?", id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO embeddings(memory_id,dim,vector) VALUES(?,?,?) ON CONFLICT(memory_id) DO UPDATE SET dim=excluded.dim,vector=excluded.vector", id, embed.Dim, embed.Encode(embed.Embed(content))); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	DispatchEvent(ctx, db, "memory.updated", map[string]any{"id": id, "scope": scope, "content": content, "updated_at": at})
	return nil
}

// Forget deletes the content and all derivative local copies, including prior
// revisions, import fingerprints, embeddings, the FTS entry and the
// consolidation proposals that quote it. A later source refresh can reimport a
// derived memory if its source still exists.
func Forget(ctx context.Context, db *sql.DB, id string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var content, session string
	if err := tx.QueryRowContext(ctx, "SELECT content,COALESCE(session_id,'') FROM memories WHERE id=?", id).Scan(&content, &session); err != nil {
		return err
	}
	if err := forgetConsolidation(ctx, tx, id, content, session); err != nil {
		return err
	}
	for _, table := range []string{"memory_revisions", "memory_imports", "embeddings", "semantic_embeddings"} {
		column := "memory_id"
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE "+column+"=?", id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM memories WHERE id=?", id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	DispatchEvent(ctx, db, "memory.forgotten", map[string]any{"id": id})
	return nil
}

func History(ctx context.Context, db *sql.DB, id string) ([]Revision, error) {
	rows, err := db.QueryContext(ctx, "SELECT revision,scope,substr(content,1,65536),recorded_at FROM memory_revisions WHERE memory_id=? ORDER BY revision DESC LIMIT ?", id, maxMemoryRevisions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Revision{}
	for rows.Next() {
		var r Revision
		if err := rows.Scan(&r.Revision, &r.Scope, &r.Content, &r.RecordedAt); err != nil {
			return nil, err
		}
		// Defense in depth: legacy or corrupted rows can hold content that
		// escaped write-time redaction. Apply the same read-time policy as Get.
		r.Content = (redact.Redactor{}).Text(r.Content)
		r.Scope = (redact.Redactor{}).Text(r.Scope)
		result = append(result, r)
	}
	return result, rows.Err()
}
