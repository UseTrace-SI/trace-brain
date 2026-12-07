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
