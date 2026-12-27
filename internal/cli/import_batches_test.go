package cli

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/store"
)

// batchSource is a Trace history of one session with n turns, and an empty
// memory database.
func batchSource(t *testing.T, n int) (src *sql.DB, source string, db *sql.DB) {
	t.Helper()
	dir := t.TempDir()
	source = filepath.Join(dir, "trace.db")
	dbPath = filepath.Join(dir, "memory.db")
	src, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { src.Close() })
	if _, err := src.Exec(`CREATE TABLE sessions(id TEXT PRIMARY KEY,agent TEXT,worktree TEXT,started_at INTEGER); INSERT INTO sessions VALUES('s','codex','repo',1);
CREATE TABLE turns(id TEXT PRIMARY KEY,session_id TEXT,seq INTEGER,prompt TEXT,reasoning TEXT,started_at INTEGER)`); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		if _, err := src.Exec("INSERT INTO turns VALUES(?,'s',?,?,'ok',?)", fmt.Sprintf("t%03d", i), i, fmt.Sprintf("prompt %d", i), 1000+i); err != nil {
			t.Fatal(err)
		}
	}
	db, err = store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return src, source, db
}

func countImported(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM memories m JOIN memory_imports i ON i.memory_id=m.id JOIN embeddings e ON e.memory_id=m.id").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func importReport(t *testing.T, source string) string {
	t.Helper()
	var out bytes.Buffer
	if err := importTrace(context.Background(), &out, source, "", false); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// With nothing to store, an import reads and compares the whole history. It
// must not wait for a writer, nor make one wait.
func TestUnchangedImportTakesNoWriteLock(t *testing.T) {
	_, source, db := batchSource(t, 40)
	if got := importReport(t, source); got != "imported 1 sessions\nimported 40 turns\n" {
		t.Fatalf("first import: %q", got)
	}
	writer, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second*raceSlowdown)
	defer cancel()
	var out bytes.Buffer
	if err := importTrace(ctx, &out, source, "", false); err != nil || out.String() != "imported 0 sessions\nimported 0 turns\n" {
		t.Fatalf("while another process writes: %q %v", out.String(), err)
	}
}

// A note saved during an import waits for one batch at most.
func TestImportLeavesRoomForNotes(t *testing.T) {
	_, source, db := batchSource(t, 3*importBatchRows)
	batches := 0
	importBatchHook = func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second*raceSlowdown)
		defer cancel()
		batches++
		if err := store.Remember(ctx, db, fmt.Sprintf("note-%d", batches), "project", fmt.Sprintf("note %d", batches), "mcp", 1); err != nil {
			t.Errorf("after batch %d: %v", batches, err)
		}
	}
	defer func() { importBatchHook = nil }()
	if got, want := importReport(t, source), fmt.Sprintf("imported 1 sessions\nimported %d turns\n", 3*importBatchRows); got != want {
		t.Fatalf("report: %q", got)
	}
	if batches != 4 || countImported(t, db) != 3*importBatchRows+1 {
		t.Errorf("%d batches, %d memories", batches, countImported(t, db))
	}
}

