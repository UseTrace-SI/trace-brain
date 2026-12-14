package cli

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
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
		if exists(filepath.Join(d, ".git")) {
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

// excludeStandaloneDatabase keeps a resolved .trace-brain directory out of
// Git by adding it to the repository's info/exclude, as trace init does for
// .trace/. It is best effort: without Git there is nothing to exclude from.
func excludeStandaloneDatabase(ctx context.Context) error {
	if !databaseResolved || projectRoot == "" || filepath.Base(filepath.Dir(dbPath)) != ".trace-brain" || !exists(filepath.Join(projectRoot, ".git")) {
		return nil
	}
	excluded, path, err := standaloneExcluded(ctx, projectRoot)
	if err != nil || excluded {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	current, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	line := ".trace-brain/\n"
	if len(current) > 0 && !bytes.HasSuffix(current, []byte{'\n'}) {
		line = "\n" + line
	}
	if _, err := file.WriteString(line); err != nil {
		file.Close()
		return err
	}
	return file.Close()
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
// .trace-brain, and the file's path.
func standaloneExcluded(ctx context.Context, root string) (bool, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--git-path", "info/exclude")
	command.Env = gitEnv()
	out, err := command.Output()
	if err != nil {
		return false, "", fmt.Errorf("finding the Git exclude file: %w", err)
	}
	path := strings.TrimSpace(string(out))
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return false, path, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		switch strings.TrimSpace(line) {
		case ".trace-brain", ".trace-brain/", "/.trace-brain", "/.trace-brain/", ".trace-brain/*", "/.trace-brain/*":
			return true, path, nil
		}
	}
	return false, path, nil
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
		for _, marker := range []string{standaloneDatabase, integratedDatabase} {
			candidate := filepath.Join(path, filepath.FromSlash(marker))
			if candidate != currentAbs && exists(candidate) {
				found = append(found, candidate)
			}
		}
		if entry.Name() == ".trace" || entry.Name() == ".trace-brain" {
			return fs.SkipDir
		}
		return nil
	})
	return found, truncated
}
