package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/UseTrace-SI/trace-brain/internal/embed"
	"github.com/UseTrace-SI/trace-brain/internal/extract"
	"github.com/UseTrace-SI/trace-brain/internal/redact"
)

// Consolidation kinds. A proposal is always one reviewed, reversible action.
const (
	ConsolidationMerge     = "merge"
	ConsolidationSupersede = "supersede"
	ConsolidationSynthesis = "synthesis"
	ConsolidationDistill   = "distill"
)

// Consolidation states. Only a pending proposal can be applied or rejected, and
// only an applied one can be undone.
const (
	ConsolidationPending  = "pending"
	ConsolidationApplied  = "applied"
	ConsolidationRejected = "rejected"
	ConsolidationUndone   = "undone"
)

const (
	// MaxConsolidationList bounds a review listing.
	MaxConsolidationList = 100
	// MaxConsolidationScan bounds proposals a single deterministic scan adds.
	MaxConsolidationScan = 100
	// MaxConsolidationSummaryBytes bounds the human-readable proposal line.
	MaxConsolidationSummaryBytes = 2048
	// MaxConsolidationPayloadBytes bounds the structured inputs of a proposal.
	MaxConsolidationPayloadBytes = 8 << 10
	// MaxConsolidationUndoBytes bounds the snapshot kept for an undo.
	MaxConsolidationUndoBytes = 4 << 20
	// MaxSynthesisNoteBytes bounds a synthesized note.
	MaxSynthesisNoteBytes = 4096
	// MaxSynthesisEvidence bounds the memories one synthesized note may cite.
	MaxSynthesisEvidence = 8
	// maxConsolidationNoteSnippet bounds a note excerpt in a summary.
	maxConsolidationNoteSnippet = 120
)

var consolidationIDPattern = regexp.MustCompile(`^con-[a-f0-9]{32}$`)

// ConsolidationPayload holds the structured inputs and result of a proposal.
// Fields are used by kind; the queue stores them as one bounded JSON document.
type ConsolidationPayload struct {
	Scope       string         `json:"scope,omitempty"`
	CanonicalID string         `json:"canonical_id,omitempty"`
	DuplicateID string         `json:"duplicate_id,omitempty"`
	OlderFactID string         `json:"older_fact_id,omitempty"`
	NewerFactID string         `json:"newer_fact_id,omitempty"`
	Note        string         `json:"note,omitempty"`
	Evidence    []string       `json:"evidence,omitempty"`
	Model       string         `json:"model,omitempty"`
	ModelDigest string         `json:"model_digest,omitempty"`
	Claim       *extract.Claim `json:"claim,omitempty"`
	SessionID   string         `json:"session_id,omitempty"`
	TurnIDs     []string       `json:"turn_ids,omitempty"`
	MemoryIDs   []string       `json:"memory_ids,omitempty"`
	ValidFrom   int64          `json:"valid_from,omitempty"`
}

// Consolidation is one queued proposal. Payload is set by Get, not by List.
type Consolidation struct {
	ID            string                `json:"id"`
	Kind          string                `json:"kind"`
	State         string                `json:"state"`
	CreatedAt     int64                 `json:"created_at"`
	DecidedAt     *int64                `json:"decided_at,omitempty"`
	Summary       string                `json:"summary"`
	OutputID      string                `json:"output_id,omitempty"`
	UndoAvailable bool                  `json:"undo_available"`
	Payload       *ConsolidationPayload `json:"payload,omitempty"`
}

// ConsolidationQuery selects proposals for a review listing.
type ConsolidationQuery struct {
	State string // empty or "all" lists every state
	Kind  string
	Limit int
}

// ConsolidationScan reports the proposals a deterministic scan queued.
type ConsolidationScan struct {
	Merges        int  `json:"merges"`
	Supersedes    int  `json:"supersedes"`
	AlreadyQueued int  `json:"already_queued"`
	Truncated     bool `json:"truncated"`
}

func newConsolidationID() (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return "con-" + hex.EncodeToString(random[:]), nil
}

// consolidationSnippet renders a bounded, redacted excerpt for a summary.
func consolidationSnippet(text string) string {
	text = strings.Join(strings.Fields((redact.Redactor{}).Text(text)), " ")
	runes := []rune(text)
	if len(runes) > maxConsolidationNoteSnippet {
		return string(runes[:maxConsolidationNoteSnippet]) + "…"
	}
	return text
}

func encodeConsolidationPayload(p ConsolidationPayload) (string, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	if len(data) > MaxConsolidationPayloadBytes {
		return "", fmt.Errorf("consolidation payload exceeds %d bytes", MaxConsolidationPayloadBytes)
	}
	return string(data), nil
}

