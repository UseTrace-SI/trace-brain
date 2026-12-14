package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func consolidationDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func seedNote(t *testing.T, db *sql.DB, id, content string, at int64) {
	t.Helper()
	if err := Remember(context.Background(), db, id, "project", content, "manual", at); err != nil {
		t.Fatal(err)
	}
}

func pendingProposals(t *testing.T, db *sql.DB) []Consolidation {
	t.Helper()
	entries, _, err := ListConsolidation(context.Background(), db, ConsolidationQuery{State: ConsolidationPending, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestConsolidationMergeIsReviewableAndUndoable(t *testing.T) {
	ctx := context.Background()
	db := consolidationDB(t)
	seedNote(t, db, "mem-a", "We use Vitest for tests.", 100)
	seedNote(t, db, "mem-b", "We use Vitest for tests.", 200)
	fact, err := AssertFact(ctx, db, Fact{Scope: "project", Subject: "tests", Predicate: "uses", Object: "vitest", EvidenceID: "mem-b", ValidFrom: 250, Exclusive: true}, 300)
	if err != nil {
		t.Fatal(err)
	}
	scan, err := ScanConsolidation(ctx, db, 400)
	if err != nil || scan.Merges != 1 || scan.Supersedes != 0 {
		t.Fatalf("scan: %+v %v", scan, err)
	}
	again, err := ScanConsolidation(ctx, db, 401)
	if err != nil || again.Merges != 0 || again.AlreadyQueued != 1 {
		t.Fatalf("second scan was not idempotent: %+v %v", again, err)
	}
	pending := pendingProposals(t, db)
	if len(pending) != 1 || pending[0].Kind != ConsolidationMerge {
		t.Fatalf("pending: %+v", pending)
	}
	applied, err := ApplyConsolidation(ctx, db, pending[0].ID, 500)
	if err != nil || applied.State != ConsolidationApplied || !applied.UndoAvailable {
		t.Fatalf("apply: %+v %v", applied, err)
	}
	if n := memoryCount(t, db, "mem-b"); n != 0 {
		t.Fatalf("duplicate survived the merge: %d", n)
	}
	var evidence string
	if err := db.QueryRow("SELECT evidence_id FROM facts WHERE id=?", fact.ID).Scan(&evidence); err != nil || evidence != "mem-a" {
		t.Fatalf("claim was not moved to the canonical note: %q %v", evidence, err)
	}
	if err := UndoConsolidation(ctx, db, pending[0].ID, 600); err != nil {
		t.Fatal(err)
	}
	if n := memoryCount(t, db, "mem-b"); n != 1 {
		t.Fatalf("undo did not restore the duplicate: %d", n)
	}
	var content string
	if err := db.QueryRow("SELECT content FROM memories WHERE id='mem-b'").Scan(&content); err != nil || content != "We use Vitest for tests." {
		t.Fatalf("restored content: %q %v", content, err)
	}
	var revisions int
	if err := db.QueryRow("SELECT count(*) FROM memory_revisions WHERE memory_id='mem-b'").Scan(&revisions); err != nil || revisions != 1 {
		t.Fatalf("revisions not restored: %d %v", revisions, err)
	}
	if err := db.QueryRow("SELECT evidence_id FROM facts WHERE id=?", fact.ID).Scan(&evidence); err != nil || evidence != "mem-b" {
		t.Fatalf("claim was not moved back: %q %v", evidence, err)
	}
	if err := UndoConsolidation(ctx, db, pending[0].ID, 601); err == nil {
		t.Fatal("undid an already-undone proposal")
	}
}

func memoryCount(t *testing.T, db *sql.DB, id string) int {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM memories WHERE id=?", id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestConsolidationMergeKeepsClaimsAttachedWhenTextDiffers(t *testing.T) {
	ctx := context.Background()
	db := consolidationDB(t)
	seedNote(t, db, "mem-a", "We use Vitest for tests.", 100)
	seedNote(t, db, "mem-b", "WE USE VITEST FOR TESTS.", 200)
	if _, err := AssertFact(ctx, db, Fact{Scope: "project", Subject: "tests", Predicate: "uses", Object: "vitest", EvidenceID: "mem-b", ValidFrom: 250}, 300); err != nil {
		t.Fatal(err)
	}
	scan, err := ScanConsolidation(ctx, db, 400)
	if err != nil || scan.Merges != 0 {
		t.Fatalf("near-duplicate with claims was queued: %+v %v", scan, err)
	}
	// Without claims the same normalized duplicate is safe to merge.
	if _, err := db.Exec("DELETE FROM facts"); err != nil {
		t.Fatal(err)
	}
	scan, err = ScanConsolidation(ctx, db, 401)
	if err != nil || scan.Merges != 1 {
		t.Fatalf("claim-free near-duplicate was not queued: %+v %v", scan, err)
	}
	if _, err := ApplyConsolidation(ctx, db, pendingProposals(t, db)[0].ID, 500); err != nil {
		t.Fatal(err)
	}
	if memoryCount(t, db, "mem-b") != 0 {
		t.Fatal("near-duplicate survived")
	}
}

func TestConsolidationSupersedeAppliesAndUndoes(t *testing.T) {
	ctx := context.Background()
	db := consolidationDB(t)
	seedNote(t, db, "mem-a", "Storage uses SQLite.", 1)
	seedNote(t, db, "mem-b", "Storage now uses Postgres.", 2)
	hash := factHash("Storage uses SQLite.")
	// A database written by an older release or another writer can hold two
	// open exclusive values; the assertion path now rejects that directly.
	if _, err := db.Exec(`INSERT INTO facts VALUES('fact-00000000000000000000000000000001','project','storage','uses','sqlite',100,NULL,100,NULL,'mem-a',?,1);
INSERT INTO facts VALUES('fact-00000000000000000000000000000002','project','storage','uses','postgres',200,NULL,200,NULL,'mem-b',?,1)`, hash, factHash("Storage now uses Postgres.")); err != nil {
		t.Fatal(err)
	}
	scan, err := ScanConsolidation(ctx, db, 300)
	if err != nil || scan.Supersedes != 1 || scan.Merges != 0 {
		t.Fatalf("scan: %+v %v", scan, err)
	}
	pending := pendingProposals(t, db)
	if len(pending) != 1 || pending[0].Kind != ConsolidationSupersede {
		t.Fatalf("pending: %+v", pending)
	}
	detail, err := GetConsolidation(ctx, db, pending[0].ID)
	if err != nil || detail.Payload.OlderFactID != "fact-00000000000000000000000000000001" {
		t.Fatalf("pending detail: %+v %v", detail, err)
	}
	if _, err := ApplyConsolidation(ctx, db, pending[0].ID, 400); err != nil {
		t.Fatal(err)
	}
	var retracted sql.NullInt64
	if err := db.QueryRow("SELECT retracted_at FROM facts WHERE id='fact-00000000000000000000000000000001'").Scan(&retracted); err != nil || !retracted.Valid || retracted.Int64 != 400 {
		t.Fatalf("claim not retracted: %+v %v", retracted, err)
	}
	if err := UndoConsolidation(ctx, db, pending[0].ID, 500); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT retracted_at FROM facts WHERE id='fact-00000000000000000000000000000001'").Scan(&retracted); err != nil || retracted.Valid {
		t.Fatalf("undo did not reopen the claim: %+v %v", retracted, err)
	}
}

func TestSynthesisProposalCarriesEvidenceAndUndoes(t *testing.T) {
	ctx := context.Background()
	db := consolidationDB(t)
	seedNote(t, db, "mem-a", "Payments use Stripe for cards.", 100)
	seedNote(t, db, "mem-b", "Refunds go through Stripe.", 200)
	entry, added, err := QueueSynthesis(ctx, db, "Payments and refunds both use Stripe.", []string{"mem-b", "mem-a", "mem-b"}, "project", "model:1", strings.Repeat("d", 64), 300)
	if err != nil || !added || entry.Kind != ConsolidationSynthesis || len(entry.Payload.Evidence) != 2 {
		t.Fatalf("queue synthesis: %+v %v", entry, err)
	}
	if _, added, err := QueueSynthesis(ctx, db, "Payments and refunds both use Stripe.", []string{"mem-a"}, "project", "model:1", strings.Repeat("d", 64), 301); err != nil || added {
		t.Fatalf("equivalent synthesis was queued twice: %v %v", added, err)
	}
	if _, _, err := QueueSynthesis(ctx, db, "note", []string{"mem-missing"}, "project", "model:1", strings.Repeat("d", 64), 302); err == nil {
		t.Fatal("accepted missing evidence")
	}
	applied, err := ApplyConsolidation(ctx, db, entry.ID, 400)
	if err != nil || applied.OutputID == "" {
		t.Fatalf("apply synthesis: %+v %v", applied, err)
	}
	note, err := Get(ctx, db, applied.OutputID)
	if err != nil || note.Content != "Payments and refunds both use Stripe." || note.Source != "manual" {
		t.Fatalf("synthesized note: %+v %v", note, err)
	}
	if err := UndoConsolidation(ctx, db, entry.ID, 500); err != nil {
		t.Fatal(err)
	}
	if memoryCount(t, db, applied.OutputID) != 0 {
		t.Fatal("undo kept the synthesized note")
	}
}

func TestConsolidationQueueStatesAndFilters(t *testing.T) {
	ctx := context.Background()
	db := consolidationDB(t)
	seedNote(t, db, "mem-a", "same note", 100)
	seedNote(t, db, "mem-b", "same note", 200)
	if _, err := ScanConsolidation(ctx, db, 300); err != nil {
		t.Fatal(err)
	}
	pending := pendingProposals(t, db)
	if len(pending) != 1 {
		t.Fatalf("pending: %+v", pending)
	}
	if err := RejectConsolidation(ctx, db, pending[0].ID, 400); err != nil {
		t.Fatal(err)
	}
	if entries, _, err := ListConsolidation(ctx, db, ConsolidationQuery{State: ConsolidationRejected, Limit: 10}); err != nil || len(entries) != 1 || entries[0].State != ConsolidationRejected {
		t.Fatalf("rejected listing: %+v %v", entries, err)
	}
	if _, err := ApplyConsolidation(ctx, db, pending[0].ID, 500); err == nil {
		t.Fatal("applied a rejected proposal")
	}
	// The deterministic key stays reserved after a rejection.
	scan, err := ScanConsolidation(ctx, db, 501)
	if err != nil || scan.Merges != 0 || scan.AlreadyQueued != 1 {
		t.Fatalf("rejected proposal was queued again: %+v %v", scan, err)
	}
	if entries, _, err := ListConsolidation(ctx, db, ConsolidationQuery{Kind: ConsolidationSupersede, Limit: 10}); err != nil || len(entries) != 0 {
		t.Fatalf("kind filter: %+v %v", entries, err)
	}
	if _, _, err := ListConsolidation(ctx, db, ConsolidationQuery{Limit: 0}); err == nil {
		t.Fatal("accepted an unbounded listing")
	}
}

func TestConsolidationPayloadsAreRedactedAndBounded(t *testing.T) {
	ctx := context.Background()
	db := consolidationDB(t)
	secret := "sk-abcdefghijklmnopqrstuvwxyz1234567890"
	seedNote(t, db, "mem-a", "deploy key "+secret, 100)
	seedNote(t, db, "mem-b", "deploy key "+secret, 200)
	if _, err := ScanConsolidation(ctx, db, 300); err != nil {
		t.Fatal(err)
	}
	entries := pendingProposals(t, db)
	if len(entries) != 1 {
		t.Fatalf("pending: %+v", entries)
	}
	detail, err := GetConsolidation(ctx, db, entries[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(detail)
	if strings.Contains(string(raw), secret) || !strings.Contains(string(raw), "redacted") {
		t.Fatalf("proposal leaked a secret: %s", raw)
	}
}

func TestRegressionConsolidationSupersedeNegatedPredicatesAndBackdatedApply(t *testing.T) {
	ctx := context.Background()
	db := consolidationDB(t)
	seedNote(t, db, "mem-1", "Project uses Redis.", 1)
	seedNote(t, db, "mem-2", "Project stopped using Redis.", 2)
	seedNote(t, db, "mem-3", "Project uses Postgres.", 3)
	seedNote(t, db, "mem-4", "Project depends on lodash.", 4)
	seedNote(t, db, "mem-5", "Project dropped dependency lodash.", 5)

	// 1. uses/stopped_using with a later unrelated claim (uses postgres) at the
	// tail of the same canonical predicate family, PLUS older has a higher
	// recorded_at than newer (backdated claim) to verify scan/apply alignment.
	if _, err := db.Exec(`
INSERT INTO facts VALUES('fact-00000000000000000000000000000011','project','project','uses','redis',100,NULL,500,NULL,'mem-1',?,0);
INSERT INTO facts VALUES('fact-00000000000000000000000000000012','project','project','stopped_using','redis',200,NULL,200,NULL,'mem-2',?,0);
INSERT INTO facts VALUES('fact-00000000000000000000000000000013','project','project','uses','postgres',300,NULL,300,NULL,'mem-3',?,0);
INSERT INTO facts VALUES('fact-00000000000000000000000000000021','project','project','depends_on','lodash',100,NULL,100,NULL,'mem-4',?,0);
INSERT INTO facts VALUES('fact-00000000000000000000000000000022','project','project','dropped_dependency','lodash',200,NULL,200,NULL,'mem-5',?,0);`,
		factHash("Project uses Redis."),
		factHash("Project stopped using Redis."),
		factHash("Project uses Postgres."),
		factHash("Project depends on lodash."),
		factHash("Project dropped dependency lodash.")); err != nil {
		t.Fatal(err)
	}

	scan, err := ScanConsolidation(ctx, db, 600)
	if err != nil {
		t.Fatal(err)
	}
	if scan.Supersedes != 2 || scan.Merges != 0 {
		t.Fatalf("expected 2 negated-predicate supersede proposals, got: %+v", scan)
	}
	pending := pendingProposals(t, db)
	if len(pending) != 2 {
		t.Fatalf("expected 2 pending proposals, got %d: %+v", len(pending), pending)
	}
	appliedOlder := map[string]string{}
	for _, p := range pending {
		detail, err := GetConsolidation(ctx, db, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		appliedOlder[detail.Payload.OlderFactID] = detail.Payload.NewerFactID
		if _, err := ApplyConsolidation(ctx, db, p.ID, 700); err != nil {
			t.Fatalf("apply %s (%s -> %s) failed: %v", p.ID, detail.Payload.OlderFactID, detail.Payload.NewerFactID, err)
		}
	}
	if appliedOlder["fact-00000000000000000000000000000011"] != "fact-00000000000000000000000000000012" {
		t.Fatalf("uses/stopped_using pair not superseded properly: %+v", appliedOlder)
	}
	if appliedOlder["fact-00000000000000000000000000000021"] != "fact-00000000000000000000000000000022" {
		t.Fatalf("depends_on/dropped_dependency pair not superseded properly: %+v", appliedOlder)
	}
}

func TestRegressionConsolidationReadRedactsPayloadAndUndoJSON(t *testing.T) {
	ctx := context.Background()
	db := consolidationDB(t)
	secret := "ghp_abcdefghijklmnopqrstuvwxyz123456"
	rawPayload := `{"scope":"project ` + secret + `","note":"deploy ` + secret + `","session_id":"sess-` + secret + `","model":"m-` + secret + `","evidence":["ev-` + secret + `"],"turn_ids":["t-` + secret + `"],"memory_ids":["m-` + secret + `"],"claim":{"subject":"sub ` + secret + `","predicate":"uses","object":"obj ` + secret + `","quote":"quote ` + secret + `"}}`
	rawUndo := `{"canonical_id":"mem-a","memory":{"id":"mem-b","scope":"project","content":"legacy note ` + secret + `","source":"manual","created_at":1},"revisions":[{"revision":1,"scope":"project","content":"rev ` + secret + `","recorded_at":1}],"fact_ids":[]}`
	const id = "con-0123456789abcdef0123456789abcdef"
	if _, err := db.Exec(`INSERT INTO consolidation(id,dedupe_key,kind,state,created_at,decided_at,summary,payload,output_id,undo)
VALUES(?,?,?,?,?,?,?,?,?,?)`, id, "raw-legacy-secret", ConsolidationDistill, ConsolidationApplied, 100, 200, "summary "+secret, rawPayload, "mem-out", rawUndo); err != nil {
		t.Fatal(err)
	}
	entry, err := GetConsolidation(ctx, db, id)
	if err != nil {
		t.Fatal(err)
	}
	entryJSON, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(entryJSON), secret) || !strings.Contains(string(entryJSON), "redacted") {
		t.Fatalf("GetConsolidation leaked secret in payload or summary: %s", entryJSON)
	}
	undoJSON, err := ConsolidationUndoRecord(ctx, db, id)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(undoJSON) || strings.Contains(string(undoJSON), secret) || !strings.Contains(string(undoJSON), "redacted") {
		t.Fatalf("ConsolidationUndoRecord leaked secret: %s", undoJSON)
	}
}
