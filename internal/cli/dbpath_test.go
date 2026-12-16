package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/UseTrace-SI/trace-brain/internal/ignore"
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
	for parent := dir; ; parent = filepath.Dir(parent) {
		if ignore.IsGitRepository(parent) {
			t.Skip("the temporary directory is inside a Git repository")
		}
		if filepath.Dir(parent) == parent {
			break
		}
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

func TestFindProjectRootIgnoresEmptyOrInvalidGitMarkers(t *testing.T) {
	// An empty .git directory in a parent must not hijack findProjectRoot.
	parent := t.TempDir()
	sub := filepath.Join(parent, "nested", "work")
	if err := os.MkdirAll(filepath.Join(parent, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := findProjectRoot(sub); got != sub {
		t.Fatalf("findProjectRoot climbed into empty .git parent: got %q, want %q", got, sub)
	}
	// Adding a valid regular HEAD file turns parent into a real repository root.
	if err := os.WriteFile(filepath.Join(parent, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := findProjectRoot(sub); got != parent {
		t.Fatalf("findProjectRoot missed valid .git/HEAD parent: got %q, want %q", got, parent)
	}

	// A regular .git file must start with "gitdir: " to count as a worktree root.
	wtParent := t.TempDir()
	wtSub := filepath.Join(wtParent, "pkg")
	if err := os.MkdirAll(wtSub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtParent, ".git"), []byte("bogus\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := findProjectRoot(wtSub); got != wtSub {
		t.Fatalf("findProjectRoot accepted arbitrary .git file: got %q, want %q", got, wtSub)
	}
	if err := os.WriteFile(filepath.Join(wtParent, ".git"), []byte("gitdir: /some/repo/.git/worktrees/w1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := findProjectRoot(wtSub); got != wtParent {
		t.Fatalf("findProjectRoot missed valid worktree .git file: got %q, want %q", got, wtParent)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(gitEnv(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.invalid",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, out)
	}
}

func TestExcludeStandaloneDatabaseRejectsSymlinksAndForgedGitDir(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	ctx := context.Background()

	// 1. Symlinked .git/info/exclude pointing outside .git must be refused.
	root := gitRepository(t)
	victim := filepath.Join(t.TempDir(), "victim.txt")
	if err := os.WriteFile(victim, []byte("untouched\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	excludePath := filepath.Join(root, ".git", "info", "exclude")
	_ = os.Remove(excludePath)
	if err := os.Symlink(victim, excludePath); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := standaloneExcluded(ctx, root); err == nil {
		t.Fatal("standaloneExcluded accepted symlinked .git/info/exclude")
	}
	if err := excludeStandaloneDatabaseForRoot(ctx, root); err == nil {
		t.Fatal("excludeStandaloneDatabaseForRoot accepted symlinked .git/info/exclude")
	}
	if got, _ := os.ReadFile(victim); string(got) != "untouched\n" {
		t.Fatalf("symlinked exclude modified victim file: %q", got)
	}

	// 2. Intra-.git symlink (.git/info/exclude -> ../config) must also be refused.
	_ = os.Remove(excludePath)
	cfgBefore, err := os.ReadFile(filepath.Join(root, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../config", excludePath); err != nil {
		t.Fatal(err)
	}
	if _, err := standaloneExcluded(ctx, root); err == nil {
		t.Fatal("standaloneExcluded accepted intra-.git symlinked exclude")
	}
	if err := excludeStandaloneDatabaseForRoot(ctx, root); err == nil {
		t.Fatal("excludeStandaloneDatabaseForRoot accepted intra-.git symlinked exclude")
	}
	if cfgAfter, _ := os.ReadFile(filepath.Join(root, ".git", "config")); !bytes.Equal(cfgBefore, cfgAfter) {
		t.Fatal("intra-.git symlink modified .git/config")
	}

	// 3. Symlinked .git/info directory must be refused.
	infoDir := filepath.Join(root, ".git", "info")
	if err := os.RemoveAll(infoDir); err != nil {
		t.Fatal(err)
	}
	outsideDir := t.TempDir()
	if err := os.Symlink(outsideDir, infoDir); err != nil {
		t.Fatal(err)
	}
	if _, err := standaloneExcluded(ctx, root); err == nil {
		t.Fatal("standaloneExcluded accepted symlinked .git/info")
	}
	if err := excludeStandaloneDatabaseForRoot(ctx, root); err == nil {
		t.Fatal("excludeStandaloneDatabaseForRoot accepted symlinked .git/info")
	}
	if _, err := os.Stat(filepath.Join(outsideDir, "exclude")); !os.IsNotExist(err) {
		t.Fatal("symlinked .git/info wrote outside .git")
	}

	// 4. Symlinked .git directory must be refused.
	realRepo := gitRepository(t)
	realExBefore, _ := os.ReadFile(filepath.Join(realRepo, ".git", "info", "exclude"))
	linkRepo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(realRepo, ".git"), filepath.Join(linkRepo, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := standaloneExcluded(ctx, linkRepo); err == nil {
		t.Fatal("standaloneExcluded accepted symlinked .git")
	}
	if err := excludeStandaloneDatabaseForRoot(ctx, linkRepo); err == nil {
		t.Fatal("excludeStandaloneDatabaseForRoot accepted symlinked .git")
	}
	if realExAfter, _ := os.ReadFile(filepath.Join(realRepo, ".git", "info", "exclude")); !bytes.Equal(realExBefore, realExAfter) {
		t.Fatal("symlinked .git modified target repo's exclude")
	}

	// 5. Forged .git file pointing gitdir at another unrelated repo must be refused.
	forgedRepo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(forgedRepo, ".git"), []byte("gitdir: "+filepath.Join(realRepo, ".git")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := standaloneExcluded(ctx, forgedRepo); err == nil {
		t.Fatal("standaloneExcluded accepted forged gitdir pointing to unrelated repo")
	}
	if err := excludeStandaloneDatabaseForRoot(ctx, forgedRepo); err == nil {
		t.Fatal("excludeStandaloneDatabaseForRoot accepted forged gitdir pointing to unrelated repo")
	}
	if realExAfter, _ := os.ReadFile(filepath.Join(realRepo, ".git", "info", "exclude")); !bytes.Equal(realExBefore, realExAfter) {
		t.Fatal("forged gitdir modified unrelated repo's exclude")
	}

	// 6. Oversized .git/info/exclude (> 1 MiB) must be refused without unbounded read.
	bigRepo := gitRepository(t)
	bigExclude := filepath.Join(bigRepo, ".git", "info", "exclude")
	if err := os.WriteFile(bigExclude, bytes.Repeat([]byte("#"), maxExcludeBytes+10), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := standaloneExcluded(ctx, bigRepo); err == nil {
		t.Fatal("standaloneExcluded accepted > 1 MiB exclude file")
	}
	if err := excludeStandaloneDatabaseForRoot(ctx, bigRepo); err == nil {
		t.Fatal("excludeStandaloneDatabaseForRoot accepted > 1 MiB exclude file")
	}

	// 7. Legitimate linked worktree must still succeed safely.
	if err := os.WriteFile(filepath.Join(realRepo, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, realRepo, "add", "main.go")
	runGit(t, realRepo, "commit", "-qm", "init")
	wtDir := filepath.Join(t.TempDir(), "wt")
	runGit(t, realRepo, "worktree", "add", "-q", "-b", "wt-branch", wtDir)
	wtDir, err = filepath.EvalSymlinks(wtDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := excludeStandaloneDatabaseForRoot(ctx, wtDir); err != nil {
		t.Fatalf("legitimate linked worktree failed: %v", err)
	}
	if ok, err := standaloneExcluded(ctx, wtDir); err != nil || !ok {
		t.Fatalf("standaloneExcluded(worktree) = (%v, %v); want (true, nil)", ok, err)
	}
	exAfterWT, err := os.ReadFile(filepath.Join(realRepo, ".git", "info", "exclude"))
	if err != nil || strings.Count(string(exAfterWT), ".trace-brain/") != 1 {
		t.Fatalf("worktree exclude entry missing: %q (err=%v)", exAfterWT, err)
	}

	// 8. Concurrent calls must not write duplicate entries.
	concRepo := gitRepository(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = excludeStandaloneDatabaseForRoot(ctx, concRepo)
		}()
	}
	wg.Wait()
	concEx, err := os.ReadFile(filepath.Join(concRepo, ".git", "info", "exclude"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(concEx), ".trace-brain/"); got != 1 {
		t.Fatalf("concurrent excludeStandaloneDatabaseForRoot wrote %d entries: %q", got, concEx)
	}
}