// queueConsolidation inserts one proposal unless its deterministic key is
// already queued or decided. It reports whether a row was added.
func queueConsolidation(ctx context.Context, tx *sql.Tx, kind, key, summary string, payload ConsolidationPayload, at int64) (bool, error) {
	id, err := newConsolidationID()
	if err != nil {
		return false, err
	}
	summary = (redact.Redactor{}).Text(summary)
	if key == "" || len(key) > 1024 || summary == "" || len(summary) > MaxConsolidationSummaryBytes || !utf8.ValidString(summary) {
		return false, fmt.Errorf("invalid consolidation summary or key")
	}
	encoded, err := encodeConsolidationPayload(payload)
	if err != nil {
		return false, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO consolidation(id,dedupe_key,kind,state,created_at,summary,payload)
VALUES(?,?,?,?,?,?,?) ON CONFLICT(dedupe_key) DO NOTHING`, id, key, kind, ConsolidationPending, at, summary, encoded)
	if err != nil {
		return false, err
	}
	added, err := result.RowsAffected()
	return added == 1, err
}

// ScanConsolidation queues deterministic merge and supersede proposals. It
// reads only local rows, creates no memories and never calls a model. Running
// it again queues nothing new for the same inputs.
func ScanConsolidation(ctx context.Context, db *sql.DB, at int64) (ConsolidationScan, error) {
	report := ConsolidationScan{}
	if at < 0 {
		return report, fmt.Errorf("invalid consolidation time")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return report, err
	}
	defer tx.Rollback()
	merges, existing, truncated, err := scanMergeProposals(ctx, tx, at)
	if err != nil {
		return report, err
	}
	budget := MaxConsolidationScan - merges - existing
	if budget < 0 {
		budget = 0
	}
	supersedes, moreExisting, moreTruncated, err := scanSupersedeProposals(ctx, tx, at, budget)
	if err != nil {
		return report, err
	}
	report.Merges, report.Supersedes = merges, supersedes
	report.AlreadyQueued, report.Truncated = existing+moreExisting, truncated || moreTruncated
	if err := tx.Commit(); err != nil {
		return report, err
	}
	return report, nil
}

// scanMergeProposals groups user-owned notes by exact scope and normalized
// content, the same near-duplicate notion search collapses at read time. A
// duplicate whose text is not byte-identical is only merged when it carries no
// claims, because moving claims to different evidence text would make them
// stale; identical text keeps every evidence hash valid.
func scanMergeProposals(ctx context.Context, tx *sql.Tx, at int64) (queued, existing int, truncated bool, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,scope,substr(content,1,65537),created_at FROM memories
WHERE source IN ('manual','mcp') ORDER BY created_at,id LIMIT 10001`)
	if err != nil {
		return 0, 0, false, err
	}
	type note struct {
		id, scope, content string
		created            int64
	}
	groups := map[string][]note{}
	scanned, bytes := 0, 0
	for rows.Next() {
		var n note
		if err := rows.Scan(&n.id, &n.scope, &n.content, &n.created); err != nil {
			rows.Close()
			return 0, 0, false, err
		}
		scanned++
		if scanned > 10000 {
			truncated = true
			break
		}
		bytes += len(n.content) + len(n.scope)
		if bytes > 8<<20 {
			truncated = true
			break
		}
		key := n.scope + "\x00" + normalizeForDedup(n.content)
		groups[key] = append(groups[key], n)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, 0, false, err
	}
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		group := groups[key]
		if len(group) < 2 {
			continue
		}
		canonical := group[0]
		for _, duplicate := range group[1:] {
			if queued+existing >= MaxConsolidationScan {
				return queued, existing, true, nil
			}
			var claims, imports int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM facts WHERE evidence_id=?", duplicate.id).Scan(&claims); err != nil {
				return queued, existing, false, err
			}
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM memory_imports WHERE memory_id=?", duplicate.id).Scan(&imports); err != nil {
				return queued, existing, false, err
			}
			if imports > 0 || (duplicate.content != canonical.content && claims > 0) {
				continue
			}
			summary := fmt.Sprintf("merge duplicate note %s into %s (scope %s, %d claims): %s",
				duplicate.id, canonical.id, consolidationSnippet(canonical.scope), claims, consolidationSnippet(canonical.content))
			added, err := queueConsolidation(ctx, tx, ConsolidationMerge, "merge\x00"+canonical.id+"\x00"+duplicate.id, summary,
				ConsolidationPayload{Scope: canonical.scope, CanonicalID: canonical.id, DuplicateID: duplicate.id}, at)
			if err != nil {
				return queued, existing, false, err
			}
			if added {
				queued++
			} else {
				existing++
			}
		}
	}
	return queued, existing, truncated, nil
}

type openClaim struct {
	id        string
	scope     string
	subject   string
	predicate string
	object    string
	validFrom int64
	recorded  int64
	exclusive bool
	extracted bool
	explicit  bool // valid_to was asserted
	retracted bool
}

func canonicalPredicateFamily(predicate string) string {
	if neg := extract.Negation(predicate); neg != "" && neg < predicate {
		return neg
	}
	return predicate
}

func claimPrecedes(older, newer openClaim) bool {
	if older.validFrom != newer.validFrom {
		return older.validFrom < newer.validFrom
	}
	if older.recorded != newer.recorded {
		return older.recorded < newer.recorded
	}
	return older.id < newer.id
}

func contradictsClaim(older, newer openClaim) bool {
	if older.scope != newer.scope || older.subject != newer.subject {
		return false
	}
	if older.object != newer.object {
		return older.predicate == newer.predicate && (older.exclusive || newer.exclusive)
	}
	return extract.Negation(older.predicate) == newer.predicate
}

