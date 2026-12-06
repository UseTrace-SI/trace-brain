package ignore

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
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
	if info, statErr := os.Lstat(ignorePath); statErr == nil && (!info.Mode().IsRegular() || info.Size() > maxPolicyBytes) {
		return Policy{}, fmt.Errorf(".traceignore must be a regular file at most 64 KiB")
	} else if statErr != nil && !os.IsNotExist(statErr) {
		return Policy{}, statErr
	}
	f, err := os.Open(ignorePath)
	if os.IsNotExist(err) {
		return Policy{}, nil
	}
	if err != nil {
		return Policy{}, err
	}
	defer f.Close()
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

// RepositoryRoot returns the nearest directory at or above dir that contains
// .git, where trace-cli reads .traceignore, or dir itself outside a
// repository.
func RepositoryRoot(dir string) string {
	for d := dir; ; {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			return dir
		}
		d = parent
	}
}
