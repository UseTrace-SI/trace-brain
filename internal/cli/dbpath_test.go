package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitRepository(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root := t.TempDir()
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	// Resolve /var -> /private/var on macOS so paths compare equal.
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func runInDir(t *testing.T, args ...string) string {
	t.Helper()
	saved, root, resolved := dbPath, projectRoot, databaseResolved
	t.Cleanup(func() { dbPath, projectRoot, databaseResolved = saved, root, resolved })
	var out bytes.Buffer
	cmd := newRoot()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("%v: %v (%s)", args, err, &out)
	}
	return out.String()
}

// A command run in a subdirectory uses the repository's database instead of
// creating a second one there, and the database stays out of Git.
func TestDatabaseResolvesFromTheRepositoryRoot(t *testing.T) {
	t.Setenv("TRACE_HOME", t.TempDir())
	t.Setenv(databaseEnv, "")
	root := gitRepository(t)
	sub := filepath.Join(root, "pkg", "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	runInDir(t, "remember", "subdirectory note about flaky retries")
	if exists(filepath.Join(sub, ".trace-brain")) || exists(filepath.Join(root, "pkg", ".trace-brain")) {
		t.Fatal("a nested database was created")
	}
	if !exists(filepath.Join(root, ".trace-brain", "memory.db")) {
		t.Fatal("the repository database was not created at the root")
	}
	t.Chdir(root)
	if out := runInDir(t, "recall", "flaky retries"); !strings.Contains(out, "subdirectory note") {
		t.Fatalf("note not found from the root: %q", out)
	}
	status, err := exec.Command("git", "-C", root, "status", "--porcelain", "--untracked-files=all").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(status), ".trace-brain") {
		t.Fatalf("database is visible to Git:\n%s", status)
	}
	// A second open does not add the exclusion again.
	runInDir(t, "status")
	exclude, err := os.ReadFile(filepath.Join(root, ".git", "info", "exclude"))
	if err != nil || strings.Count(string(exclude), ".trace-brain/") != 1 {
		t.Fatalf("exclude file %q %v", exclude, err)
	}
}

func TestDatabaseUsesTraceDirectoryAndOverrides(t *testing.T) {
	t.Setenv("TRACE_HOME", t.TempDir())
	t.Setenv(databaseEnv, "")
	root := gitRepository(t)
	if err := os.MkdirAll(filepath.Join(root, ".trace"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".trace", "trace.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "src")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	if out := runInDir(t, "doctor"); !strings.Contains(out, "database: "+filepath.Join(root, ".trace", "brain", "memory.db")) {
		t.Fatalf("doctor did not use the Trace directory: %q", out)
	}
	if exists(filepath.Join(root, ".trace-brain")) {
		t.Fatal("standalone directory created in a Trace repository")
	}
	override := filepath.Join(t.TempDir(), "env.db")
	t.Setenv(databaseEnv, override)
	if out := runInDir(t, "doctor"); !strings.Contains(out, "database: "+override) {
		t.Fatalf("doctor ignored %s: %q", databaseEnv, out)
	}
	explicit := filepath.Join(t.TempDir(), "flag.db")
	if out := runInDir(t, "--db", explicit, "doctor"); !strings.Contains(out, "database: "+explicit) {
		t.Fatalf("doctor ignored --db: %q", out)
	}
}

// Outside a repository the current directory keeps its own database.
func TestDatabaseOutsideARepositoryStaysInTheCurrentDirectory(t *testing.T) {
	t.Setenv("TRACE_HOME", t.TempDir())
	t.Setenv(databaseEnv, "")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(filepath.Dir(dir), ".git")) {
		t.Skip("the temporary directory is inside a Git repository")
	}
	t.Chdir(dir)
	if out := runInDir(t, "doctor"); !strings.Contains(out, "database: "+filepath.Join(dir, ".trace-brain", "memory.db")) {
		t.Fatalf("doctor database: %q", out)
	}
}

// doctor names databases an older release created in subdirectories.
func TestDoctorReportsStrayDatabases(t *testing.T) {
	t.Setenv("TRACE_HOME", t.TempDir())
	t.Setenv(databaseEnv, "")
	root := gitRepository(t)
	t.Chdir(root)
	runInDir(t, "remember", "root note")
	stray := filepath.Join(root, "service", ".trace-brain", "memory.db")
	runInDir(t, "--db", stray, "remember", "stray note")
	out := runInDir(t, "doctor")
	if !strings.Contains(out, "warning: another Brain database at "+stray) || !strings.Contains(out, "workspace query --databases") {
		t.Fatalf("doctor did not report the stray database: %q", out)
	}
}
