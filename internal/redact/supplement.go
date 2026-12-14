package redact

import (
	"regexp"
	"strings"
)

// The rules in redact.go are kept identical to trace-cli's
// internal/redact/redact.go, so both components mask the same secrets with
// the same markers (see parity_test.go). The only edit there is that Text
// calls withSupplement.
//
// Brain stores text for a long time and serves it to agents, so it keeps a
// few stricter rules from its earlier redactor that trace-cli does not have.
// They only ever mask more: text they do not touch is redacted exactly as
// trace-cli redacts it. Upstream a rule to trace-cli before relying on it in
// both components.
var supplementPatterns = []struct {
	kind string
	rx   *regexp.Regexp
	hint string // lower-case literal the text must contain
}{
	// A bearer credential outside an Authorization header (a custom header,
	// a log line). trace-cli masks it only near a key-context word.
	{"bearer-token", regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/-]{20,}=*`), "bearer"},
	// Authorization headers with the Bot scheme or a short credential.
	{"authorization", regexp.MustCompile(`(?i)\bauthorization["']?\s*[:=]\s*["']?(?:bearer|basic|token|bot)\s+[A-Za-z0-9._~+/=-]{8,}`), "authorization"},
	{"aws-secret", regexp.MustCompile(`(?i)\b(?:aws[ _-]*)?secret[ _-]*(?:access[ _-]*)?key[^\S\n]*[:=][^\S\n]*["']?[A-Za-z0-9/+=]{40}`), "secret"},
}

// supplementCandidate finds runs the entropy rules below judge.
var supplementCandidate = regexp.MustCompile(`[A-Za-z0-9_+/=-]{20,}`)

// maxSupplementPasses bounds the alternation between the shared rules and the
// supplement. Each pass only adds markers, so text settles in one or two.
const maxSupplementPasses = 4

// withSupplement applies the shared rules, then the supplement, and repeats
// until neither changes the text. A supplement marker can give key context
// to the shared rules (its kind names a token or secret), so stopping after
// one round would let a second redaction mask more than the first.
func (r Redactor) withSupplement(s string, preserveLines bool) string {
	s = r.text(s, preserveLines)
	for i := 0; i < maxSupplementPasses; i++ {
		next := supplement(s, preserveLines)
		if next == s {
			return s
		}
		s = r.text(next, preserveLines)
	}
	return s
}

func supplement(s string, preserveLines bool) string {
	if s == "" {
		return s
	}
	lower := strings.ToLower(s)
	for _, p := range supplementPatterns {
		if !strings.Contains(lower, p.hint) {
			continue
		}
		replaced := replaceMatches(p.rx, s, p.kind, preserveLines)
		if replaced != s {
			s = replaced
			lower = strings.ToLower(s)
		}
	}
	return redactHighEntropy(s)
}

// redactHighEntropy masks a high-entropy run of 20 or more characters that
// either has the shape of a 40-character AWS secret access key (mixed upper
// and lower case letters and digits) or follows a redaction marker within 30
// bytes. Hex digests and UUIDs lack the mixed classes and are left alone.
// Unlike trace-cli, any marker kind gives context here: a secret written
// right after a masked value (or after a marker-shaped literal) is masked.
// Runs are judged left to right against the text already masked, so a run
// masked here gives context to the next one in the same pass.
func redactHighEntropy(s string) string {
	var out strings.Builder
	last := 0
	for _, index := range supplementCandidate.FindAllStringIndex(s, -1) {
		start, end := index[0], index[1]
		value := s[start:end]
		if entropy(value) <= 4.0 {
			continue
		}
		if !looksLikeAWSKey(value) && !afterMarker(out.String(), s[last:start]) {
			continue
		}
		out.WriteString(s[last:start])
		out.WriteString(marker("entropy", value))
		last = end
	}
	if last == 0 {
		return s
	}
	out.WriteString(s[last:])
	return out.String()
}

// afterMarker reports whether a marker starts or ends within the 30 bytes
// that precede a run: the tail of done followed by gap.
func afterMarker(done, gap string) bool {
	window := gap
	if len(window) < 30 {
		window = done[max(0, len(done)-(30-len(window))):] + window
	} else {
		window = window[len(window)-30:]
	}
	return strings.Contains(window, "⟨redacted:") || strings.Contains(window, "⟩")
}

// looksLikeAWSKey reports whether s has the shape of a 40-character AWS
// secret access key: mixed character classes and a base64-like alphabet.
func looksLikeAWSKey(s string) bool {
	if len(s) != 40 {
		return false
	}
	var upper, lower, digit bool
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z':
			upper = true
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= '0' && c <= '9':
			digit = true
		case c == '/' || c == '+' || c == '=' || c == '_' || c == '-':
		default:
			return false
		}
	}
	return upper && lower && digit
}
