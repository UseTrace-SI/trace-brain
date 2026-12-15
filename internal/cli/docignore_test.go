package cli

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-brain/internal/platform"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// documents sync honors the repository's .traceignore, matched against
// repository-relative paths even when the source is a subdirectory.
func TestDocumentSyncHonorsTraceignore(t *testing.T) {
	t.Setenv("TRACE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root := gitRepository(t)
	writeTree(t, root, map[string]string{
		".traceignore":             "customer-notes/\ndocs/internal/\n*.draft.md\n",
		"customer-notes/plan.md":   "zebracorn launch plan",
		"docs/guide.md":            "public guide mentions narwhal",
		"docs/internal/roadmap.md": "internal roadmap mentions zebracorn",
		"docs/notes.draft.md":      "draft mentions zebracorn",
		"docs/.env.md":             "zebracorn environment",
	})
	database := filepath.Join(t.TempDir(), "memory.db")
	for _, source := range []string{root, filepath.Join(root, "docs")} {
		runInDir(t, "--db", database, "documents", "sync", "--root", source)
	}
	if out := runInDir(t, "--db", database, "recall", "zebracorn"); strings.TrimSpace(out) != "" {
		t.Fatalf("excluded documents were ingested: %q", out)
	}
	if out := runInDir(t, "--db", database, "recall", "narwhal"); !strings.Contains(out, "public guide") {
		t.Fatalf("ordinary document missing: %q", out)
	}
}

func TestDocumentSyncRejectsAnUnsupportedTraceignore(t *testing.T) {
	root := gitRepository(t)
	writeTree(t, root, map[string]string{".traceignore": "secrets/\n!secrets/public.md\n", "guide.md": "text"})
	if _, _, err := collectDocuments(context.Background(), root); err == nil || !strings.Contains(err.Error(), ".traceignore") {
		t.Fatalf("invalid .traceignore accepted: %v", err)
	}
}

// Session evidence sent to an extraction agent leaves out recorded changes
// to secret files and .traceignore'd paths.
func TestSessionEvidenceOmitsExcludedFileChanges(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{".traceignore": "secrets/\n"})
	if err := os.MkdirAll(filepath.Join(root, ".trace"), 0o700); err != nil {
		t.Fatal(err)
	}
	traceDB := filepath.Join(root, ".trace", "trace.db")
	src, err := sql.Open("sqlite", platform.FileURI(traceDB, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	for _, statement := range []string{
		"CREATE TABLE turns(id TEXT, session_id TEXT, seq INTEGER, prompt TEXT, reasoning TEXT)",
		"CREATE TABLE ops(id TEXT, session_id TEXT, path TEXT, kind TEXT, at INTEGER)",
		"INSERT INTO turns VALUES('t1','s1',1,'edit files','done')",
		"INSERT INTO ops VALUES('o1','s1','src/app.go','write',1),('o2','s1','.env','write',2),('o3','s1','secrets/plan.md','write',3),('o4','s1','certs/server.pem','write',4)",
	} {
		if _, err := src.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	evidence, err := sessionEvidence(context.Background(), src, "s1", "agent", 1, changeExclusions(traceDB))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(evidence, "src/app.go") || strings.Contains(evidence, ".env") || strings.Contains(evidence, "secrets/plan.md") || strings.Contains(evidence, "server.pem") || !strings.Contains(evidence, `"file_changes_excluded":3`) {
		t.Fatalf("evidence %s", evidence)
	}
}
