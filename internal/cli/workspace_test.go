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

func TestWorkspaceMemberPrecedenceCapRefreshAndDelegatedSearch(t *testing.T) {
	// 1. memberBrainDB must prefer .trace-brain/memory.db over .trace/brain/memory.db.
	member := t.TempDir()
	standalone := filepath.Join(member, ".trace-brain", "memory.db")
	integrated := filepath.Join(member, ".trace", "brain", "memory.db")
	for _, p := range []string{standalone, integrated} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := memberBrainDB(member); got != standalone {
		t.Fatalf("memberBrainDB precedence wrong: got %s, want %s", got, standalone)
	}

	// 2. Manifest cap (16), atomic write, refresh without global dbPath mutation,
	// and delegated ranking via workspace.Search.
	wsRoot := t.TempDir()
	t.Chdir(wsRoot)
	savedDB, savedRoot, savedRes := dbPath, projectRoot, databaseResolved
	t.Cleanup(func() { dbPath, projectRoot, databaseResolved = savedDB, savedRoot, savedRes })

	sentinelDB := filepath.Join(wsRoot, "sentinel.db")
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		cmd := newRoot()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"--db", sentinelDB}, args...))
		err := cmd.Execute()
		return out.String(), err
	}

	// Create two repos: repoA has a complete match (older), repoB has a partial match (newer).
	repoA := filepath.Join(wsRoot, "repoA")
	repoB := filepath.Join(wsRoot, "repoB")
	for _, tc := range []struct {
		dir, id, note string
		at            int64
	}{
		{repoA, "full-match", "backoff obeys retry deadline", 10},
		{repoB, "partial-match", "backoff metrics dashboard", 1000},
	} {
		p := filepath.Join(tc.dir, ".trace-brain", "memory.db")
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		db, err := store.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Remember(context.Background(), db, tc.id, "project", tc.note, "manual", tc.at); err != nil {
			t.Fatal(err)
		}
		db.Close()
	}

	if _, err := run("workspace", "add", "team", repoB); err != nil {
		t.Fatal(err)
	}
	if _, err := run("workspace", "add", "team", repoA); err != nil {
		t.Fatal(err)
	}
	// Refresh must not mutate dbPath away from sentinelDB.
	if _, err := run("workspace", "refresh", "team"); err != nil {
		t.Fatal(err)
	}
	if dbPath != sentinelDB {
		t.Fatalf("workspace refresh mutated global dbPath: got %q, want %q", dbPath, sentinelDB)
	}
	// Inspect query must delegate to workspace.Search so complete match ranks first.
	raw, err := run("workspace", "inspect", "query", "team", "backoff retry")
	if err != nil {
		t.Fatal(err)
	}
	var inspected struct {
		Ranking  string             `json:"ranking"`
		Memories []workspace.Memory `json:"memories"`
	}
	if err := json.Unmarshal([]byte(raw), &inspected); err != nil {
		t.Fatal(err)
	}
	if inspected.Ranking != "all_terms_then_source_rank_then_recency" || len(inspected.Memories) != 2 || inspected.Memories[0].ID != "full-match" {
		t.Fatalf("workspace inspect query did not delegate ranking to workspace.Search: %+v", inspected)
	}

	// Adding beyond 16 members must fail cleanly.
	for i := 0; i < 14; i++ {
		if _, err := run("workspace", "add", "team", filepath.Join(wsRoot, fmt.Sprintf("extra-%02d", i))); err != nil {
			t.Fatalf("adding member %d failed unexpectedly: %v", i+3, err)
		}
	}
	if _, err := run("workspace", "add", "team", filepath.Join(wsRoot, "member-17")); err == nil {
		t.Fatal("workspace add accepted a 17th member past the 16-member cap")
	}
}