// scanSupersedeProposals finds still-open claims contradicted by a later one.
// Extracted claims are closed by the read-time invalidation already, so only
// manual claims and claims that start at the same instant (which closure leaves
// alone) need review.
func scanSupersedeProposals(ctx context.Context, tx *sql.Tx, at int64, budget int) (queued, existing int, truncated bool, err error) {
	if budget <= 0 {
		return 0, 0, true, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT f.id,f.scope,f.subject,f.predicate,f.object,f.valid_from,f.recorded_at,
f.is_exclusive,f.valid_to IS NOT NULL,EXISTS(SELECT 1 FROM fact_sources s WHERE s.fact_id=f.id)
FROM facts f WHERE f.retracted_at IS NULL AND f.recorded_at<=?
ORDER BY f.scope,f.subject,f.valid_from,f.recorded_at,f.id LIMIT 10001`, at)
	if err != nil {
		return 0, 0, false, err
	}
	groups := map[string][]openClaim{}
	scanned := 0
	for rows.Next() {
		var c openClaim
		if err := rows.Scan(&c.id, &c.scope, &c.subject, &c.predicate, &c.object, &c.validFrom, &c.recorded, &c.exclusive, &c.explicit, &c.extracted); err != nil {
			rows.Close()
			return 0, 0, false, err
		}
		scanned++
		if scanned > 10000 {
			truncated = true
			break
		}
		key := c.scope + "\x00" + c.subject + "\x00" + canonicalPredicateFamily(c.predicate)
		groups[key] = append(groups[key], c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, 0, false, err
	}
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		group := groups[key]
		if len(group) < 2 {
			continue
		}
		sort.Slice(group, func(i, j int) bool {
			return claimPrecedes(group[i], group[j])
		})
		for i := 0; i < len(group)-1; i++ {
			older := group[i]
			if older.explicit {
				continue
			}
			for j := len(group) - 1; j > i; j-- {
				newer := group[j]
				if !contradictsClaim(older, newer) {
					continue
				}
				// A later start closes an extracted claim at read time; only
				// manual claims and identical starts remain visibly open.
				if older.extracted && older.validFrom < newer.validFrom {
					break
				}
				if queued+existing >= budget {
					return queued, existing, true, nil
				}
				summary := fmt.Sprintf("retract %s (fact %s) in favor of %s (fact %s)",
					consolidationSnippet(older.subject+" "+older.predicate+" "+older.object), older.id,
					consolidationSnippet(newer.subject+" "+newer.predicate+" "+newer.object), newer.id)
				added, err := queueConsolidation(ctx, tx, ConsolidationSupersede, "supersede\x00"+older.id+"\x00"+newer.id, summary,
					ConsolidationPayload{Scope: older.scope, OlderFactID: older.id, NewerFactID: newer.id}, at)
				if err != nil {
					return queued, existing, false, err
				}
				if added {
					queued++
				} else {
					existing++
				}
				break
			}
		}
	}
	return queued, existing, truncated, nil
}

// QueueSynthesis records a reviewed higher-order note with links to the
// memories it was derived from. The caller has already run the model. It
// reports whether a new proposal was queued or an equivalent one already was.
func QueueSynthesis(ctx context.Context, db *sql.DB, note string, evidence []string, scope, model, digest string, at int64) (Consolidation, bool, error) {
	if at < 0 {
		return Consolidation{}, false, fmt.Errorf("invalid consolidation time")
	}
	note = (redact.Redactor{}).Text(strings.TrimSpace(note))
	if note == "" || len(note) > MaxSynthesisNoteBytes || !utf8.ValidString(note) {
		return Consolidation{}, false, fmt.Errorf("synthesized note must contain 1–%d bytes", MaxSynthesisNoteBytes)
	}
	if scope == "" {
		scope = "project"
	}
	var err error
	if note, scope, err = redactMemoryText(note, scope); err != nil {
		return Consolidation{}, false, err
	}
	evidence = uniqueStrings(evidence)
	if len(evidence) == 0 || len(evidence) > MaxSynthesisEvidence {
		return Consolidation{}, false, fmt.Errorf("synthesis needs 1–%d evidence memories", MaxSynthesisEvidence)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Consolidation{}, false, err
	}
	defer tx.Rollback()
	for _, id := range evidence {
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM memories WHERE id=?", id).Scan(&exists); err != nil {
			return Consolidation{}, false, err
		}
		if exists != 1 {
			return Consolidation{}, false, fmt.Errorf("synthesis evidence %s is unavailable", id)
		}
	}
	summary := fmt.Sprintf("synthesize a note from %d memories (%s): %s", len(evidence), strings.Join(evidence, ", "), consolidationSnippet(note))
	key := "synthesis\x00" + factHash(note)
	added, err := queueConsolidation(ctx, tx, ConsolidationSynthesis, key, summary,
		ConsolidationPayload{Scope: scope, Note: note, Evidence: evidence, Model: model, ModelDigest: digest}, at)
	if err != nil {
		return Consolidation{}, false, err
	}
	var id string
	if err := tx.QueryRowContext(ctx, "SELECT id FROM consolidation WHERE dedupe_key=?", key).Scan(&id); err != nil {
		return Consolidation{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Consolidation{}, false, err
	}
	entry, err := readConsolidation(ctx, db, id)
	return entry, added, err
}

func uniqueStrings(values []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

// consolidationTableExists keeps review commands readable on a database that
// predates schema 9 without migrating it.
func consolidationTableExists(ctx context.Context, q queryer) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='consolidation'").Scan(&n)
	return n == 1, err
}

// GetConsolidation reads one proposal with its payload. It never creates a
// database and returns ErrNoConsolidationQueue on a database from before
// schema 9.
func GetConsolidation(ctx context.Context, db queryer, id string) (Consolidation, error) {
	if !consolidationIDPattern.MatchString(id) {
		return Consolidation{}, fmt.Errorf("invalid consolidation ID")
	}
	exists, err := consolidationTableExists(ctx, db)
	if err != nil {
		return Consolidation{}, err
	}
	if !exists {
		return Consolidation{}, ErrNoConsolidationQueue
	}
	return readConsolidation(ctx, db, id)
}

// ErrNoConsolidationQueue reports a database that has no consolidation table
// yet; a writing command migrates it.
var ErrNoConsolidationQueue = fmt.Errorf("consolidation queue is unavailable; open the database with a writing command such as doctor first")

func redactConsolidationPayload(p *ConsolidationPayload, r redact.Redactor) {
	if p == nil {
		return
	}
	p.Scope = r.Text(p.Scope)
	p.CanonicalID = r.Text(p.CanonicalID)
	p.DuplicateID = r.Text(p.DuplicateID)
	p.OlderFactID = r.Text(p.OlderFactID)
	p.NewerFactID = r.Text(p.NewerFactID)
	p.Note = r.Text(p.Note)
	p.Model = r.Text(p.Model)
	p.ModelDigest = r.Text(p.ModelDigest)
	p.SessionID = r.Text(p.SessionID)
	for i := range p.Evidence {
		p.Evidence[i] = r.Text(p.Evidence[i])
	}
	for i := range p.TurnIDs {
		p.TurnIDs[i] = r.Text(p.TurnIDs[i])
	}
	for i := range p.MemoryIDs {
		p.MemoryIDs[i] = r.Text(p.MemoryIDs[i])
	}
	if p.Claim != nil {
		p.Claim.Subject = r.Text(p.Claim.Subject)
		p.Claim.Predicate = r.Text(p.Claim.Predicate)
		p.Claim.Object = r.Text(p.Claim.Object)
		p.Claim.Quote = r.Text(p.Claim.Quote)
	}
}

func readConsolidation(ctx context.Context, q queryer, id string) (Consolidation, error) {
	var (
		entry   Consolidation
		decided sql.NullInt64
		output  sql.NullString
		undo    sql.NullString
		payload string
	)
	err := q.QueryRowContext(ctx, `SELECT id,kind,state,created_at,decided_at,summary,output_id,undo,payload
FROM consolidation WHERE id=?`, id).Scan(&entry.ID, &entry.Kind, &entry.State, &entry.CreatedAt, &decided, &entry.Summary, &output, &undo, &payload)
	if err != nil {
		return entry, err
	}
	if decided.Valid {
		entry.DecidedAt = &decided.Int64
	}
	entry.OutputID, entry.UndoAvailable = output.String, undo.Valid
	var decoded ConsolidationPayload
	if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
		return entry, fmt.Errorf("reading consolidation payload: %w", err)
	}
	r := redact.Redactor{}
	redactConsolidationPayload(&decoded, r)
	entry.Payload = &decoded
	entry.Summary = r.Text(entry.Summary)
	return entry, nil
}

// ListConsolidation returns proposals newest first, bounded by limit and
// reporting truncation.
func ListConsolidation(ctx context.Context, db queryer, input ConsolidationQuery) ([]Consolidation, bool, error) {
	if input.Limit < 1 || input.Limit > MaxConsolidationList {
		return nil, false, fmt.Errorf("consolidation limit must be 1–%d", MaxConsolidationList)
	}
	if input.State != "" && input.State != "all" && input.State != ConsolidationPending && input.State != ConsolidationApplied &&
		input.State != ConsolidationRejected && input.State != ConsolidationUndone {
		return nil, false, fmt.Errorf("invalid consolidation state")
	}
	if input.Kind != "" && input.Kind != ConsolidationMerge && input.Kind != ConsolidationSupersede &&
		input.Kind != ConsolidationSynthesis && input.Kind != ConsolidationDistill {
		return nil, false, fmt.Errorf("invalid consolidation kind")
	}
	exists, err := consolidationTableExists(ctx, db)
	if err != nil || !exists {
		return []Consolidation{}, false, err
	}
	where, args := "1=1", []any{}
	if input.State != "" && input.State != "all" {
		where += " AND state=?"
		args = append(args, input.State)
	}
	if input.Kind != "" {
		where += " AND kind=?"
		args = append(args, input.Kind)
	}
	args = append(args, input.Limit+1)
	rows, err := db.QueryContext(ctx, `SELECT id,kind,state,created_at,decided_at,summary,output_id,undo IS NOT NULL
FROM consolidation WHERE `+where+` ORDER BY created_at DESC,id LIMIT ?`, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out, truncated := []Consolidation{}, false
	r := redact.Redactor{}
	for rows.Next() {
		var (
			entry   Consolidation
			decided sql.NullInt64
			output  sql.NullString
		)
		if err := rows.Scan(&entry.ID, &entry.Kind, &entry.State, &entry.CreatedAt, &decided, &entry.Summary, &output, &entry.UndoAvailable); err != nil {
			return nil, false, err
		}
		if len(out) == input.Limit {
			truncated = true
			break
		}
		if decided.Valid {
			entry.DecidedAt = &decided.Int64
		}
		entry.OutputID = output.String
		entry.Summary = r.Text(entry.Summary)
		out = append(out, entry)
	}
	return out, truncated, rows.Err()
}

// ApplyConsolidation carries out one pending proposal and records the undo
// snapshot in the same write transaction.
func ApplyConsolidation(ctx context.Context, db *sql.DB, id string, at int64) (Consolidation, error) {
	if !consolidationIDPattern.MatchString(id) || at < 0 {
		return Consolidation{}, fmt.Errorf("invalid consolidation ID or time")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Consolidation{}, err
	}
	defer tx.Rollback()
	entry, err := readConsolidation(ctx, tx, id)
	if err != nil {
		return Consolidation{}, err
	}
	if entry.State != ConsolidationPending || entry.Payload == nil {
		return Consolidation{}, fmt.Errorf("consolidation %s is %s, not pending", id, entry.State)
	}
	var output string
	var undo any
	switch entry.Kind {
	case ConsolidationMerge:
		undo, err = applyMergeProposal(ctx, tx, *entry.Payload, at)
	case ConsolidationSupersede:
		undo, err = applySupersedeProposal(ctx, tx, *entry.Payload, at)
	case ConsolidationSynthesis:
		output, undo, err = applyNoteProposal(ctx, tx, *entry.Payload, "", "", at)
	case ConsolidationDistill:
		var turn string
		if len(entry.Payload.TurnIDs) > 0 {
			turn = entry.Payload.TurnIDs[0]
		}
		output, undo, err = applyNoteProposal(ctx, tx, *entry.Payload, entry.Payload.SessionID, turn, at)
	default:
		err = fmt.Errorf("unknown consolidation kind")
	}
	if err != nil {
		return Consolidation{}, err
	}
	encoded, err := json.Marshal(undo)
	if err != nil || len(encoded) > MaxConsolidationUndoBytes {
		return Consolidation{}, fmt.Errorf("consolidation undo record exceeds %d bytes", MaxConsolidationUndoBytes)
	}
	result, err := tx.ExecContext(ctx, "UPDATE consolidation SET state=?,decided_at=?,output_id=?,undo=? WHERE id=? AND state=?",
		ConsolidationApplied, at, nullString(output), string(encoded), id, ConsolidationPending)
	if err != nil {
		return Consolidation{}, err
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return Consolidation{}, fmt.Errorf("consolidation %s changed concurrently", id)
	}
	if err := tx.Commit(); err != nil {
		return Consolidation{}, err
	}
	DispatchEvent(ctx, db, "consolidation.applied", map[string]any{"id": id, "kind": entry.Kind, "output_id": output, "at": at})
	return readConsolidation(ctx, db, id)
}

func nullString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

type mergeMemoryUndo struct {
	ID          string  `json:"id"`
	Scope       string  `json:"scope"`
	Content     string  `json:"content"`
	Source      string  `json:"source"`
	SessionID   string  `json:"session_id,omitempty"`
	TurnID      string  `json:"turn_id,omitempty"`
	CreatedAt   int64   `json:"created_at"`
	UpdatedAt   *int64  `json:"updated_at,omitempty"`
	ContentHash *string `json:"content_hash,omitempty"`
}

type mergeRevisionUndo struct {
	Revision   int    `json:"revision"`
	Scope      string `json:"scope"`
	Content    string `json:"content"`
	RecordedAt int64  `json:"recorded_at"`
}

type mergeUndoRecord struct {
	CanonicalID string              `json:"canonical_id"`
	Memory      mergeMemoryUndo     `json:"memory"`
	Revisions   []mergeRevisionUndo `json:"revisions"`
	FactIDs     []string            `json:"fact_ids"`
}

// applyMergeProposal keeps the canonical note and deletes the duplicate inside
// the caller's transaction. Its row, revisions and moved claims are kept in the
// undo record; learned-vector caches are rebuildable and are not restored.
func applyMergeProposal(ctx context.Context, tx *sql.Tx, p ConsolidationPayload, at int64) (mergeUndoRecord, error) {
	var undo mergeUndoRecord
	if p.CanonicalID == "" || p.DuplicateID == "" || p.CanonicalID == p.DuplicateID {
		return undo, fmt.Errorf("invalid merge proposal")
	}
	read := func(id string) (scope, content string, err error) {
		err = tx.QueryRowContext(ctx, "SELECT scope,substr(content,1,65537) FROM memories WHERE id=?", id).Scan(&scope, &content)
		return scope, content, err
	}
	canonicalScope, canonicalContent, err := read(p.CanonicalID)
	if err != nil {
		return undo, fmt.Errorf("canonical memory is unavailable: %w", err)
	}
	duplicateScope, duplicateContent, err := read(p.DuplicateID)
	if err != nil {
		return undo, fmt.Errorf("duplicate memory is unavailable: %w", err)
	}
	if canonicalScope != duplicateScope || normalizeForDedup(canonicalContent) != normalizeForDedup(duplicateContent) {
		return undo, fmt.Errorf("memories are no longer duplicates")
	}
	var claims int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM facts WHERE evidence_id=?", p.DuplicateID).Scan(&claims); err != nil {
		return undo, err
	}
	if duplicateContent != canonicalContent && claims > 0 {
		return undo, fmt.Errorf("duplicate has claims but its text differs; merge manually")
	}
	var imports int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM memory_imports WHERE memory_id=?", p.DuplicateID).Scan(&imports); err != nil {
		return undo, err
	}
	if imports > 0 {
		return undo, fmt.Errorf("duplicate memory is source-owned and cannot be merged")
	}
	undo.CanonicalID = p.CanonicalID
	var updated sql.NullInt64
	var contentHash sql.NullString
	var session, turn sql.NullString
	if err := tx.QueryRowContext(ctx, "SELECT scope,substr(content,1,65537),COALESCE(source,''),session_id,turn_id,created_at,updated_at,content_hash FROM memories WHERE id=?",
		p.DuplicateID).Scan(&undo.Memory.Scope, &undo.Memory.Content, &undo.Memory.Source, &session, &turn, &undo.Memory.CreatedAt, &updated, &contentHash); err != nil {
		return undo, err
	}
	undo.Memory.ID = p.DuplicateID
	if session.Valid {
		undo.Memory.SessionID = session.String
	}
	if turn.Valid {
		undo.Memory.TurnID = turn.String
	}
	if updated.Valid {
		undo.Memory.UpdatedAt = &updated.Int64
	}
	if contentHash.Valid {
		undo.Memory.ContentHash = &contentHash.String
	}
	undo.Revisions = []mergeRevisionUndo{}
	rows, err := tx.QueryContext(ctx, "SELECT revision,scope,content,recorded_at FROM memory_revisions WHERE memory_id=? ORDER BY revision", p.DuplicateID)
	if err != nil {
		return undo, err
	}
	for rows.Next() {
		var revision mergeRevisionUndo
		if err := rows.Scan(&revision.Revision, &revision.Scope, &revision.Content, &revision.RecordedAt); err != nil {
			rows.Close()
			return undo, err
		}
		undo.Revisions = append(undo.Revisions, revision)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return undo, err
	}
	undo.FactIDs = []string{}
	rows, err = tx.QueryContext(ctx, "SELECT id FROM facts WHERE evidence_id=? ORDER BY id", p.DuplicateID)
	if err != nil {
		return undo, err
	}
	for rows.Next() {
		var factID string
		if err := rows.Scan(&factID); err != nil {
			rows.Close()
			return undo, err
		}
		undo.FactIDs = append(undo.FactIDs, factID)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return undo, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE facts SET evidence_id=? WHERE evidence_id=?", p.CanonicalID, p.DuplicateID); err != nil {
		return undo, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM memories WHERE id=?", p.DuplicateID); err != nil {
		return undo, err
	}
	return undo, nil
}

type supersedeUndoRecord struct {
	FactID       string `json:"fact_id"`
	AppliedAt    int64  `json:"applied_at"`
	WasRetracted *int64 `json:"was_retracted,omitempty"`
}

func applySupersedeProposal(ctx context.Context, tx *sql.Tx, p ConsolidationPayload, at int64) (supersedeUndoRecord, error) {
	undo := supersedeUndoRecord{FactID: p.OlderFactID, AppliedAt: at}
	if p.OlderFactID == "" || p.NewerFactID == "" || p.OlderFactID == p.NewerFactID {
		return undo, fmt.Errorf("invalid supersede proposal")
	}
	var retracted sql.NullInt64
	if err := tx.QueryRowContext(ctx, "SELECT retracted_at FROM facts WHERE id=?", p.OlderFactID).Scan(&retracted); err != nil {
		return undo, fmt.Errorf("older claim is unavailable: %w", err)
	}
	if retracted.Valid {
		return undo, fmt.Errorf("older claim is already retracted")
	}
	var newer int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM facts WHERE id=? AND retracted_at IS NULL", p.NewerFactID).Scan(&newer); err != nil {
		return undo, err
	}
	if newer != 1 {
		return undo, fmt.Errorf("newer claim is unavailable")
	}
	// The contradiction may have disappeared between review and apply.
	readClaim := func(id string) (openClaim, error) {
		var c openClaim
		var validTo, retracted sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT id,scope,subject,predicate,object,valid_from,recorded_at,is_exclusive,valid_to,retracted_at
FROM facts WHERE id=?`, id).Scan(&c.id, &c.scope, &c.subject, &c.predicate, &c.object, &c.validFrom, &c.recorded, &c.exclusive, &validTo, &retracted)
		c.explicit = validTo.Valid
		c.retracted = retracted.Valid
		return c, err
	}
	older, err := readClaim(p.OlderFactID)
	if err != nil {
		return undo, err
	}
	latest, err := readClaim(p.NewerFactID)
	if err != nil {
		return undo, err
	}
	if older.retracted || latest.retracted || !claimPrecedes(older, latest) || !contradictsClaim(older, latest) {
		return undo, fmt.Errorf("claims are no longer contradictory")
	}
	if _, err := tx.ExecContext(ctx, "UPDATE facts SET retracted_at=? WHERE id=? AND retracted_at IS NULL", at, p.OlderFactID); err != nil {
		return undo, err
	}
	return undo, nil
}

