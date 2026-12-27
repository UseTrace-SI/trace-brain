package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/store"
)

func TestImportedRecencyFollowsSourceEvenAfterBackfill(t *testing.T) {
	src, source, db := batchSource(t, 1)
	ctx := context.Background()
	// Import a recent turn, then fill more than a keyword candidate window
	// with equally relevant historical turns and a newly imported old session.
	now := time.Now()
	start := now.Add(-time.Hour).UnixMilli()
	if _, err := src.Exec("UPDATE turns SET started_at=?", start); err != nil {
		t.Fatal(err)
	}
	importReport(t, source)
	if _, err := src.Exec(`INSERT INTO sessions VALUES('b','codex','repo',2);
		WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<10)
		INSERT INTO turns SELECT printf('b%03d',x),'b',x,'prompt '||x,'ok',x FROM n`); err != nil {
		t.Fatal(err)
	}
	importReport(t, source)
	for _, opts := range []store.SearchOpts{
		{RecentWhenEmpty: true, Limit: 1},
		{Query: "prompt", Limit: 1},
		{Query: "prompt", Since: now.Add(-24 * time.Hour).UnixMilli()},
	} {
		results, err := store.Search(ctx, db, opts)
		if err != nil || len(results) != 1 || results[0].TurnID != "t000" {
			t.Errorf("opts=%+v got %+v, %v", opts, results, err)
		}
	}
	var result memoryContext
	if err := json.Unmarshal(runBrain(t, dbPath, "context", "--trace-db", source, "--limit", "1"), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Memories) != 1 || result.Memories[0].SourceAt == nil || *result.Memories[0].SourceAt != start || result.Memories[0].CreatedAt <= start {
		t.Fatalf("missing source/import times: %+v", result)
	}
}

func TestDeletedSessionPrunesOnlyItsExtractedSummary(t *testing.T) {
	for _, extract := range []bool{false, true} {
		t.Run(map[bool]string{true: "extract", false: "refresh"}[extract], func(t *testing.T) {
			src, source, db := batchSource(t, 1)
			ctx := context.Background()
			if _, err := src.Exec("UPDATE turns SET prompt='deletedphrase'; INSERT INTO sessions VALUES('kept','codex','repo',2)"); err != nil {
				t.Fatal(err)
			}
			if err := importTrace(ctx, io.Discard, source, "", true); err != nil {
				t.Fatal(err)
			}
			if err := store.Remember(ctx, db, "note", "project", "Keep this note", "manual", 10); err != nil {
				t.Fatal(err)
			}
			if _, err := src.Exec("DELETE FROM turns; DELETE FROM sessions WHERE id='s'"); err != nil {
				t.Fatal(err)
			}
			if err := importTrace(ctx, io.Discard, source, "", extract); err != nil {
				t.Fatal(err)
			}
			for query, want := range map[string]int{
				"SELECT count(*) FROM memories WHERE source='agent-extract' AND session_id='s'":      0,
				"SELECT count(*) FROM memory_imports WHERE source='agent-extract' AND entity_id='s'": 0,
				"SELECT count(*) FROM memories WHERE source='agent-extract' AND session_id='kept'":   1,
				"SELECT count(*) FROM memories WHERE id='note'":                                      1,
				"SELECT count(*) FROM memory_fts WHERE memory_fts MATCH 'deletedphrase'":             0,
			} {
				var got int
				if err := db.QueryRow(query).Scan(&got); err != nil || got != want {
					t.Errorf("%s got %d, %v, want %d", query, got, err, want)
				}
			}
		})
	}
}

func TestExtractDropsAnswerWhenSourceChangesDuringAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell command")
	}
	src, source, db := batchSource(t, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second*raceSlowdown)
	defer cancel()
	dir := t.TempDir()
	started, release := filepath.Join(dir, "started"), filepath.Join(dir, "release")
	agent := "cat >/dev/null; touch '" + started + "'; while [ ! -f '" + release + "' ]; do sleep 0.01; done; printf 'obsolete output'"
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- importTrace(ctx, &out, source, agent, true) }()
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("extract stopped before agent started: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	// This write must be able to commit even in SQLite's rollback journal mode.
	if _, err := src.ExecContext(ctx, "UPDATE turns SET prompt='new evidence'"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "deferred 1") {
		t.Errorf("expected a deferred session, got %q", out.String())
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM memories").Scan(&n); err != nil || n != 0 {
		t.Fatalf("stale answer stored (%d, %v)", n, err)
	}
}

func TestCorrectedTurnTimeReconcilesActiveFactsAndKeepsHistory(t *testing.T) {
	src, source, db := batchSource(t, 2)
	ctx := context.Background()
	run := func(at int64) {
		t.Helper()
		importReport(t, source)
		report, err := store.ExtractRules(ctx, db, store.RulesOptions{Limit: 20, At: at})
		if err != nil || report.Pending != 0 {
			t.Fatalf("extract: %+v %v", report, err)
		}
	}
	check := func(known int64, want string, from int64) string {
		t.Helper()
		got, err := store.QueryFacts(ctx, db, store.FactQuery{Scope: "project", Subject: "storage", At: 10000, KnownAt: known, Limit: 10})
		if err != nil || len(got.Facts) != 1 || got.Facts[0].Object != want || got.Facts[0].ValidFrom != from {
			t.Fatalf("known at %d: %+v, %v", known, got, err)
		}
		return got.Facts[0].ID
	}
	if _, err := src.Exec(`UPDATE turns SET prompt=CASE id WHEN 't000' THEN 'Use Redis for storage.' ELSE 'Use SQLite for storage.' END`); err != nil {
		t.Fatal(err)
	}
	run(20000)
	check(20000, "sqlite", 1001)
	if _, err := src.Exec("UPDATE turns SET started_at=3000 WHERE id='t000'"); err != nil {
		t.Fatal(err)
	}
	run(21000)
	updated := check(21000, "redis", 3000)
	check(20000, "sqlite", 1001)
	if err := store.RetractFact(ctx, db, updated, 22000); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec("UPDATE turns SET started_at=4000 WHERE id='t000'"); err != nil {
		t.Fatal(err)
	}
	run(23000)
	check(23000, "sqlite", 1001)
}
