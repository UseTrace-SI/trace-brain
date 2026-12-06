package cli

import (
	"fmt"
	"path/filepath"

	"github.com/UseTrace-SI/trace-brain/internal/ignore"
)

// documentExclusions reports whether a document (a slash-separated path
// relative to the canonical source root) is excluded by Trace's built-in
// credential and state exclusions or by the .traceignore of the repository
// that contains the source, matched against its repository-relative path as
// trace-cli does. An unreadable or invalid .traceignore is an error, so a sync
// never ingests what the project excluded.
func documentExclusions(sourceRoot string) (func(string) bool, error) {
	repository := ignore.RepositoryRoot(sourceRoot)
	match, err := ignore.Matcher(repository)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", filepath.Join(repository, ".traceignore"), err)
	}
	prefix, err := filepath.Rel(repository, sourceRoot)
	if err != nil {
		return nil, err
	}
	prefix = filepath.ToSlash(prefix)
	return func(rel string) bool {
		if prefix != "." {
			rel = prefix + "/" + rel
		}
		return match(rel)
	}, nil
}

// changeExclusions filters the file paths recorded in a Trace history by the
// same rules, relative to the repository that owns traceDB
// (<repository>/.trace/trace.db). Outside that layout only the built-in
// exclusions apply.
func changeExclusions(traceDB string) func(string) bool {
	if filepath.Base(filepath.Dir(traceDB)) == ".trace" {
		if match, err := ignore.Matcher(filepath.Dir(filepath.Dir(traceDB))); err == nil {
			return match
		}
		// An invalid .traceignore cannot be honored path by path; exclude
		// every recorded path rather than guess.
		return func(string) bool { return true }
	}
	return ignore.Excluded
}