type noteUndoRecord struct {
	MemoryID string `json:"memory_id"`
}

func applyNoteProposal(ctx context.Context, tx *sql.Tx, p ConsolidationPayload, sessionID, turnID string, at int64) (string, noteUndoRecord, error) {
	undo := noteUndoRecord{}
	note := strings.TrimSpace(p.Note)
	scope := p.Scope
	if scope == "" {
		scope = "project"
	}
	for _, id := range p.Evidence {
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM memories WHERE id=?", id).Scan(&exists); err != nil {
			return "", undo, err
		}
		if exists != 1 {
			return "", undo, fmt.Errorf("synthesis evidence %s is unavailable", id)
		}
	}
	var err error
	if note, scope, err = redactMemoryText(note, scope); err != nil {
		return "", undo, err
	}
	if len(sessionID) > 256 || len(turnID) > 256 {
		return "", undo, fmt.Errorf("invalid source reference")
	}
	id, err := newMemoryID(ctx, tx)
	if err != nil {
		return "", undo, err
	}
	if err := rememberTx(ctx, tx, id, scope, note, "manual", sessionID, turnID, at); err != nil {
		return "", undo, err
	}
	undo.MemoryID = id
	return id, undo, nil
}

// ConsolidationUndoRecord returns the stored undo snapshot of an applied
// proposal for inspection. It is raw JSON and can be large (up to 4 MiB).
func ConsolidationUndoRecord(ctx context.Context, db queryer, id string) (json.RawMessage, error) {
	if !consolidationIDPattern.MatchString(id) {
		return nil, fmt.Errorf("invalid consolidation ID")
	}
	exists, err := consolidationTableExists(ctx, db)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNoConsolidationQueue
	}
	var undo sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT undo FROM consolidation WHERE id=?", id).Scan(&undo); err != nil {
		return nil, err
	}
	if !undo.Valid {
		return nil, fmt.Errorf("consolidation %s has no undo record", id)
	}
	redacted, err := (redact.Redactor{}).JSON([]byte(undo.String))
	if err != nil {
		return nil, fmt.Errorf("redacting consolidation undo record: %w", err)
	}
	return json.RawMessage(redacted), nil
}

