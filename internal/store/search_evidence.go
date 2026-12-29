package store

import (
	"strconv"
	"strings"
	"unicode/utf8"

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

// A short query in its original order is extra evidence, including words
// dropped as stopwords. Never truncate it: a partial phrase could promote
// a result that lacks a required word into the all-terms tier.
func orderedPhrase(query string) []string {
	// Keep the existing NEAR ranking for pairs ("deploy release" and
	// "deploy the release"). Identifiers have their own expansion rules.
	if strings.Contains(query, "_") {
		return nil
	}
	parts := strings.FieldsFunc(query, isWordSeparator)
	if len(parts) < 3 || len(parts) > 6 {
		return nil
	}
	return parts
}

// Proximity contributes to BM25 before LIMIT. A tight group of terms can
// include an intervening word such as "the". The NEAR clause only matches
// complete hits and never promotes partial hits into the first tier.
func keywordQueries(terms, phrase []string) (all, anyWords string) {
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
	if len(phrase) > 0 {
		all += ` OR "` + strings.Join(phrase, " ") + `"`
	}
	return all, strings.Join(quoted, " OR ")
}

// An identifier contributes one query hit only when all its components
// are adjacent, in order. Index phrases by their final word to avoid
// comparing every term at every position. Literal terms retain underscores.
type snippetPhrase struct {
	id     int
	before []string
}

func snippetTerms(terms []string) (map[string][]int, map[string][]snippetPhrase) {
	words := make(map[string][]int, len(terms))
	phrases := make(map[string][]snippetPhrase)
	for i, t := range terms {
		literal := strings.ToLower(t)
		words[literal] = append(words[literal], i)
		alias := strings.ToLower(identifierAlias(t))
		if alias == "" {
			continue
		}
		if strings.Contains(literal, "_") {
			// The alternate spelling of snake_case is the compact form.
			words[alias] = append(words[alias], i)
			alias = literal
		}
		parts := strings.Split(strings.ReplaceAll(alias, "_", " "), " ")
		last := parts[len(parts)-1]
		phrases[last] = append(phrases[last], snippetPhrase{i, parts[:len(parts)-1]})
	}
	return words, phrases
}

func componentSeparator(r rune) bool { return r == '_' || isWordSeparator(r) }

// Each phrase has at most six short ASCII components. Bound the backward
// scan by the available excerpt width, even across long separator runs.
func (p snippetPhrase) start(text []rune, at, floor int) int {
	for i := len(p.before) - 1; i >= 0; i-- {
		for at > floor && componentSeparator(text[at-1]) {
			at--
		}
		end := at
		for at > floor && !componentSeparator(text[at-1]) {
			at--
		}
		if at == end || (at > 0 && !componentSeparator(text[at-1])) ||
			!strings.EqualFold(string(text[at:end]), p.before[i]) {
			return -1
		}
	}
	return at
}

// EvidenceSnippet selects a window in already redacted text. A listing by
// time or a stem-only match keeps the original prefix. A long, warned
// prefix may share space with a later hit only after its last warning.
func EvidenceSnippet(text string, terms []string, limit int) (string, bool) {
	var phrase []string
	if len(terms) >= 3 && len(terms) <= 6 {
		phrase = orderedPhrase(strings.Join(terms, " "))
	}
	return evidenceSnippet(text, terms, phrase, limit)
}

func evidenceSnippet(text string, terms, phrase []string, limit int) (string, bool) {
	lead, cut := truncateRedactedSnippet(text, limit)
	if !cut || limit < 8 || len(terms) == 0 {
		return lead, cut
	}
	warned := len(redact.DetectInjection(lead)) != 0
	if warned && limit < 512 {
		return lead, cut
	}
	terms = terms[:min(len(terms), maxQueryTerms)]
	words, phrases := snippetTerms(terms)
	if len(phrase) > 0 {
		n := len(phrase) - 1
		key := strings.ToLower(phrase[n])
		phrases[key] = append(phrases[key], snippetPhrase{-1, phrase[:n]})
	}
	// For each word end, its most recent occurrences give the tightest
	// window containing the most distinct query words. Keep the earlier
	// window on a tie. Bound scratch state by the 16 query terms.
	runes := []rune(text)
	var last [maxQueryTerms]int
	width := limit - 2 // reserve room for the leading ellipsis and space
	best, first, end := 0, 0, 0
	record := func(id, start, i int) bool {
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
		return len(phrase) == 0 && hits == len(terms) && i <= limit
	}
scan:
	for i := 0; i < len(runes); {
		if isWordSeparator(runes[i]) {
			i++
			continue
		}
		start := i
		// SQLite tokenizes underscores like punctuation. Check the
		// components in order and also consider the full literal token.
		var literal string
		for i < len(runes) && !isWordSeparator(runes[i]) {
			if runes[i] == '_' {
				i++
				continue
			}
			from := i
			for i < len(runes) && !componentSeparator(runes[i]) {
				i++
			}
			if len(phrases) == 0 || i-from > width {
				continue
			}
			component := strings.ToLower(string(runes[from:i]))
			if from == start && (i == len(runes) || runes[i] != '_') {
				literal = component
			}
			for _, p := range phrases[component] {
				left := p.start(runes, from, max(0, i-width))
				if left < 0 {
					continue
				}
				if p.id == -1 { // complete query in order
					first, end = left, i
					break scan
				}
				if record(p.id, left, i) {
					return lead, true
				}
			}
		}
		if i-start > width {
			continue
		}
		if literal == "" {
			literal = strings.ToLower(string(runes[start:i]))
		}
		for _, id := range words[literal] {
			if record(id, start, i) {
				return lead, true
			}
		}
	}
	if end <= limit {
		return lead, true
	}
	prefix := "… "
	if warned {
		// Keep at least half the original excerpt and the entire paragraph
		// containing the last signal. Without a safe break, prefer the
		// original to any split that could lose warning context.
		head, _ := truncateRedactedSnippet(lead, limit-128-3)
		stop := strings.LastIndex(head, "\n\n")
		if stop < 0 || stop < redact.LastWarningEnd(lead) || utf8.RuneCountInString(head[:stop]) < limit/2 {
			return lead, true
		}
		prefix = head[:stop] + "\n…\n"
		width = limit - utf8.RuneCountInString(prefix)
		if end-first > width {
			return lead, true
		}
	}
	// Keep a little context before the evidence, then use the rest of
	// the space for its outcome. Advance past a marker at the left edge.
	left := min(first-(width-(end-first))/3, len(runes)-width)
	if warned && left < limit-width {
		return lead, true
	}
	offset := len(string(runes[:left]))
	if enclosingMarkerStart(text, offset) >= 0 {
		close := strings.Index(text[offset:], redactionMarkerClose)
		if close < 0 {
			return lead, true
		}
		offset += close + len(redactionMarkerClose)
	}
	window, _ := truncateRedactedSnippet(text[offset:], width)
	if warned && (offset > len(string(runes[:first])) || offset+len(window) < len(string(runes[:end]))) {
		return lead, true
	}
	return prefix + window, true
}
