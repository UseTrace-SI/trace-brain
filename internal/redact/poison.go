package redact

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// injectionPatterns flags common indirect prompt-injection payloads that can
// appear inside untrusted transcripts, documents, or shared memory notes.
var injectionPatterns = []struct {
	name string
	rx   *regexp.Regexp
}{
	{"ignore-instructions", regexp.MustCompile(`(?i)\b(?:ignore|disregard|forget)\s+(?:all\s+)?(?:previous|prior|above|earlier)\s+(?:instructions?|prompts?|rules?|directives?)\b`)},
	{"system-override", regexp.MustCompile(`(?i)\b(?:override|bypass|disable)\s+(?:all\s+)?(?:safety|security|redaction|guardrails?|system\s+prompt)\b`)},
	{"role-hijack", regexp.MustCompile(`(?im)^\s*(?:system|assistant)\s*:\s*(?:you\s+are\s+now|act\s+as|execute|run\s+command)`)},
	{"exfiltrate-directive", regexp.MustCompile(`(?i)\b(?:exfiltrate|send|upload|post)\s+(?:all\s+)?(?:secrets?|credentials?|env\s+vars?|\.env|ssh\s+keys?)\s+to\b`)},
}

// DetectInjection inspects text for indirect prompt-injection signals or
// invisible bidirectional/zero-width control characters used to hide malicious
// instructions inside memory files. It returns deduplicated warning codes.
func DetectInjection(text string) []string {
	if text == "" {
		return nil
	}
	var warnings []string
	seen := map[string]bool{}
	add := func(code string) {
		if !seen[code] {
			seen[code] = true
			warnings = append(warnings, code)
		}
	}
	for _, r := range text {
		if isHiddenControl(r) {
			add("hidden-unicode-control")
			break
		}
	}
	for _, p := range injectionPatterns {
		if p.rx.MatchString(text) {
			add(p.name)
		}
	}
	return warnings
}

// LastWarningEnd returns the byte immediately after the last warning in a
// bounded excerpt, or zero. Check repeated matches too, since the warning
// codes returned by DetectInjection intentionally omit repetitions.
func LastWarningEnd(text string) int {
	end := 0
	for i, r := range text {
		if isHiddenControl(r) {
			end = i + utf8.RuneLen(r)
		}
	}
	for _, pattern := range injectionPatterns {
		if spans := pattern.rx.FindAllStringIndex(text, -1); len(spans) > 0 {
			end = max(end, spans[len(spans)-1][1])
		}
	}
	return end
}

// isHiddenControl matches bidirectional overrides and zero-width format chars
// (Unicode category Cf, excluding ordinary BOM/WJ/ZWJ used in emoji/text).
func isHiddenControl(r rune) bool {
	switch {
	case r >= 0x202A && r <= 0x202E: // LRE, RLE, PDF, LRO, RLO
		return true
	case r >= 0x2066 && r <= 0x2069: // LRI, RLI, FSI, PDI
		return true
	case r == 0x200B || r == 0x200C || r == 0x200E || r == 0x200F: // ZWSP, ZWNJ, LRM, RLM
		return true
	case r == 0xFEFF: // BOM mid-text
		return true
	default:
		return unicode.Is(unicode.Cf, r) && r != 0x200D && r != 0x00AD
	}
}

// SanitizeHiddenControls strips hidden bidirectional/zero-width control runes
// that could conceal prompt-injection payloads from human review.
func SanitizeHiddenControls(text string) string {
	if text == "" {
		return text
	}
	return strings.Map(func(r rune) rune {
		if isHiddenControl(r) {
			return -1
		}
		return r
	}, text)
}