// RejectConsolidation dismisses a pending proposal. Its deterministic key stays
// reserved, so a later scan does not propose it again.
func RejectConsolidation(ctx context.Context, db *sql.DB, id string, at int64) error {
	if !consolidationIDPattern.MatchString(id) || at < 0 {
		return fmt.Errorf("invalid consolidation ID or time")
	}
	result, err := db.ExecContext(ctx, "UPDATE consolidation SET state=?,decided_at=? WHERE id=? AND state=?", ConsolidationRejected, at, id, ConsolidationPending)
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return fmt.Errorf("consolidation %s is not pending", id)
	}
	return nil
}

// forgetConsolidation removes the text of a memory that is about to be deleted
// from the queue, in every state. The payload and the output ID name every
// memory that a summary or an undo record can quote. A proposal that refers to
// the memory or to one of its claims is deleted, and so are those of a
// duplicate that was merged into it. Only a retraction of another memory's
// claim stays, without the text, because it can still be undone.
func forgetConsolidation(ctx context.Context, tx *sql.Tx, id, content, session string) error {
	type proposal struct {
		id, kind, state, output string
		payload                 ConsolidationPayload
	}
	rows, err := tx.QueryContext(ctx, "SELECT id,kind,state,COALESCE(output_id,''),payload FROM consolidation")
	if err != nil {
		return err
	}
	defer rows.Close()
	var proposals []proposal
	for rows.Next() {
		var p proposal
		var payload string
		if err := rows.Scan(&p.id, &p.kind, &p.state, &p.output, &payload); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(payload), &p.payload); err != nil {
			return fmt.Errorf("reading consolidation payload: %w", err)
		}
		proposals = append(proposals, p)
	}
	if err := rows.Err(); err != nil || len(proposals) == 0 {
		return err
	}
	gone := map[string]bool{id: true} // memories, and the claims they are evidence of
	claims, err := tx.QueryContext(ctx, "SELECT id FROM facts WHERE evidence_id=?", id)
	if err != nil {
		return err
	}
	defer claims.Close()
	for claims.Next() {
		var claim string
		if err := claims.Scan(&claim); err != nil {
			return err
		}
		gone[claim] = true
	}
	if err := claims.Err(); err != nil {
		return err
	}
	for again := true; again; {
		again = false
		for i, p := range proposals {
			// A lesson lists only some of the turns that state it.
			refers := gone[p.output] || p.kind == ConsolidationDistill && p.payload.SessionID == session && strings.Contains(content, p.payload.Note)
			for _, name := range append([]string{p.payload.CanonicalID, p.payload.DuplicateID, p.payload.OlderFactID, p.payload.NewerFactID},
				append(p.payload.Evidence, p.payload.MemoryIDs...)...) {
				refers = refers || gone[name]
			}
			if !refers || p.id == "" {
				continue
			}
			proposals[i].id = "" // done
			if p.kind == ConsolidationSupersede && p.state == ConsolidationApplied && !gone[p.payload.OlderFactID] {
				if _, err := tx.ExecContext(ctx, "UPDATE consolidation SET summary=? WHERE id=?",
					fmt.Sprintf("retract fact %s in favor of fact %s, whose memory was forgotten", p.payload.OlderFactID, p.payload.NewerFactID), p.id); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM consolidation WHERE id=?", p.id); err != nil {
				return err
			}
			// The duplicate of an applied merge exists only in the undo
			// record. Other notes may have been merged into it before.
			if p.kind == ConsolidationMerge && p.state == ConsolidationApplied && !gone[p.payload.DuplicateID] {
				gone[p.payload.DuplicateID], again = true, true
			}
		}
	}
	return nil
}