// An import that stops midway keeps what it stored and removes nothing. The
// next one stores the rest and removes what the source no longer has.
func TestInterruptedImportIsFinishedByTheNext(t *testing.T) {
	src, source, db := batchSource(t, 3*importBatchRows)
	importReport(t, source)
	if _, err := src.Exec("DELETE FROM turns WHERE id='t000'; UPDATE turns SET prompt='new '||prompt"); err != nil {
		t.Fatal(err)
	}
	changed := func() (n int) {
		t.Helper()
		if err := db.QueryRow("SELECT count(*) FROM memories WHERE content LIKE '%: new prompt%'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	importBatchHook = cancel
	defer func() { importBatchHook = nil }()
	if err := importTrace(ctx, io.Discard, source, "", false); err == nil {
		t.Fatal("a cancelled import reported success")
	}
	importBatchHook = nil
	if changed() != importBatchRows || countImported(t, db) != 3*importBatchRows+1 {
		t.Fatalf("after the interruption: %d changed of %d memories", changed(), countImported(t, db))
	}
	if got, want := importReport(t, source), fmt.Sprintf("imported 0 sessions\nimported %d turns\n", 2*importBatchRows-1); got != want {
		t.Errorf("the next import: %q, want %q", got, want)
	}
	if changed() != 3*importBatchRows-1 || countImported(t, db) != 3*importBatchRows {
		t.Errorf("in the end: %d changed of %d memories", changed(), countImported(t, db))
	}
	if got := importReport(t, source); got != "imported 0 sessions\nimported 0 turns\n" {
		t.Errorf("the import is not idempotent: %q", got)
	}
}

// A source that cannot be read to its end does not show what is missing.
func TestImportRemovesNothingAfterAFailedRead(t *testing.T) {
	src, source, db := batchSource(t, 3)
	importReport(t, source)
	if _, err := src.Exec("DELETE FROM turns WHERE id='t000'; INSERT INTO turns VALUES('t999','s','not a number','p','',1)"); err != nil {
		t.Fatal(err)
	}
	if err := importTrace(context.Background(), io.Discard, source, "", false); err == nil {
		t.Fatal("an unreadable turn was accepted")
	}
	if n := countImported(t, db); n != 4 {
		t.Fatalf("%d memories after a failed import, want 4", n)
	}
	if _, err := src.Exec("DELETE FROM turns WHERE id='t999'"); err != nil {
		t.Fatal(err)
	}
	importReport(t, source)
	if n := countImported(t, db); n != 3 {
		t.Fatalf("%d memories after the turn was removed, want 3", n)
	}
}

// A run that is cut short has stored new turns before it compares old ones.
func TestImportStoresNewTurnsFirst(t *testing.T) {
	src, source, db := batchSource(t, 2*importBatchRows)
	importReport(t, source)
	if _, err := src.Exec("UPDATE turns SET prompt='new '||prompt; INSERT INTO turns SELECT 'u'||id,'s',seq,'later','',1 FROM turns LIMIT ?", importBatchRows); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	importBatchHook = cancel
	defer func() { importBatchHook = nil }()
	if err := importTrace(ctx, io.Discard, source, "", false); err == nil {
		t.Fatal("a cancelled import reported success")
	}
	var later, changed int
	if err := db.QueryRow("SELECT count(*) FILTER(WHERE content LIKE '%: later%'),count(*) FILTER(WHERE content LIKE '%: new prompt%') FROM memories").Scan(&later, &changed); err != nil || later != importBatchRows || changed != 0 {
		t.Errorf("%d new and %d changed turns stored, %v", later, changed, err)
	}
}

func TestImportStoresAChangedTurnTime(t *testing.T) {
	src, source, db := batchSource(t, 2)
	importReport(t, source)
	if _, err := src.Exec("UPDATE turns SET started_at=5000 WHERE id='t001'"); err != nil {
		t.Fatal(err)
	}
	if got := importReport(t, source); got != "imported 0 sessions\nimported 0 turns\n" {
		t.Errorf("report: %q", got)
	}
	var times string
	if err := db.QueryRow("SELECT group_concat(source_at) FROM (SELECT source_at FROM memory_source_times ORDER BY source_at)").Scan(&times); err != nil || times != "1,1000,5000" {
		t.Errorf("times: %q %v", times, err)
	}
}

// Two imports take turns: the later one reads the source after the first has
// stored what it read.
func TestConcurrentImportsTakeTurns(t *testing.T) {
	_, source, db := batchSource(t, 2*importBatchRows)
	unlock, err := lockImport(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := importTrace(ctx, io.Discard, source, "", false); err == nil {
		t.Error("an import ran beside another one")
	}
	unlock()
	results := make(chan error, 3)
	for range cap(results) {
		go func() { results <- importTrace(context.Background(), io.Discard, source, "", false) }()
	}
	for range cap(results) {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if n := countImported(t, db); n != 2*importBatchRows+1 {
		t.Errorf("%d memories", n)
	}
}
