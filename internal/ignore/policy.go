package ignore

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/UseTrace-SI/trace-brain/internal/platform"
)

// maxPolicyBytes is trace-cli's .traceignore size limit.
const maxPolicyBytes = 65536

// Policy holds a project's .traceignore patterns. The syntax is trace-cli's:
// one relative path, directory prefix (ending in /) or single-level glob per
// line; # starts a comment; a pattern without / also matches any one path
// element; ! and ** are rejected rather than misread.
type Policy struct {
	excludes []string
}

// LoadPolicy reads root/.traceignore. A missing file is an empty policy; a
// file that is not regular, exceeds 64 KiB or has an unsupported pattern is
// an error, so callers fail closed instead of ingesting excluded paths.
func LoadPolicy(root string) (Policy, error) {
	ignorePath := filepath.Join(root, ".traceignore")
	f, err := platform.OpenRegularNoFollow(ignorePath)
	if errors.Is(err, os.ErrNotExist) {
		return Policy{}, nil
	}
	if err != nil {
		if errors.Is(err, platform.ErrNotRegularFile) {
			return Policy{}, fmt.Errorf(".traceignore must be a regular file at most 64 KiB")
		}
		return Policy{}, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil {
		return Policy{}, err
	} else if !info.Mode().IsRegular() || info.Size() > maxPolicyBytes {
		return Policy{}, fmt.Errorf(".traceignore must be a regular file at most 64 KiB")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxPolicyBytes+1))
	if err != nil {
		return Policy{}, err
	}
	return ParsePolicy(string(b))
}

// ParsePolicy parses .traceignore text.
func ParsePolicy(text string) (Policy, error) {
	patterns, err := parsePathExclusions(text)
	return Policy{excludes: patterns}, err
}

func parsePathExclusions(text string) ([]string, error) {
	if len(text) > maxPolicyBytes {
		return nil, fmt.Errorf(".traceignore exceeds 64 KiB")
	}
	var patterns []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "!") || strings.Contains(line, "**") {
			return nil, fmt.Errorf(".traceignore supports relative paths, directory prefixes and single-level globs; ! and ** are unsupported")
		}
		if _, err := path.Match(line, ""); err != nil {
			return nil, fmt.Errorf("invalid .traceignore pattern: %w", err)
		}
		patterns = append(patterns, strings.TrimPrefix(line, "/"))
	}
	return patterns, nil
}

// Excluded reports whether the slash-separated repository-relative path rel
// matches a pattern.
func (p Policy) Excluded(rel string) bool {
	for _, pattern := range p.excludes {
		if strings.HasSuffix(pattern, "/") {
			base := strings.TrimSuffix(pattern, "/")
			if rel == base || strings.HasPrefix(rel, pattern) {
				return true
			}
		}
		if match, _ := path.Match(pattern, rel); match {
			return true
		}
		if !strings.Contains(pattern, "/") {
			for _, part := range strings.Split(rel, "/") {
				if match, _ := path.Match(pattern, part); match {
					return true
				}
			}
		}
	}
	return false
}

// Matcher combines Trace's built-in exclusions with root's .traceignore. The
// returned function takes slash-separated paths relative to root.
func Matcher(root string) (func(rel string) bool, error) {
	policy, err := LoadPolicy(root)
	if err != nil {
		return nil, err
	}
	return func(rel string) bool { return Excluded(rel) || policy.Excluded(rel) }, nil
}

// IsGitRepository reports whether dir is a trusted Git worktree root: .git
// must be either a directory containing a regular HEAD file, or a regular file
// beginning with "gitdir: ". On Unix, world-writable sticky directories and
// directories or .git markers owned by a different user ID are refused.
func IsGitRepository(dir string) bool {
	gitPath := filepath.Join(dir, ".git")
	if !platform.IsTrustedGitRoot(dir, gitPath) {
		return false
	}
	info, err := os.Lstat(gitPath)
	if err != nil {
		return false
	}
	if info.IsDir() {
		headInfo, err := os.Lstat(filepath.Join(gitPath, "HEAD"))
		return err == nil && headInfo.Mode().IsRegular()
	}
	if !info.Mode().IsRegular() {
		return false
	}
	f, err := platform.OpenRegularNoFollow(gitPath)
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return false
	}
	if !bytes.HasPrefix(data, []byte("gitdir: ")) {
		return false
	}
	firstLine, _, _ := strings.Cut(string(data[len("gitdir: "):]), "\n")
	target := strings.TrimSpace(firstLine)
	return target != "" && !strings.ContainsRune(target, 0)
}

// RepositoryRoot returns the nearest directory at or above dir that is a valid
// Git worktree root, where trace-cli reads .traceignore, or dir itself outside
// a repository.
func RepositoryRoot(dir string) string {
	for d := dir; ; {
		if IsGitRepository(d) {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			return dir
		}
		d = parent
	}
}
