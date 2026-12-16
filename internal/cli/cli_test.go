package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/store"
)

// runtimeCredential builds a credential-shaped value at runtime so the source
// tree contains no literal that push protection would flag.
func runtimeCredential() string {
	const alphabet = "Ab3Cd5Ef7Gh9Jk1Lm2Np4Qr6"
	value := make([]byte, 40)
	for i := range value {
		value[i] = alphabet[i%len(alphabet)]
	}
	return string(value)
}

func TestRegressionCLIReadPathsReapplyRedaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	secret := runtimeCredential()
	// Direct insert emulates a legacy/corrupted row that escaped write-time
	// redaction. Read commands must re-apply the policy like get/viz do.
	if _, err := db.Exec("INSERT INTO memories(id,scope,content,source,created_at) VALUES('m',?,?,'manual',1)", "scope "+secret, "lexicalterm "+secret); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		cmd := newRoot()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"--db", path}, args...))
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String()
	}
	for _, args := range [][]string{{"recall", "lexicalterm"}, {"query", "lexicalterm"}, {"brief", "lexicalterm"}, {"dash"}} {
		got := run(args...)
		if strings.Contains(got, secret) || !strings.Contains(got, "redacted:") {
			t.Fatalf("%v leaked unredacted stored text: %s", args, got)
		}
	}
}

func TestStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "m.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("INSERT INTO memories(id,scope,content,source,created_at) VALUES('m1','s','hello world','manual',1)"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM memories").Scan(&n); err != nil || n != 1 {
		t.Fatalf("count=%d err=%v", n, err)
	}
	_ = os.Remove
}

func TestReadOnlyAndMutatingByIDCommandsDoNotCreateMissingDB(t *testing.T) {
	base := t.TempDir()
	missing := filepath.Join(base, "absent", "memory.db")
	commands := [][]string{
		{"status"},
		{"recall", "hello"},
		{"query", "hello"},
		{"overview"},
		{"brief", "hello"},
		{"dash"},
		{"viz"},
		{"update", "mem-missing", "new text"},
		{"forget", "mem-missing"},
		{"facts", "forget", "fact-0123456789abcdef0123456789abcdef"},
		{"facts", "assert", "sub", "uses", "obj", "--evidence", "mem-missing"},
		{"consolidate", "apply", "con-0123456789abcdef0123456789abcdef"},
		{"consolidate", "reject", "con-0123456789abcdef0123456789abcdef"},
		{"consolidate", "undo", "con-0123456789abcdef0123456789abcdef"},
	}
	for _, args := range commands {
		var out bytes.Buffer
		cmd := newRoot()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"--db", missing}, args...))
		if err := cmd.Execute(); err == nil {
			t.Fatalf("%v succeeded on missing DB", args)
		}
		if _, err := os.Stat(missing); !os.IsNotExist(err) {
			t.Fatalf("%v created missing DB file", args)
		}
		if _, err := os.Stat(filepath.Dir(missing)); !os.IsNotExist(err) {
			t.Fatalf("%v created missing DB parent directory", args)
		}
	}
}

