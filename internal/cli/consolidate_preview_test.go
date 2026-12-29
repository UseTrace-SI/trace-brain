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
)

func TestConsolidatePreviewReadOnlyCLI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	for _, n := range []string{"We use Jest for tests.", "We use Vitest for tests.", "Use the short flag.", "Use the short flag."} {
		runBrain(t, path, "remember", n)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0600) })
	var p store.ConsolidationPreview
	raw := runBrain(t, path, "consolidate", "preview", "--json", "--limit=1", "--since=2020-01-01T00:00:00Z")
	if err := json.Unmarshal(raw, &p); err != nil || p.Protocol != 1 || p.Total != 2 || len(p.Items) != 1 || !p.More || !p.ReadOnly || !p.LocalOnly || p.SourceVerified || p.Since != 1577836800000 {
		t.Fatalf("bad result %s %v", raw, err)
	}
	plain := string(runBrain(t, path, "consolidate", "preview"))
	for _, part := range []string{"2 pairs", "unverified", "Earlier", "Later", "We use Jest", "We use Vitest", "duplicate", "--since"} {
		if !strings.Contains(plain, part) {
			t.Errorf("missing %q in %s", part, plain)
		}
	}
	if q := reviewProposals(t, path); len(q.Proposals) > 0 {
		t.Fatal("preview queued changes")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("database changed %v", err)
	}
}

func TestConsolidatePreviewRequest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for i, note := range []string{"Our code formatter is Black.", "Replace Black with Ruff for code formatting."} {
		if err := store.Remember(context.Background(), db, []string{"a", "b"}[i], "project", note, "manual", int64(10+i)); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	plain := string(runBrain(t, path, "consolidate", "preview"))
	if !strings.Contains(plain, "  Request ") || !strings.Contains(plain, "ruff proposed for code formatting") || strings.Contains(plain, "uses ruff") {
		t.Fatalf("misleading request details %s", plain)
	}
	raw := runBrain(t, path, "consolidate", "preview", "--json")
	var p store.ConsolidationPreview
	if err := json.Unmarshal(raw, &p); err != nil || len(p.Items) != 1 || p.Items[0].Earlier.Requested || !p.Items[0].Later.Requested {
		t.Fatalf("missing request metadata %s %v", raw, err)
	}
}

func TestConsolidatePreviewInvalidAndMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.db")
	for _, flag := range []string{"--limit=-1", "--limit=101", "--offset=-1", "--since=bad", "--since=2999-12-31T00:00:00Z", "--json"} {
		if err := runBrainError(t, path, "consolidate", "preview", flag); err == nil {
			t.Errorf("accepted %s", flag)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("created missing index")
		}
	}
}

func TestPreviewMatchesImportedTurnsFromRefresh(t *testing.T) {
	src, source, _ := batchSource(t, 2)
	path := filepath.Join(filepath.Dir(source), "memory.db")
	if _, err := src.Exec(`UPDATE turns SET prompt='Private unrelated prompt.',
 reasoning=CASE seq WHEN 0 THEN 'Assistant response: We use Jest for tests.' ELSE 'Assistant response: We use Vitest for tests.' END`); err != nil {
		t.Fatal(err)
	}
	runBrain(t, path, "refresh", "--trace-db", source)
	other := filepath.Join(t.TempDir(), "other.db")
	if err := os.WriteFile(other, nil, 0600); err != nil {
		t.Fatal(err)
	}
	preview := func(trace, scope string) store.ConsolidationPreview {
		t.Helper()
		raw := runBrain(t, path, "consolidate", "preview", "--json", "--scope", scope, "--trace-db", trace)
		var view store.ConsolidationPreview
		if err := json.Unmarshal(raw, &view); err != nil || !view.ReadOnly || !view.LocalOnly || view.SourceVerified {
			t.Fatalf("invalid review: %s", raw)
		}
		for _, hidden := range []string{source, "Private unrelated", "session_id", "turn_id", "t000", "t001"} {
			if strings.Contains(string(raw), hidden) {
				t.Fatalf("leaked %q: %s", hidden, raw)
			}
		}
		return view
	}
	view := preview(source, "project")
	if view.Total != 1 || view.Items[0].Earlier.Object != "jest" || view.Items[0].Later.Object != "vitest" ||
		view.Items[0].Later.Quote != "We use Vitest for tests." {
		t.Fatalf("expected one recorded change, got %+v", view)
	}
	if preview(other, "project").Total != 0 || preview(source, "turns").Total != 0 || preview(source, "test/example.ts").Total != 0 {
		t.Fatal("comparison escaped its Trace source or project scope")
	}
	id := view.Items[0].Later.MemoryID
	var full, refs store.Memory
	if err := json.Unmarshal(runBrain(t, path, "get", "--", id), &full); err != nil {
		t.Fatal(err)
	}
	raw := runBrain(t, path, "get", "--metadata-only", "--", id)
	if err := json.Unmarshal(raw, &refs); err != nil || refs.Content != "" || bytes.Contains(raw, []byte("Private unrelated")) ||
		refs.Source != "trace-import" || refs.SessionID != "s" || refs.TurnID != "t001" || refs.Scope != "turns" ||
		!strings.Contains(full.Content, "Private unrelated") {
		t.Fatalf("bad provenance: %s", raw)
	}
	full.Content = ""
	if full != refs {
		t.Fatal("metadata reader changed a source identifier")
	}
	if _, err := src.Exec("DELETE FROM turns WHERE id='t001'"); err != nil {
		t.Fatal(err)
	}
	runBrain(t, path, "refresh", "--trace-db", source)
	if preview(source, "project").Total != 0 {
		t.Fatal("deleted turn still supports a recorded change")
	}
	if q := reviewProposals(t, path); len(q.Proposals) != 0 {
		t.Fatal("preview queued changes")
	}
}
