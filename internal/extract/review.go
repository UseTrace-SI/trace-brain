package extract

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// These forms produce tentative comparisons for the local review. They
// never participate in Rules, persistence, extraction or invalidation.
var reviewForm = regexp.MustCompile(`(?i)^(?:our (.+?) is (?:now )?(.+)|(.+?) (?:(?:has|have) )?(?:moved|switched|migrated|transitioned) to (.+)|(?:please )?replace (.+?) with (.+?) for (.+))$`)
var reviewQualifier = regexp.MustCompile(`(?i)\b(?:no|not|never|proposal|proposed|example|hypothetical|either|pending|instead|or)\b`)
var reviewName = regexp.MustCompile(`^[\w+#.@-]+(?: [\w+#.@-]+){0,2}$`)
var reviewRole = regexp.MustCompile(`^[a-z][\w-]*(?: [a-z][\w-]*){0,3}$`)

// ReviewChoice accepts a single explicit choice or a role-specific request
// to replace a particular tool. The caller must match a request to that
// exact earlier value and must never use it as a subsequent baseline.
func ReviewChoice(text string, qualified bool) (Claim, string) {
	if len(text) > MaxQuoteBytes || !utf8.ValidString(text) || strings.Contains(text, "?") {
		return Claim{}, ""
	}
	parts := sentences(text, false)
	if len(parts) == 0 || (len(parts) > 1 && !qualified) {
		return Claim{}, ""
	}
	quote := parts[0]
	m := reviewForm.FindStringSubmatch(strings.TrimRight(strings.Join(strings.Fields(quote), " "), ".!;"))
	if m == nil || hedged(text, len(text)) || reviewQualifier.MatchString(text) {
		return Claim{}, ""
	}
	var role, tool, from string
	switch {
	case m[1] != "":
		role, tool = m[1], m[2]
	case m[3] != "":
		role, tool = m[3], m[4]
	default:
		role, tool, from = m[7], m[6], reviewTool(m[5])
		if from == "" {
			return Claim{}, ""
		}
	}
	role = strings.ToLower(role)
	role = strings.TrimSuffix(role, " provider")
	if !reviewRole.MatchString(role) || roleName(role) != role {
		return Claim{}, ""
	}
	for _, word := range strings.Fields(role) {
		if stopwords[word] || pronouns[word] || determiners[word] {
			return Claim{}, ""
		}
	}
	// Normalize the tool and activity forms without collapsing distinct
	// subjects such as "code formatting" and "document formatting".
	prefix, last := "", role
	if i := strings.LastIndexByte(role, ' '); i >= 0 {
		prefix, last = role[:i+1], role[i+1:]
	}
	switch last {
	case "formatter":
		role = prefix + "formatting"
	case "linter":
		role = prefix + "linting"
	}
	tool = reviewTool(tool)
	if tool == "" || tool == role || tool == from {
		return Claim{}, ""
	}
	return Claim{Subject: role, Predicate: Uses, Object: tool, Exclusive: true, Quote: quote}, from
}

// "Moved to" may introduce a file, day or common state. Require a name,
// including a name quoted as code, and consume the entire right-hand side.
func reviewTool(raw string) string {
	name, quoted := strings.CutPrefix(raw, "`")
	if quoted {
		var ok bool
		name, ok = strings.CutSuffix(name, "`")
		if !ok {
			return ""
		}
	}
	if !reviewName.MatchString(name) || filePath(name) != "" || (!quoted && !toolLike(name)) {
		return ""
	}
	lower := strings.ToLower(name)
	for _, part := range strings.Fields(lower) {
		if !validValue(part) {
			return ""
		}
		switch part {
		case "monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday", "today", "tomorrow", "yesterday", "offline", "online", "unknown", "none", "tbd", "pending", "production", "staging":
			return ""
		}
	}
	return lower
}