// UndoConsolidation reverses an applied proposal. A merge restores the
// duplicate note with its revisions and claims, a supersede reopens the claim,
// and a synthesis or distillation removes the note it created.
func UndoConsolidation(ctx context.Context, db *sql.DB, id string, at int64) error {
	if !consolidationIDPattern.MatchString(id) || at < 0 {
		return fmt.Errorf("invalid consolidation ID or time")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	entry, err := readConsolidation(ctx, tx, id)
	if err != nil {
		return err
	}
	if entry.State != ConsolidationApplied {
		return fmt.Errorf("consolidation %s is %s, not applied", id, entry.State)
	}
	var undo string
	if err := tx.QueryRowContext(ctx, "SELECT undo FROM consolidation WHERE id=?", id).Scan(&undo); err != nil {
		return err
	}
	switch entry.Kind {
	case ConsolidationMerge:
		var record mergeUndoRecord
		if err := json.Unmarshal([]byte(undo), &record); err != nil {
			return err
		}
		err = undoMergeProposal(ctx, tx, record)
	case ConsolidationSupersede:
		var record supersedeUndoRecord
		if err := json.Unmarshal([]byte(undo), &record); err != nil {
			return err
		}
		err = undoSupersedeProposal(ctx, tx, record)
	case ConsolidationSynthesis, ConsolidationDistill:
		var record noteUndoRecord
		if err := json.Unmarshal([]byte(undo), &record); err != nil {
			return err
		}
		err = undoNoteProposal(ctx, tx, record)
	default:
		err = fmt.Errorf("unknown consolidation kind")
	}
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, "UPDATE consolidation SET state=?,decided_at=? WHERE id=? AND state=?", ConsolidationUndone, at, id, ConsolidationApplied)
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return fmt.Errorf("consolidation %s changed concurrently", id)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	DispatchEvent(ctx, db, "consolidation.undone", map[string]any{"id": id, "kind": entry.Kind, "at": at})
	return nil
}

