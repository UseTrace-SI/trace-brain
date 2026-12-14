package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

func seedTurn(t *testing.T, db *sql.DB, id, session, turn, content string, at int64) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO memories(id,scope,content,source,session_id,turn_id,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		id, "project", content, "trace-import", session, turn, at, at); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO memory_source_times(memory_id,source_at) VALUES(?,?) ON CONFLICT(memory_id) DO UPDATE SET source_at=excluded.source_at", id, at); err != nil {
		t.Fatal(err)
	}
}

func TestSessionDistillationDropsNoiseAndResolvesContradictions(t *testing.T) {
	ctx := context.Background()
	db := consolidationDB(t)
	// Noisy: a question and a hedge produce no lesson.
	seedTurn(t, db, "n1", "s-noise", "n1", "Turn n1 (session s-noise, seq 1): Can you explain the build? Maybe we should use Redis.", 100)
	seedTurn(t, db, "n2", "s-noise", "n2", "Turn n2 (session s-noise, seq 2): I wonder whether the cache is slow.", 200)
	// Contradictory: only the final decision survives.
	seedTurn(t, db, "c1", "s-flip", "c1", "Turn c1 (session s-flip, seq 1): We use SQLite for storage.", 300)
	seedTurn(t, db, "c2", "s-flip", "c2", "Turn c2 (session s-flip, seq 2): We no longer use SQLite for storage.", 400)
	// Ordinary decisions, with a repeated statement in two turns.
	seedTurn(t, db, "d1", "s-decide", "d1", "Turn d1 (session s-decide, seq 1): We use Vitest for tests.", 500)
	seedTurn(t, db, "d2", "s-decide", "d2", "Turn d2 (session s-decide, seq 2): Always run gofmt before committing.", 600)
	seedTurn(t, db, "d3", "s-decide", "d3", "Turn d3 (session s-decide, seq 3): We use Vitest for tests.", 700)
	report, err := ScanSessionDistillation(ctx, db, "", 100, 800)
	if err != nil {
		t.Fatal(err)
	}
	if report.Sessions != 3 || report.Queued != 3 {
		t.Fatalf("distill report: %+v", report)
	}
	entries, _, err := ListConsolidation(ctx, db, ConsolidationQuery{Kind: ConsolidationDistill, Limit: 100})
	if err != nil || len(entries) != 3 {
		t.Fatalf("distill queue: %+v %v", entries, err)
	}
	found := map[string]Consolidation{}
	for _, entry := range entries {
		detail, err := GetConsolidation(ctx, db, entry.ID)
		if err != nil {
			t.Fatal(err)
		}
		found[detail.Payload.Claim.Subject+" "+detail.Payload.Claim.Predicate+" "+detail.Payload.Claim.Object] = detail
	}
	if _, ok := found["storage uses sqlite"]; ok {
		t.Fatalf("reversed decision was queued: %+v", found)
	}
	if _, ok := found["storage stopped_using sqlite"]; !ok {
		t.Fatalf("final decision was not queued: %+v", found)
	}
	repeated := found["tests uses vitest"]
	if len(repeated.Payload.TurnIDs) != 2 || repeated.Payload.TurnIDs[0] != "d1" || repeated.Payload.TurnIDs[1] != "d3" {
		t.Fatalf("restated lesson lost provenance: %+v", repeated.Payload)
	}
	if repeated.Payload.SessionID != "s-decide" || repeated.Payload.Claim.Quote != "We use Vitest for tests." {
		t.Fatalf("lesson payload: %+v", repeated.Payload)
	}
	applied, err := ApplyConsolidation(ctx, db, repeated.ID, 900)
	if err != nil {
		t.Fatal(err)
	}
	note, err := Get(ctx, db, applied.OutputID)
	if err != nil || note.SessionID != "s-decide" || note.TurnID != "d1" || note.Content != "We use Vitest for tests." {
		t.Fatalf("distilled note: %+v %v", note, err)
	}
	if err := UndoConsolidation(ctx, db, repeated.ID, 1000); err != nil {
		t.Fatal(err)
	}
	if memoryCount(t, db, applied.OutputID) != 0 {
		t.Fatal("undo kept the distilled note")
	}
}

func TestSessionDistillationFiltersOneSession(t *testing.T) {
	ctx := context.Background()
	db := consolidationDB(t)
	seedTurn(t, db, "a1", "s-a", "a1", "Turn a1 (session s-a, seq 1): We use Bazel for builds.", 100)
	seedTurn(t, db, "b1", "s-b", "b1", "Turn b1 (session s-b, seq 1): We use Ruff for linting.", 200)
	report, err := ScanSessionDistillation(ctx, db, "s-b", 100, 300)
	if err != nil || report.Sessions != 1 || report.Queued != 1 {
		t.Fatalf("filtered distill: %+v %v", report, err)
	}
	entries, _, err := ListConsolidation(ctx, db, ConsolidationQuery{Kind: ConsolidationDistill, Limit: 10})
	if err != nil || len(entries) != 1 || !strings.Contains(entries[0].Summary, "s-b") {
		t.Fatalf("wrong session queued: %+v %v", entries, err)
	}
	again, err := ScanSessionDistillation(ctx, db, "s-b", 100, 400)
	if err != nil || again.Queued != 0 || again.AlreadyQueued != 1 {
		t.Fatalf("second distill was not idempotent: %+v %v", again, err)
	}
}

func TestRegressionSessionDistillationBoundsUnevenMemoryAndTurnIDs(t *testing.T) {
	ctx := context.Background()
	db := consolidationDB(t)
	// 20 distinct memory IDs sharing only 2 distinct turn IDs used to panic
	// when truncating turnIDs using memoryIDs's length check.
	for i := 0; i < maxDistillEvidence+4; i++ {
		turnID := "t1"
		if i%2 == 1 {
			turnID = "t2"
		}
		seedTurn(t, db, fmt.Sprintf("m-%02d", i), "s-uneven", turnID,
			fmt.Sprintf("Turn %s (session s-uneven, seq %d): We use Vitest for tests.", turnID, i+1), int64(100+i))
	}
	report, err := ScanSessionDistillation(ctx, db, "s-uneven", 100, 500)
	if err != nil {
		t.Fatalf("ScanSessionDistillation failed: %v", err)
	}
	if report.Sessions != 1 || report.Queued != 1 {
		t.Fatalf("unexpected distill report: %+v", report)
	}
	entries, _, err := ListConsolidation(ctx, db, ConsolidationQuery{Kind: ConsolidationDistill, Limit: 10})
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 distilled proposal: %+v %v", entries, err)
	}
	detail, err := GetConsolidation(ctx, db, entries[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Payload.MemoryIDs) != maxDistillEvidence {
		t.Fatalf("expected %d memory IDs, got %d", maxDistillEvidence, len(detail.Payload.MemoryIDs))
	}
	if len(detail.Payload.TurnIDs) != 2 {
		t.Fatalf("expected 2 unique turn IDs, got %d (%v)", len(detail.Payload.TurnIDs), detail.Payload.TurnIDs)
	}
}
