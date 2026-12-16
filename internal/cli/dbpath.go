package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/ignore"
	"github.com/UseTrace-SI/trace-brain/internal/platform"
)

// databaseEnv overrides the default memory database path (--db still wins).
const databaseEnv = "TRACE_BRAIN_DB"

const (
	standaloneDatabase = ".trace-brain/memory.db"
	integratedDatabase = ".trace/brain/memory.db"
	traceDatabase      = ".trace/trace.db"
)

// projectRoot is the directory the default database and the default Trace
// paths are resolved against. It is set before every command runs; empty
// means the current directory.
var projectRoot string

// databaseResolved reports that dbPath was chosen by resolveDatabase (not by
// --db or TRACE_BRAIN_DB), so trace-brain may keep its directory out of Git.
var databaseResolved bool

// projectFile joins a path relative to the project root.
func projectFile(rel string) string {
	if projectRoot == "" {
		return rel
	}
	return filepath.Join(projectRoot, rel)
}

// exists reports whether path exists (any file type).
func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// findProjectRoot resolves the directory that owns the memory database for a
// command run in dir. Inside a Git repository it is the nearest directory,
// from dir up to the repository root, that already holds a Brain database or
// a Trace history, else the repository root, so every subdirectory shares one
// database. Outside a repository it is dir itself, as before.
func findProjectRoot(dir string) string {
	gitRoot := ""
	for d := dir; ; {
		if ignore.IsGitRepository(d) {
			gitRoot = d
			break
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	if gitRoot == "" {
		return dir
	}
	for d := dir; ; d = filepath.Dir(d) {
		for _, marker := range []string{standaloneDatabase, integratedDatabase, traceDatabase} {
			if exists(filepath.Join(d, filepath.FromSlash(marker))) {
				return d
			}
		}
		if d == gitRoot {
			return gitRoot
		}
	}
}

// databaseFor returns the memory database of a project root: an existing
// standalone .trace-brain database, else the integrated .trace/brain database
// when Trace manages the repository, else a new standalone database.
func databaseFor(root string) string {
	standalone := filepath.Join(root, filepath.FromSlash(standaloneDatabase))
	if exists(standalone) {
		return standalone
	}
	for _, marker := range []string{integratedDatabase, traceDatabase} {
		if exists(filepath.Join(root, filepath.FromSlash(marker))) {
			return filepath.Join(root, filepath.FromSlash(integratedDatabase))
		}
	}
	return standalone
}

// resolveDatabase sets projectRoot and, unless --db was given, dbPath.
func resolveDatabase(explicit bool) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	projectRoot = findProjectRoot(cwd)
	databaseResolved = false
	if explicit {
		return nil
	}
	if fromEnv := os.Getenv(databaseEnv); fromEnv != "" {
		dbPath = fromEnv
		return nil
	}
	dbPath = databaseFor(projectRoot)
	databaseResolved = true
	return nil
}

const maxExcludeBytes = 1 << 20

var excludeGitMu sync.Mutex

// excludeStandaloneDatabase keeps a resolved .trace-brain directory out of
// Git by adding it to the repository's info/exclude, as trace init does for
// .trace/. It is best effort: without Git there is nothing to exclude from.
func excludeStandaloneDatabase(ctx context.Context) error {
	if !databaseResolved || projectRoot == "" || filepath.Base(filepath.Dir(dbPath)) != ".trace-brain" || !ignore.IsGitRepository(projectRoot) {
		return nil
	}
	return excludeStandaloneDatabaseForRoot(ctx, projectRoot)
}

func excludeStandaloneDatabaseForRoot(ctx context.Context, root string) error {
	gitRoot, err := openValidatedGitCommonRoot(ctx, root)
	if err != nil {
		return err
	}
	defer gitRoot.Close()
	infoStat, err := gitRoot.Lstat("info")
	if errors.Is(err, fs.ErrNotExist) {
		if mkErr := gitRoot.Mkdir("info", 0o755); mkErr != nil && !errors.Is(mkErr, fs.ErrExist) {
			return mkErr
		}
		infoStat, err = gitRoot.Lstat("info")
	}
	if err != nil {
		return err
	}
	if !infoStat.IsDir() {
		return fmt.Errorf("refusing non-directory or symlinked .git/info")
	}
	infoRoot, err := gitRoot.OpenRoot("info")
	if err != nil {
		return err
	}
	defer infoRoot.Close()
	if dot, err := infoRoot.Lstat("."); err != nil || !os.SameFile(infoStat, dot) {
		return fmt.Errorf(".git/info changed while opening")
	}

	excludeGitMu.Lock()
	defer excludeGitMu.Unlock()

	exStat, statErr := infoRoot.Lstat("exclude")
	if statErr == nil && !exStat.Mode().IsRegular() {
		return fmt.Errorf("refusing non-regular or symlinked .git/info/exclude")
	}
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return statErr
	}
	file, err := platform.OpenRootReadWriteNoFollow(infoRoot, "exclude", 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil {
		return err
	}
	if !actual.Mode().IsRegular() {
		return fmt.Errorf("refusing non-regular .git/info/exclude")
	}
	if statErr == nil && !os.SameFile(exStat, actual) {
		return fmt.Errorf(".git/info/exclude changed while opening")
	}
	if postStat, err := infoRoot.Lstat("exclude"); err != nil || !postStat.Mode().IsRegular() || !os.SameFile(postStat, actual) {
		return fmt.Errorf(".git/info/exclude changed while opening")
	}
	unlock := lockExcludeFile(file)
	defer unlock()

	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	current, err := io.ReadAll(io.LimitReader(file, maxExcludeBytes+1))
	if err != nil {
		return err
	}
	if len(current) > maxExcludeBytes {
		return fmt.Errorf(".git/info/exclude exceeds 1 MiB")
	}
	if hasStandaloneExclude(current) {
		return nil
	}
	line := ".trace-brain/\n"
	if len(current) > 0 && !bytes.HasSuffix(current, []byte{'\n'}) {
		line = "\n" + line
	}
	if _, err := file.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	_, err = file.WriteString(line)
	return err
}

func lockExcludeFile(f *os.File) func() {
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := platform.TryLock(f)
		if err == nil {
			return func() { _ = platform.Unlock(f) }
		}
		if !platform.LockHeld(err) || time.Now().After(deadline) {
			return func() {}
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func hasStandaloneExclude(data []byte) bool {
	for _, line := range strings.Split(string(data), "\n") {
		switch strings.TrimSpace(line) {
		case ".trace-brain", ".trace-brain/", "/.trace-brain", "/.trace-brain/", ".trace-brain/*", "/.trace-brain/*":
			return true
		}
	}
	return false
}

// readRegularRootFile reads a small regular file anchored inside root without
// following symlinks.
func readRegularRootFile(root *os.Root, name string, limit int64) ([]byte, error) {
	st, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing non-regular or symlinked %s", name)
	}
	f, err := platform.OpenNoFollow(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !actual.Mode().IsRegular() || !os.SameFile(st, actual) {
		return nil, fmt.Errorf("%s changed while opening", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", name, limit)
	}
	return data, nil
}

// verifyGitCommonDir checks that root looks like a genuine Git common
// directory (regular HEAD file and real objects directory, neither symlinked).
func verifyGitCommonDir(root *os.Root) error {
	head, err := root.Lstat("HEAD")
	if err != nil || !head.Mode().IsRegular() {
		return fmt.Errorf("git directory lacks a regular HEAD file")
	}
	objects, err := root.Lstat("objects")
	if err != nil || !objects.IsDir() {
		return fmt.Errorf("git directory lacks an objects directory")
	}
	return nil
}

// openValidatedGitCommonRoot opens root's common Git directory confined via
// os.OpenRoot, rejecting symlinked .git entries and untrusted gitdir pointers
// that do not point back to this checkout.
func openValidatedGitCommonRoot(ctx context.Context, root string) (*os.Root, error) {
	worktree := root
	if abs, err := filepath.Abs(worktree); err == nil {
		worktree = abs
	}
	if resolved, err := filepath.EvalSymlinks(worktree); err == nil {
		worktree = resolved
	}
	if !platform.IsTrustedGitRoot(worktree, filepath.Join(worktree, ".git")) {
		return nil, fmt.Errorf("refusing untrusted git repository root")
	}
	wtRoot, err := os.OpenRoot(worktree)
	if err != nil {
		return nil, err
	}
	defer wtRoot.Close()
	dotGit, err := wtRoot.Lstat(".git")
	if err != nil {
		return nil, err
	}
	if dotGit.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("refusing symlinked .git entry")
	}
	if !dotGit.IsDir() && !dotGit.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing non-standard .git entry")
	}
	if dotGit.IsDir() {
		gitRoot, err := wtRoot.OpenRoot(".git")
		if err != nil {
			return nil, err
		}
		if dot, err := gitRoot.Lstat("."); err != nil || !os.SameFile(dotGit, dot) {
			gitRoot.Close()
			return nil, fmt.Errorf(".git changed while opening")
		}
		if err := verifyGitCommonDir(gitRoot); err != nil {
			gitRoot.Close()
			return nil, err
		}
		return gitRoot, nil
	}

	// Linked worktree, submodule, or --separate-git-dir: .git is a regular file
	// containing "gitdir: <path>".
	data, err := readRegularRootFile(wtRoot, ".git", 4096)
	if err != nil {
		return nil, err
	}
	firstLine, _, _ := strings.Cut(string(data), "\n")
	rawGitDir, ok := strings.CutPrefix(strings.TrimRight(firstLine, "\r"), "gitdir:")
	if !ok {
		return nil, fmt.Errorf("invalid .git file")
	}
	rawGitDir = strings.TrimSpace(rawGitDir)
	if rawGitDir == "" || strings.ContainsRune(rawGitDir, 0) {
		return nil, fmt.Errorf("invalid gitdir pointer")
	}
	gitdirPath := filepath.FromSlash(rawGitDir)
	if !filepath.IsAbs(gitdirPath) {
		gitdirPath = filepath.Join(worktree, gitdirPath)
	}
	gitdirPath = filepath.Clean(gitdirPath)
	gdStat, err := os.Lstat(gitdirPath)
	if err != nil {
		return nil, err
	}
	if !gdStat.IsDir() {
		return nil, fmt.Errorf("refusing symlinked or non-directory gitdir")
	}
	gdRoot, err := os.OpenRoot(gitdirPath)
	if err != nil {
		return nil, err
	}
	if dot, err := gdRoot.Lstat("."); err != nil || !os.SameFile(gdStat, dot) {
		gdRoot.Close()
		return nil, fmt.Errorf("gitdir changed while opening")
	}
	if head, err := gdRoot.Lstat("HEAD"); err != nil || !head.Mode().IsRegular() {
		gdRoot.Close()
		return nil, fmt.Errorf("gitdir lacks a regular HEAD file")
	}

	// Confirm Git itself agrees on the common directory for worktree.
	gitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	revCommon := exec.CommandContext(gitCtx, "git", "-C", worktree, "rev-parse", "--git-common-dir")
	revCommon.Env = gitEnv()
	commonOut, err := revCommon.Output()
	if err != nil {
		gdRoot.Close()
		return nil, fmt.Errorf("finding the Git common directory: %w", err)
	}
	revCommonPath := strings.TrimSpace(string(commonOut))
	if revCommonPath == "" {
		gdRoot.Close()
		return nil, fmt.Errorf("empty git common dir")
	}
	if !filepath.IsAbs(revCommonPath) {
		revCommonPath = filepath.Join(worktree, filepath.FromSlash(revCommonPath))
	}
	revCommonStat, err := os.Stat(revCommonPath)
	if err != nil {
		gdRoot.Close()
		return nil, err
	}

	if _, err := gdRoot.Lstat("commondir"); err == nil {
		// Linked worktree: verify the back-pointer (<gitdir>/gitdir -> <worktree>/.git)
		// and validate the resolved common directory.
		backData, err := readRegularRootFile(gdRoot, "gitdir", 4096)
		if err != nil {
			gdRoot.Close()
			return nil, fmt.Errorf("untrusted worktree gitdir: %w", err)
		}
		backPath := strings.TrimSpace(string(backData))
		if backPath == "" {
			gdRoot.Close()
			return nil, fmt.Errorf("empty worktree back-pointer")
		}
		if !filepath.IsAbs(backPath) {
			backPath = filepath.Join(gitdirPath, filepath.FromSlash(backPath))
		}
		backStat, err := os.Lstat(backPath)
		if err != nil || !os.SameFile(dotGit, backStat) {
			gdRoot.Close()
			return nil, fmt.Errorf("worktree gitdir does not point back to this checkout")
		}
		commonData, err := readRegularRootFile(gdRoot, "commondir", 4096)
		gdRoot.Close()
		if err != nil {
			return nil, err
		}
		commonRel := strings.TrimSpace(string(commonData))
		if commonRel == "" || strings.ContainsRune(commonRel, 0) {
			return nil, fmt.Errorf("invalid commondir")
		}
		commonPath := filepath.FromSlash(commonRel)
		if !filepath.IsAbs(commonPath) {
			commonPath = filepath.Join(gitdirPath, commonPath)
		}
		commonPath = filepath.Clean(commonPath)
		commonStat, err := os.Lstat(commonPath)
		if err != nil || !commonStat.IsDir() {
			return nil, fmt.Errorf("refusing symlinked or non-directory commondir")
		}
		if !os.SameFile(commonStat, revCommonStat) {
			return nil, fmt.Errorf("commondir mismatch")
		}
		commonRoot, err := os.OpenRoot(commonPath)
		if err != nil {
			return nil, err
		}
		if dot, err := commonRoot.Lstat("."); err != nil || !os.SameFile(commonStat, dot) {
			commonRoot.Close()
			return nil, fmt.Errorf("commondir changed while opening")
		}
		if err := verifyGitCommonDir(commonRoot); err != nil {
			commonRoot.Close()
			return nil, err
		}
		return commonRoot, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		gdRoot.Close()
		return nil, err
	}

	// Submodule or --separate-git-dir: verify objects, core.worktree back-pointer,
	// and agreement with rev-parse --git-common-dir.
	if err := verifyGitCommonDir(gdRoot); err != nil {
		gdRoot.Close()
		return nil, err
	}
	if !os.SameFile(gdStat, revCommonStat) {
		gdRoot.Close()
		return nil, fmt.Errorf("gitdir common-dir mismatch")
	}
	cfgStat, err := gdRoot.Lstat("config")
	if err != nil || !cfgStat.Mode().IsRegular() {
		gdRoot.Close()
		return nil, fmt.Errorf("gitdir lacks a regular config file")
	}
	cfgCmd := exec.CommandContext(gitCtx, "git", "-C", gitdirPath, "config", "--file", filepath.Join(gitdirPath, "config"), "--get", "core.worktree")
	cfgCmd.Env = gitEnv()
	wtOut, err := cfgCmd.Output()
	if err != nil {
		gdRoot.Close()
		return nil, fmt.Errorf("untrusted gitdir without core.worktree back-pointer")
	}
	cfgWT := strings.TrimSpace(string(wtOut))
	if cfgWT == "" {
		gdRoot.Close()
		return nil, fmt.Errorf("empty core.worktree in gitdir")
	}
	if !filepath.IsAbs(cfgWT) {
		cfgWT = filepath.Join(gitdirPath, filepath.FromSlash(cfgWT))
	}
	wtStat, err := wtRoot.Lstat(".")
	if err != nil {
		gdRoot.Close()
		return nil, err
	}
	cfgWTStat, err := os.Stat(cfgWT)
	if err != nil || !os.SameFile(wtStat, cfgWTStat) {
		gdRoot.Close()
		return nil, fmt.Errorf("gitdir core.worktree does not point back to this checkout")
	}
	return gdRoot, nil
}

// gitEnv returns os.Environ() with GIT_* variables scrubbed and LC_ALL=C set
// so ambient GIT_DIR/GIT_WORK_TREE/GIT_INDEX_FILE values cannot redirect
// git -C <root> to an unintended repository.
func gitEnv() []string {
	base := os.Environ()
	env := make([]string, 0, len(base)+1)
	for _, kv := range base {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if strings.HasPrefix(key, "GIT_") || key == "LC_ALL" || key == "LANG" || key == "LANGUAGE" {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "LC_ALL=C")
}

// standaloneExcluded reports whether root's Git exclude file already lists
// .trace-brain.
func standaloneExcluded(ctx context.Context, root string) (bool, error) {
	gitRoot, err := openValidatedGitCommonRoot(ctx, root)
	if err != nil {
		return false, err
	}
	defer gitRoot.Close()
	infoStat, err := gitRoot.Lstat("info")
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !infoStat.IsDir() {
		return false, fmt.Errorf("refusing non-directory or symlinked .git/info")
	}
	infoRoot, err := gitRoot.OpenRoot("info")
	if err != nil {
		return false, err
	}
	defer infoRoot.Close()
	if dot, err := infoRoot.Lstat("."); err != nil || !os.SameFile(infoStat, dot) {
		return false, fmt.Errorf(".git/info changed while opening")
	}
	data, err := readRegularRootFile(infoRoot, "exclude", maxExcludeBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return hasStandaloneExclude(data), nil
}

// strayDatabases lists Brain databases under root other than current, such
// as ones an older trace-brain created when run in a subdirectory. The walk
// is bounded and skips dependency and VCS directories.
func strayDatabases(root, current string) ([]string, bool) {
	const maxEntries, maxDepth = 20000, 12
	currentAbs, _ := filepath.Abs(current)
	var found []string
	visited, truncated := 0, false
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		visited++
		if visited > maxEntries {
			truncated = true
			return fs.SkipAll
		}
		if !entry.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		if strings.Count(filepath.ToSlash(rel), "/") >= maxDepth {
			truncated = true
			return fs.SkipDir
		}
		switch entry.Name() {
		case ".git", "node_modules", "vendor", ".trace-graph":
			return fs.SkipDir
		}
		if path != root && ignore.IsGitRepository(path) {
			return fs.SkipDir
		}
		for _, marker := range []string{standaloneDatabase, integratedDatabase} {
			candidate := filepath.Join(path, filepath.FromSlash(marker))
			if candidate != currentAbs {
				if info, err := os.Lstat(candidate); err == nil && info.Mode().IsRegular() {
					found = append(found, candidate)
				}
			}
		}
		if entry.Name() == ".trace" || entry.Name() == ".trace-brain" {
			return fs.SkipDir
		}
		return nil
	})
	return found, truncated
}