func TestWatchZombieStartupDetectionAndTransientPollRetry(t *testing.T) {
	// 1. Early child exit must fail promptly (reaping zombie) rather than timing out.
	if runtime.GOOS != "windows" {
		pidPath := filepath.Join(t.TempDir(), "test.watch.pid")
		child := exec.Command("sh", "-c", "exit 1")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		err := waitForWatcherReady(pidPath, child, 5*time.Second)
		elapsed := time.Since(start)
		if err == nil || !strings.Contains(err.Error(), "exited early") {
			t.Fatalf("expected early exit error, got %v", err)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("waitForWatcherReady hung for %s on zombie child", elapsed)
		}
	}

	// 2. Transient poll errors must retry instead of terminating the watcher.
	path := filepath.Join(t.TempDir(), "memory.db")
	var attempts atomic.Int32
	succeeded := make(chan struct{})
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		done <- runWatcher(ctx, path, 20*time.Millisecond, func(context.Context) error {
			n := attempts.Add(1)
			if n <= 2 {
				return os.ErrNotExist
			}
			if n == 3 {
				close(succeeded)
			}
			return nil
		})
	}()
	select {
	case <-succeeded:
	case err := <-done:
		t.Fatalf("watcher exited on transient poll error after %d attempts: %v", attempts.Load(), err)
	case <-time.After(3 * time.Second):
		t.Fatalf("watcher did not retry transient poll errors (attempts=%d)", attempts.Load())
	}
	if err := stopWatcher(path); err != nil {
		t.Fatalf("stopWatcher: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("watcher exited with error after stop: %v", err)
	}

	// 3. runWatcher must refuse a symlinked .watch.lock without following it.
	linkDir := t.TempDir()
	target := filepath.Join(linkDir, "outside.txt")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	lockLink := filepath.Join(linkDir, "memory.db.watch.lock")
	if err := os.Symlink(target, lockLink); err == nil {
		if err := runWatcher(context.Background(), filepath.Join(linkDir, "memory.db"), time.Second, func(context.Context) error { return nil }); err == nil {
			t.Fatal("runWatcher followed a symlinked .watch.lock")
		}
	}
}

func TestPatternsHandlesMissingToolCallsColumnAndCapsLongSequences(t *testing.T) {
	t.Setenv("TRACE_HOME", t.TempDir())
	dir := t.TempDir()
	dbFile := filepath.Join(dir, "memory.db")

	// 1. Trace DB without turns.tool_calls column must succeed cleanly.
	oldTrace := filepath.Join(dir, "old_trace.db")
	src, err := sql.Open("sqlite", oldTrace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec(`CREATE TABLE turns(id TEXT, prompt TEXT);
		INSERT INTO turns VALUES('t1','run unit tests'),('t2','run unit tests');`); err != nil {
		t.Fatal(err)
	}
	src.Close()

	var out bytes.Buffer
	cmd := newRoot()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--db", dbFile, "patterns", "--trace-db", oldTrace, "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("patterns on DB without tool_calls: %v (%s)", err, &out)
	}
	if !strings.Contains(out.String(), "run unit tests") {
		t.Fatalf("expected prompt pattern from legacy trace DB: %s", &out)
	}

	// 2. Huge tool_calls sequence is capped cleanly.
	bigTrace := filepath.Join(dir, "big_trace.db")
	src2, err := sql.Open("sqlite", bigTrace)
	if err != nil {
		t.Fatal(err)
	}
	calls := make([]map[string]string, 120)
	for i := range calls {
		calls[i] = map[string]string{"name": fmt.Sprintf("tool_with_very_long_name_%03d", i)}
	}
	callsJSON, _ := json.Marshal(calls)
	if _, err := src2.Exec(`CREATE TABLE turns(id TEXT, prompt TEXT, tool_calls TEXT);
		INSERT INTO turns VALUES('t1','p1',?),('t2','p2',?);`, string(callsJSON), string(callsJSON)); err != nil {
		t.Fatal(err)
	}
	src2.Close()

	out.Reset()
	cmd2 := newRoot()
	cmd2.SetOut(&out)
	cmd2.SetErr(&out)
	cmd2.SetArgs([]string{"--db", dbFile, "patterns", "--trace-db", bigTrace, "--json"})
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("patterns on huge tool_calls: %v (%s)", err, &out)
	}
	var pats []store.Pattern
	if err := json.Unmarshal(out.Bytes(), &pats); err != nil {
		t.Fatal(err)
	}
	foundSeq := false
	for _, p := range pats {
		if p.Kind == "tool_sequence" {
			foundSeq = true
			if len(p.Pattern) > 1024 {
				t.Fatalf("tool_sequence pattern was not capped: len=%d", len(p.Pattern))
			}
		}
	}
	if !foundSeq {
		t.Fatalf("expected tool_sequence pattern, got %+v", pats)
	}
}
