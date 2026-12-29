package cli

import (
	"bytes"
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