func undoMergeProposal(ctx context.Context, tx *sql.Tx, record mergeUndoRecord) error {
	var canonical int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM memories WHERE id=?", record.CanonicalID).Scan(&canonical); err != nil {
		return err
	}
	if canonical != 1 {
		return fmt.Errorf("cannot undo merge: canonical memory %s was removed", record.CanonicalID)
	}
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM memories WHERE id=?", record.Memory.ID).Scan(&exists); err != nil {
		return err
	}
	if exists != 0 {
		return fmt.Errorf("cannot undo merge: memory %s already exists", record.Memory.ID)
	}
	m := record.Memory
	var updated, hash any
	if m.UpdatedAt != nil {
		updated = *m.UpdatedAt
	}
	if m.ContentHash != nil {
		hash = *m.ContentHash
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO memories(id,scope,content,source,session_id,turn_id,created_at,updated_at,content_hash)
VALUES(?,?,?,?,?,?,?,?,?)`, m.ID, m.Scope, m.Content, m.Source, nullString(m.SessionID), nullString(m.TurnID), m.CreatedAt, updated, hash); err != nil {
		return err
	}
	for _, revision := range record.Revisions {
		if _, err := tx.ExecContext(ctx, "INSERT INTO memory_revisions(memory_id,revision,scope,content,recorded_at) VALUES(?,?,?,?,?)",
			m.ID, revision.Revision, revision.Scope, revision.Content, revision.RecordedAt); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO embeddings(memory_id,dim,vector) VALUES(?,?,?) ON CONFLICT(memory_id) DO UPDATE SET dim=excluded.dim,vector=excluded.vector",
		m.ID, embed.Dim, embed.Encode(embed.Embed(m.Content))); err != nil {
		return err
	}
	for _, factID := range record.FactIDs {
		if _, err := tx.ExecContext(ctx, "UPDATE facts SET evidence_id=? WHERE id=? AND evidence_id=?", m.ID, factID, record.CanonicalID); err != nil {
			return err
		}
	}
	return nil
}

func undoSupersedeProposal(ctx context.Context, tx *sql.Tx, record supersedeUndoRecord) error {
	var retracted sql.NullInt64
	if err := tx.QueryRowContext(ctx, "SELECT retracted_at FROM facts WHERE id=?", record.FactID).Scan(&retracted); err != nil {
		return fmt.Errorf("cannot undo: claim %s was removed: %w", record.FactID, err)
	}
	if !retracted.Valid || retracted.Int64 != record.AppliedAt {
		return fmt.Errorf("cannot undo: claim %s changed since consolidation", record.FactID)
	}
	_, err := tx.ExecContext(ctx, "UPDATE facts SET retracted_at=? WHERE id=?", record.WasRetracted, record.FactID)
	return err
}

func undoNoteProposal(ctx context.Context, tx *sql.Tx, record noteUndoRecord) error {
	if record.MemoryID == "" {
		return fmt.Errorf("invalid undo record")
	}
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM memories WHERE id=?", record.MemoryID).Scan(&exists); err != nil {
		return err
	}
	if exists != 1 {
		return fmt.Errorf("cannot undo: created memory %s was removed", record.MemoryID)
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM memories WHERE id=?", record.MemoryID)
	return err
}
