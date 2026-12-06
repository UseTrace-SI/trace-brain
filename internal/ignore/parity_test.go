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
	root := t.TempDir()
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := RepositoryRoot(sub); got != root {
		t.Fatalf("RepositoryRoot = %q; want %q", got, root)
	}
}
