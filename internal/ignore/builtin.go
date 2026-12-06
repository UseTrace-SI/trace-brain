// Package ignore decides which repository paths trace-brain must not ingest:
// Trace's built-in exclusions (credential files, Git metadata, Trace state
// and agent hook configuration) and the project's .traceignore. It is ported
// from trace-cli internal/manifest (excludes.go, manifest.go and policy.go)
// so that every Trace component skips the same paths; parity_test.go checks
// the shared vectors in testdata/ignore-parity.json.
package ignore

import (
	"strings"
	"unicode"
)

// excluded reports paths Trace never captures or restores: Trace's own and
// agents' hook configuration (see protectedFolded) and secret files.
func excluded(rel string) bool {
	folded := foldPath(rel)
	if protectedFolded(folded) {
		return true
	}
	// Normalize as SecretPath does: a name written with backslashes or a
	// leading ./ is still the secret file.
	if strings.ContainsRune(folded, '\\') || strings.HasPrefix(folded, "./") {
		folded = strings.TrimPrefix(strings.ReplaceAll(folded, "\\", "/"), "./")
	}
	return secretFolded(folded)
}

// protectedFolded reports Git metadata, Trace state and agent hook
// configuration. Restored paths can come from an imported bundle or a recovery
// server, so Git metadata is protected at every depth (a nested repository's
// hooks run on its next commit). Names are compared case-insensitively, as
// case-insensitive file systems (the macOS default) resolve `.GIT` to `.git`.
func protectedFolded(folded string) bool {
	if folded == ".git" || strings.HasPrefix(folded, ".git/") || strings.HasSuffix(folded, "/.git") || strings.Contains(folded, "/.git/") {
		return true
	}
	for _, dir := range []string{".trace", ".trace-brain", ".trace-graph"} {
		if folded == dir || strings.HasPrefix(folded, dir+"/") {
			return true
		}
	}
	return folded == ".mcp.json" ||
		folded == ".claude/settings.local.json" ||
		folded == ".cursor/hooks.json" ||
		folded == ".gemini/settings.json" ||
		folded == ".agents/hooks.json" ||
		folded == ".devin/hooks.json" ||
		folded == ".windsurf/hooks.json" ||
		folded == ".github/hooks/usetrace.json" ||
		folded == ".factory/hooks.json" ||
		folded == ".factory/settings.json" ||
		folded == ".qwen/settings.json" ||
		folded == ".grok/hooks/trace.json" ||
		folded == ".amp/plugins/trace.ts" ||
		folded == ".kilo/plugin/trace.ts" ||
		folded == ".kiro/hooks/trace.json" ||
		folded == ".openclaude/settings.local.json" ||
		folded == ".openhands/hooks.json" ||
		strings.HasPrefix(folded, ".agents/plugins/trace/") ||
		strings.HasPrefix(folded, ".pi/extensions/trace/") ||
		strings.HasPrefix(folded, ".omp/extensions/trace/") ||
		strings.HasPrefix(folded, ".cline/hooks/")
}

// foldPath lowercases rel and drops the code points HFS+ ignores in names,
// which would otherwise let `.g‌it` reach `.git`.
func foldPath(rel string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == 0x200c || r == 0x200d || r == 0x200e || r == 0x200f, r >= 0x202a && r <= 0x202e,
			r >= 0x206a && r <= 0x206f, r == 0xfeff:
			return -1
		}
		return unicode.ToLower(r)
	}, rel)
}

func Excluded(rel string) bool { return excluded(rel) }
