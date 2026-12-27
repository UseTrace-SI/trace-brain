package workspace

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/store"
)

func seedWorkspaceDB(t *testing.T, notes map[string]struct {
	scope, content string
	at             int64
}) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "memory.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(db)
	for id, n := range notes {
		if err := store.Remember(context.Background(), db, id, n.scope, n.content, "manual", n.at); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestWorkspaceSearchMultiMemberPrecedenceAndCap(t *testing.T) {
	dbA := seedWorkspaceDB(t, map[string]struct {
		scope, content string
		at             int64
	}{
		"complete-older": {"project", "backoff obeys retry deadline", 10},
		"other-scope":    {"other", "backoff retry secret scope", 500},
	})
	dbB := seedWorkspaceDB(t, map[string]struct {
		scope, content string
		at             int64
	}{
		"partial-newer": {"project", "backoff metrics dashboard", 1000},
	})
	dbC := seedWorkspaceDB(t, map[string]struct {
		scope, content string
		at             int64
	}{
		"complete-newer": {"project", "retry deadline with exponential backoff", 200},
	})

	sources, err := NamedSources([]string{"a=" + dbA, "b=" + dbB, "c=" + dbC})
	if err != nil {
		t.Fatal(err)
	}
	res, err := Search(context.Background(), sources, "backoff retry", "project", 2)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if res.Partial || len(res.Sources) != 3 {
		t.Fatalf("unexpected source statuses: %+v", res)
	}
	if res.Sources[0].Database != "a" || res.Sources[1].Database != "b" || res.Sources[2].Database != "c" {
		t.Fatalf("sources order not preserved: %+v", res.Sources)
	}
	if len(res.Memories) != 2 {
		t.Fatalf("limit not applied: got %d memories", len(res.Memories))
	}
	// Complete matches (rank 1 in a and c) beat partial match (rank 1 in b);
	// among equal rank complete matches, newer CreatedAt (complete-newer) wins.
	if res.Memories[0].ID != "complete-newer" || res.Memories[1].ID != "complete-older" {
		t.Fatalf("unexpected ranking precedence: %+v", res.Memories)
	}

	// Verify 16-database cap on both LocalSources and NamedSources.
	tooManyPaths := make([]string, maxDatabases+1)
	tooManySpecs := make([]string, maxDatabases+1)
	base := t.TempDir()
	for i := range tooManyPaths {
		p := filepath.Join(base, fmt.Sprintf("db-%02d.db", i))
		tooManyPaths[i] = p
		tooManySpecs[i] = fmt.Sprintf("s%02d=%s", i, p)
	}
	if _, err := LocalSources(tooManyPaths); err == nil {
		t.Fatal("LocalSources accepted > 16 databases")
	}
	if _, err := NamedSources(tooManySpecs); err == nil {
		t.Fatal("NamedSources accepted > 16 databases")
	}
}

func TestWorkspaceSearchBoundedParallelAndPartialTimeout(t *testing.T) {
	orig := readWorkspaceSource
	t.Cleanup(func() { readWorkspaceSource = orig })

	var inFlight, peak atomic.Int32
	base := t.TempDir()
	specs := make([]string, 8)
	slowPath := filepath.Join(base, "slow.db")
	for i := range specs {
		p := filepath.Join(base, fmt.Sprintf("fast-%d.db", i))
		if i == 3 {
			p = slowPath
		}
		specs[i] = fmt.Sprintf("m%d=%s", i, p)
	}
	sources, err := NamedSources(specs)
	if err != nil {
		t.Fatal(err)
	}

	readWorkspaceSource = func(ctx context.Context, path string, opts store.SearchOpts) ([]store.SearchResult, error) {
		cur := inFlight.Add(1)
		for {
			prev := peak.Load()
			if cur <= prev || peak.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)

		if path == slowPath {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		time.Sleep(15 * time.Millisecond)
		return []store.SearchResult{{
			ID:              filepath.Base(path),
			Scope:           "project",
			Content:         "healthy match from " + filepath.Base(path),
			Source:          "manual",
			CreatedAt:       100,
			MatchedAllTerms: true,
		}}, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 220*time.Millisecond)
	defer cancel()
	res, err := Search(ctx, sources, "healthy", "project", 20)
	if err != nil {
		t.Fatalf("Search discarded healthy results on partial timeout: %v", err)
	}
	if !res.Partial {
		t.Fatal("expected Partial=true when slow member timed out")
	}
	if len(res.Sources) != len(sources) {
		t.Fatalf("expected %d sources, got %d", len(sources), len(res.Sources))
	}
	if res.Sources[3].Status != "unavailable" {
		t.Fatalf("expected slow source m3 to be unavailable, got %+v", res.Sources[3])
	}
	if len(res.Memories) != len(sources)-1 {
		t.Fatalf("expected %d healthy memories preserved, got %d", len(sources)-1, len(res.Memories))
	}
	if gotPeak := peak.Load(); gotPeak > maxWorkspaceConcurrency {
		t.Fatalf("concurrency exceeded cap %d: peak=%d", maxWorkspaceConcurrency, gotPeak)
	}

	// Explicit cancellation must return context.Canceled instead of partial results.
	cancelCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if _, err := Search(cancelCtx, sources, "healthy", "project", 20); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on canceled ctx, got %v", err)
	}
}

func TestWorkspaceRanksEqualMatchesByEventTime(t *testing.T) {
	original := readWorkspaceSource
	t.Cleanup(func() { readWorkspaceSource = original })
	readWorkspaceSource = func(_ context.Context, path string, _ store.SearchOpts) ([]store.SearchResult, error) {
		if path == "backfill" {
			start := int64(100)
			return []store.SearchResult{{ID: "old", CreatedAt: 300, SourceAt: &start}}, nil
		}
		return []store.SearchResult{{ID: "new", CreatedAt: 200}}, nil
	}
	sources := []Source{{label: "a", path: "backfill"}, {label: "b", path: "new"}}
	result, err := Search(context.Background(), sources, "retry", "project", 2)
	if err != nil || len(result.Memories) != 2 || result.Memories[0].ID != "new" || result.Memories[1].eventTime() != 100 {
		t.Fatalf("workspace order: %+v, %v", result, err)
	}
}
