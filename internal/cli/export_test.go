package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/store"
)

func TestExportCommandMarkdownAndRedaction(t *testing.T) {
	t.Setenv("TRACE_HOME", t.TempDir())
	dir := t.TempDir()
	dbFile := filepath.Join(dir, "memory.db")

	db, err := store.Open(dbFile)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if err := store.Remember(context.Background(), db, "mem-1", "project", "We use SQLite WAL for local storage.", "manual", now-1000); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AssertFact(context.Background(), db, store.Fact{
		Scope:      "project",
		Subject:    "trace-brain",
		Predicate:  "uses_storage",
		Object:     "SQLite WAL",
		ValidFrom:  now - 1000,
		EvidenceID: "mem-1",
	}, now); err != nil {
		t.Fatal(err)
	}
	for i := range 100 {
		if _, err := store.AssertFact(context.Background(), db, store.Fact{
			Scope: "project", Subject: "fixture", Predicate: "contains",
			Object: fmt.Sprint(i), ValidFrom: now - 1000, EvidenceID: "mem-1",
		}, now); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate a legacy/externally written row containing a raw secret to verify
	// read-time redaction is always enforced during export.
	if _, err := db.Exec("INSERT INTO memories(id,scope,content,source,created_at) VALUES(?,?,?,?,?)",
		"mem-secret", "project", "Legacy key AKIAIOSFODNN7EXAMPLE must never leak", "legacy", now-500); err != nil {
		t.Fatal(err)
	}
	if err := store.Remember(context.Background(), db, "mem-global", "global", "Shared convention across repos.", "manual", now-200); err != nil {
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
		cmd.SetArgs(append([]string{"--db", dbFile}, args...))
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%v: %v (%s)", args, err, &out)
		}
		return out.String()
	}

	// 1. Markdown to stdout (all scopes)
	md := run("export", "--format", "md")
	for _, want := range []string{
		"title: Trace Brain Knowledge Export",
		"redacted: true",
		"# Trace Brain Export",
		"## Active Facts",
		"| `project` | trace-brain | `uses_storage` | SQLite WAL |",
		"### Scope: `project`",
		"### Scope: `global`",
		"We use SQLite WAL for local storage.",
		"Shared convention across repos.",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown export missing %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "AKIAIOSFODNN7EXAMPLE") {
		t.Fatalf("unredacted secret leaked into markdown export:\n%s", md)
	}

	// 2. Scope filter + file output (0600 permissions)
	outFile := filepath.Join(t.TempDir(), "brain.md")
	if err := os.WriteFile(outFile, []byte("old content"), 0644); err != nil {
		t.Fatal(err)
	}
	msg := run("export", "--format", "md", "--scope", "global", "--out", outFile)
	if !strings.Contains(msg, outFile) {
		t.Fatalf("unexpected message: %q", msg)
	}
	info, err := os.Stat(outFile)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("expected 0600 permissions, got %o", info.Mode().Perm())
	}
	scopedBytes, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	scoped := string(scopedBytes)
	if !strings.Contains(scoped, "Shared convention across repos.") || strings.Contains(scoped, "We use SQLite WAL") {
		t.Fatalf("scope filter did not isolate global memories:\n%s", scoped)
	}

	// 3. JSON output
	jsonOut := run("export", "--format", "json")
	if strings.Contains(jsonOut, "AKIAIOSFODNN7EXAMPLE") {
		t.Fatalf("unredacted secret leaked into json export")
	}
	var payload brainExportPayload
	if err := json.Unmarshal([]byte(jsonOut), &payload); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, jsonOut)
	}
	if !payload.LocalOnly || payload.FactsTruncated || len(payload.Memories) != 3 || len(payload.Facts) != 101 {
		t.Fatalf("unexpected json payload counts: local=%v memories=%d facts=%d", payload.LocalOnly, len(payload.Memories), len(payload.Facts))
	}

	// 4. Obsidian wikilinks flag
	wiki := run("export", "--format", "md", "--wikilinks")
	if !strings.Contains(wiki, "[[trace-brain]]") || !strings.Contains(wiki, "[[SQLite WAL]]") {
		t.Fatalf("wikilinks export missing obsidian links:\n%s", wiki)
	}
}

// A URL with an empty user name must not carry its password into an export,
// whether the row was written through Remember or by an older release.
func TestExportRedactsURLPasswordsWithEmptyUserName(t *testing.T) {
	t.Setenv("TRACE_HOME", t.TempDir())
	dbFile := filepath.Join(t.TempDir(), "memory.db")
	db, err := store.Open(dbFile)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if err := store.Remember(context.Background(), db, "mem-new", "project", "cache is redis://:pw4redis9@cache.example.invalid:6379", "manual", now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO memories(id,scope,content,source,created_at) VALUES(?,?,?,?,?)",
		"mem-legacy", "project", "db is postgres://:pgpass77@db.example.invalid/app", "legacy", now); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for _, format := range []string{"md", "json"} {
		var out bytes.Buffer
		cmd := newRoot()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"--db", dbFile, "export", "--format", format})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%s: %v (%s)", format, err, &out)
		}
		if strings.Contains(out.String(), "pw4redis9") || strings.Contains(out.String(), "pgpass77") || !strings.Contains(out.String(), "redacted:url-password") {
			t.Fatalf("%s export leaks a URL password:\n%s", format, &out)
		}
	}
}

func TestExportRedactsScopeErrorHandlesLegacyScopeAndNoJSONHTMLEscape(t *testing.T) {
	t.Setenv("TRACE_HOME", t.TempDir())
	dbFile := filepath.Join(t.TempDir(), "memory.db")
	db, err := store.Open(dbFile)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if err := store.Remember(context.Background(), db, "mem-angle", "project", "Keep a < b && c > d unescaped in JSON.", "manual", now); err != nil {
		t.Fatal(err)
	}
	// Insert a legacy fact whose scope contains a control character (invalid under factText).
	if _, err := db.Exec(`INSERT INTO facts VALUES('fact-00000000000000000000000000000099',?,'svc','uses','redis',1,NULL,1,NULL,'mem-angle','hash',0)`, "bad\x01scope"); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// 1. Full export skips invalid legacy scope cleanly (marking facts_truncated=true) and keeps < > & unescaped in JSON.
	var out bytes.Buffer
	cmd := newRoot()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--db", dbFile, "export", "--format", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("full export failed on legacy invalid scope: %v (%s)", err, &out)
	}
	if strings.Contains(out.String(), `\u003c`) || strings.Contains(out.String(), `\u003e`) || strings.Contains(out.String(), `\u0026`) {
		t.Fatalf("JSON export HTML-escaped angle brackets or ampersand:\n%s", &out)
	}
	var payload brainExportPayload
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.FactsTruncated {
		t.Fatal("expected FactsTruncated=true when invalid legacy scope was skipped")
	}

	// 2. Explicit invalid --scope containing a secret must redact the secret in the error message.
	secret := "ghp_" + strings.Repeat("Qw12", 9)
	badScope := "bad\x01scope-" + secret
	out.Reset()
	errCmd := newRoot()
	errCmd.SetOut(&out)
	errCmd.SetErr(&out)
	errCmd.SetArgs([]string{"--db", dbFile, "export", "--format", "json", "--scope", badScope})
	err = errCmd.Execute()
	if err == nil {
		t.Fatal("expected error for invalid --scope with control char")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("export error leaked raw secret in scope: %v", err)
	}
}
