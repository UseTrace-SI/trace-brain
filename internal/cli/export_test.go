package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	if info.Mode().Perm() != 0600 {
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
