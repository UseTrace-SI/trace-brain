package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-brain/internal/store"
	"github.com/UseTrace-SI/trace-brain/internal/workspace"
)

func TestWorkspaceRetrievalIsExplicitScopedBoundedAndReadOnly(t *testing.T) {
	paths := []string{}
	for _, name := range []string{"a", "b"} {
		path := filepath.Join(t.TempDir(), "memory.db")
		paths = append(paths, path)
		db, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Remember(context.Background(), db, "same-id", "project", "authentication retry "+name, "manual", 1); err != nil {
			t.Fatal(err)
		}
		if err := store.Remember(context.Background(), db, "private", "other", "authentication private scope", "manual", 2); err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
	missing := filepath.Join(t.TempDir(), "missing.db")
	cmd := newRoot()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"workspace", "query", "authentication()", "--databases", paths[0], "--databases", paths[1], "--databases", paths[0], "--databases", missing, "--scope", "project", "--limit", "2"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Memories []workspaceMemory `json:"memories"`
		Sources  []workspaceSource `json:"sources"`
		Partial  bool              `json:"partial"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if !report.Partial || len(report.Sources) != 3 || len(report.Memories) != 2 || report.Memories[0].Database == report.Memories[1].Database {
		t.Fatalf("wrong federation: %+v", report)
	}
	for _, m := range report.Memories {
		if m.Scope != "project" {
			t.Fatal("scope filter ignored")
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("retrieval created a missing database")
	}
}

func TestWorkspaceRanksCompleteMatchesAcrossDatabases(t *testing.T) {
	older := filepath.Join(t.TempDir(), "client.db")
	newer := filepath.Join(t.TempDir(), "api.db")
	write := func(path string, notes map[string]string, at int64) {
		t.Helper()
		db, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for id, note := range notes {
			if err := store.Remember(context.Background(), db, id, "project", note, "manual", at); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(older, map[string]string{
		"retry-deadline": "backoff obeys the retry deadline",
		// The matched term can fall outside the returned snippet.
		"retry-once": "backoff timer " + strings.Repeat("n ", 1200) + " retry happens once",
	}, 1)
	write(newer, map[string]string{"unrelated-backoff": "backoff metrics dashboard"}, 1000)
	for _, databases := range [][]string{{older, newer}, {newer, older}} {
		cmd := newRoot()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"workspace", "query", "backoff retry", "--scope", "project", "--limit", "2",
			"--databases", databases[0], "--databases", databases[1]})
		var report workspace.Response
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.Partial || len(report.Memories) != 2 ||
			report.Memories[0].ID != "retry-deadline" || !report.Memories[0].MatchedAllTerms ||
			report.Memories[1].ID != "retry-once" || !report.Memories[1].MatchedAllTerms ||
			!report.Memories[1].ContentTruncated || strings.Contains(report.Memories[1].Content, "retry") {
			t.Fatalf("a newer partial hit displaced a complete match: %v %+v", err, report)
		}
	}
}
