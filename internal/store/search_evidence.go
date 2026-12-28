package store

import (
	"strconv"
	"strings"

	"github.com/UseTrace-SI/trace-brain/internal/redact"
)

// identifierAlias lets one code identifier match the same components in
// order. Never turn a single identifier into independent OR terms.
// Only expand small, unambiguous ASCII identifiers. Ordinary words, short
// initials and tokens with many components retain literal matching.
func identifierAlias(word string) string {
	if len(word) < 4 || len(word) > 128 {
		return ""
	}
	upper := func(c byte) bool { return c >= 'A' && c <= 'Z' }
	lower := func(c byte) bool { return c >= 'a' && c <= 'z' }
	snake := strings.Contains(word, "_")
	parts := make([]string, 0, 4)
	start := 0
	for i := 0; i < len(word); i++ {
		c := word[i]
		if c == '_' {
			if i-start < 2 {
				return ""
			}
			parts = append(parts, word[start:i])
			start = i + 1
			continue
		}
		if !lower(c) && !upper(c) && (c < '0' || c > '9') {
			return ""
		}
		// The last capital of an acronym starts the next word when
		// followed by lower case, as in the H of HTTPHeader's Header.
		if !snake && i > 0 && upper(c) && (!upper(word[i-1]) || i+1 < len(word) && lower(word[i+1])) {
			if i-start < 2 {
				return ""
			}
			parts = append(parts, word[start:i])
			start = i
		}
	}
	if len(parts) == 0 || len(parts) > 5 || len(word)-start < 2 {
		return ""
	}
	if snake {
		return strings.ReplaceAll(word, "_", "")
	}
	return strings.Join(append(parts, word[start:]), " ")
}

// Proximity contributes to BM25 before LIMIT. A tight group of terms can
// include an intervening word such as "the". The NEAR clause only matches
// complete hits and never promotes partial hits into the first tier.
func keywordQueries(terms []string) (all, anyWords string) {
	quoted := quoteTerms(terms)
	for i, t := range terms {
		if alias := identifierAlias(t); alias != "" {
			quoted[i] = "(" + quoted[i] + ` OR "` + alias + `")`
		}
	}
	all = strings.Join(quoted, " AND ")
	if len(terms) > 1 {
		all = "(" + all + ") OR NEAR(" + strings.Join(quoteTerms(terms), " ") + ", " + strconv.Itoa(len(terms)-1) + ")"
	}
	return all, strings.Join(quoted, " OR ")
}

// EvidenceSnippet selects a window in already redacted text. A recent
// listing, a prefix containing warning signals or a stem-only match keeps
// the original prefix. Never fetch a second, unredacted SQL substring.
func EvidenceSnippet(text string, terms []string, limit int) (string, bool) {
	lead, cut := truncateRedactedSnippet(text, limit)
	if !cut || limit < 8 || len(terms) == 0 || len(redact.DetectInjection(lead)) > 0 {
		return lead, cut
	}
	terms = terms[:min(len(terms), maxQueryTerms)]
	words := make(map[string]int, len(terms))
	for i, t := range terms {
		words[strings.ToLower(t)] = i
		if alias := identifierAlias(t); alias != "" {
			words[strings.ToLower(strings.ReplaceAll(alias, " ", "_"))] = i
		}
	}
	// For each word end, its most recent occurrences give the tightest
	// window containing the most distinct query words. Keep the earlier
	// window on a tie. Bound scratch state by the 16 query terms.
	runes := []rune(text)
	var last [maxQueryTerms]int
	width := limit - 2 // reserve room for the leading ellipsis and space
	best, first, end := 0, 0, 0
	for i := 0; i < len(runes); {
		if isWordSeparator(runes[i]) {
			i++
			continue
		}
		start := i
		for i < len(runes) && !isWordSeparator(runes[i]) {
			i++
		}
		if i-start > width {
			continue
		}
		id, ok := words[strings.ToLower(string(runes[start:i]))]
		if !ok {
			continue
		}
		last[id] = start + 1
		hits, earliest := 0, start
		for _, pos := range last[:len(terms)] {
			if pos != 0 && i-pos+1 <= width {
				hits++
				earliest = min(earliest, pos-1)
			}
		}
		if hits > best || (hits == best && hits > 1 && i-earliest < end-first) {
			best, first, end = hits, earliest, i
		}
		if hits == len(terms) && i <= limit {
			return lead, true
		}
	}
	if end <= limit {
		return lead, true
	}
	// Keep a little context before the evidence, then use the rest of
	// the space for its outcome. Advance past a marker at the left edge.
	left := min(first-(width-(end-first))/3, len(runes)-width)
	offset := len(string(runes[:left]))
	if enclosingMarkerStart(text, offset) >= 0 {
		close := strings.Index(text[offset:], redactionMarkerClose)
		if close < 0 {
			return lead, true
		}
		offset += close + len(redactionMarkerClose)
	}
	window, _ := truncateRedactedSnippet(text[offset:], width)
	return "… " + window, true
}
