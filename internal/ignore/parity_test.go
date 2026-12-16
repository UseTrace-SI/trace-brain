package ignore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// testdata/ignore-parity.json was generated from trace-cli internal/manifest
// at trace_cli_commit; both components must exclude exactly these paths.
func TestIgnoreParityWithTraceCLI(t *testing.T) {
	data, err := os.ReadFile("testdata/ignore-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	type pathCase struct {
		Path     string `json:"path"`
		Excluded bool   `json:"excluded"`
	}
	var set struct {
		Builtin  []pathCase `json:"builtin"`
		Policies []struct {
			Name    string     `json:"name"`
			Policy  string     `json:"traceignore"`
			Invalid bool       `json:"invalid"`
			Paths   []pathCase `json:"paths"`
		} `json:"policies"`
	}
	if err := json.Unmarshal(data, &set); err != nil {
		t.Fatal(err)
	}
	if len(set.Builtin) < 40 || len(set.Policies) < 5 {
		t.Fatalf("parity corpus too small: %d paths, %d policies", len(set.Builtin), len(set.Policies))
	}
	for _, c := range set.Builtin {
		if got := Excluded(c.Path); got != c.Excluded {
			t.Errorf("Excluded(%q) = %v; trace-cli says %v", c.Path, got, c.Excluded)
		}
	}
	for _, p := range set.Policies {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, ".traceignore"), []byte(p.Policy), 0o600); err != nil {
			t.Fatal(err)
		}
		match, err := Matcher(root)
		if p.Invalid {
			if err == nil {
				t.Errorf("%s: policy %q accepted", p.Name, p.Policy)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", p.Name, err)
		}
		for _, c := range p.Paths {
			if got := match(c.Path); got != c.Excluded {
				t.Errorf("%s: %q excluded = %v; trace-cli says %v", p.Name, c.Path, got, c.Excluded)
			}
		}
	}
}

func TestPolicyFileMustBeABoundedRegularFile(t *testing.T) {
	root := t.TempDir()
	if match, err := Matcher(root); err != nil || match("docs/a.md") || !match(".env") {
		t.Fatalf("missing policy: %v", err)
	}
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte("docs/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, ".traceignore")); err == nil {
		if _, err := Matcher(root); err == nil {
			t.Fatal("symlinked .traceignore accepted")
		}
		os.Remove(filepath.Join(root, ".traceignore"))
	}
	large := make([]byte, maxPolicyBytes+1)
	for i := range large {
		large[i] = '#'
	}
	if err := os.WriteFile(filepath.Join(root, ".traceignore"), large, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Matcher(root); err == nil {
		t.Fatal("oversized .traceignore accepted")
	}
}

func TestRepositoryRoot(t *testing.T) {
	// An empty .git directory in a parent must NOT be treated as a repository root.
	root := t.TempDir()
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := RepositoryRoot(sub); got != sub {
		t.Fatalf("empty .git dir treated as repo root: got %q, want %q", got, sub)
	}

	// A .git directory containing a regular HEAD file IS recognized.
	if err := os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := RepositoryRoot(sub); got != root {
		t.Fatalf("RepositoryRoot(.git/HEAD) = %q; want %q", got, root)
	}

	// A regular .git file beginning with "gitdir: " IS recognized (worktree/submodule),
	// whereas arbitrary content or an empty gitdir pointer is ignored.
	wtRoot := t.TempDir()
	wtSub := filepath.Join(wtRoot, "pkg")
	if err := os.MkdirAll(wtSub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtRoot, ".git"), []byte("not a gitdir\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := RepositoryRoot(wtSub); got != wtSub {
		t.Fatalf("invalid .git file treated as repo root: got %q, want %q", got, wtSub)
	}
	if err := os.WriteFile(filepath.Join(wtRoot, ".git"), []byte("gitdir:   \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := RepositoryRoot(wtSub); got != wtSub {
		t.Fatalf("blank gitdir .git file treated as repo root: got %q, want %q", got, wtSub)
	}
	if err := os.WriteFile(filepath.Join(wtRoot, ".git"), []byte("gitdir: /path/to/main/.git/worktrees/wt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := RepositoryRoot(wtSub); got != wtRoot {
		t.Fatalf("RepositoryRoot(worktree .git file) = %q; want %q", got, wtRoot)
	}

	// A symlinked .git entry is rejected.
	linkRoot := t.TempDir()
	linkSub := filepath.Join(linkRoot, "sub")
	if err := os.MkdirAll(linkSub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, ".git"), filepath.Join(linkRoot, ".git")); err == nil {
		if got := RepositoryRoot(linkSub); got != linkSub {
			t.Fatalf("symlinked .git treated as repo root: got %q, want %q", got, linkSub)
		}
	}
}
