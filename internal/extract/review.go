package extract

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// These forms produce tentative comparisons for the local review. They
// never participate in Rules, persistence, extraction or invalidation.
var reviewForm = regexp.MustCompile(`(?i)^(?:our (.+?) is (?:now )?(.+)|(.+?) (?:(?:has|have) )?(?:moved|switched|migrated|transitioned) to (.+)|(?:please )?replace (.+?) with (.+?) for (.+))$`)
var reviewSwitch = regexp.MustCompile(`(?i)^(?:please )?(?:switch|move|migrate|transition) from (.+?) to (.+?) for (.+)$`)
var reviewInstead = regexp.MustCompile(`(?i)^(?:please )?use (.+?) (?:instead of|rather than) (.+?) for (.+)$`)
var replacementRequest = regexp.MustCompile(`(?i)^(?:please\s+)?use\s+.+?\s+(?:instead\s+of|rather\s+than)\s+`)
var reviewActivity = regexp.MustCompile(`(?i)^(.+?) (?:(?:has|have) )?(?:moved|switched|migrated|transitioned) from (.+?) to (.+)$`)
var reviewUses = regexp.MustCompile(`(?i)^(.+?) now uses (.+)$`)
var reviewLeadingRole = regexp.MustCompile(`(?i)^for (.+?), we (?:now use (.+)|(?:switched|moved|migrated|transitioned) from (.+?) to (.+))$`)
var reviewQualifier = regexp.MustCompile(`(?i)\b(?:no|not|never|proposal|proposed|example|hypothetical|either|pending|instead|or)\b`)
var reviewName = regexp.MustCompile(`^[\w+#.@-]+(?: [\w+#.@-]+){0,2}$`)
var reviewRole = regexp.MustCompile(`^[a-z][\w-]*(?: [a-z][\w-]*){0,3}$`)

// ReplacementRequest recognizes a comparison embedded in a "Use" directive.
// The old extractor could store the first tool unconditionally.
func ReplacementRequest(text string) bool {
	return replacementRequest.MatchString(strings.TrimSpace(text))
}

func reviewSentence(text string, qualified bool) (string, string) {
	if len(text) > MaxQuoteBytes || !utf8.ValidString(text) || strings.Contains(text, "?") || hedged(text, len(text)) {
		return "", ""
	}
	parts := sentences(text, false)
	if len(parts) == 0 || (len(parts) > 1 && !qualified) {
		return "", ""
	}
	return parts[0], strings.TrimRight(strings.Join(strings.Fields(parts[0]), " "), ".!;")
}

// ReviewChoice accepts a single explicit choice or a role-specific request.
// A request must name the exact earlier value and never becomes a baseline.
func ReviewChoice(text string, qualified bool) (Claim, string) {
	quote, sentence := reviewSentence(text, qualified)
	if m := reviewInstead.FindStringSubmatch(sentence); m != nil {
		// Only the connector in this complete, recognized form is allowed.
		tail, exact := strings.CutPrefix(strings.TrimSpace(text), quote)
		if !exact || reviewQualifier.MatchString(m[1]+" "+m[2]+" "+m[3]) || reviewQualifier.MatchString(tail) {
			return Claim{}, ""
		}
		return reviewUse(quote, m[3], m[1], m[2], true)
	}
	if sentence == "" || reviewQualifier.MatchString(text) {
		return Claim{}, ""
	}
	if m := reviewSwitch.FindStringSubmatch(sentence); m != nil {
		return reviewUse(quote, m[3], m[2], m[1], true)
	}
	m := reviewForm.FindStringSubmatch(sentence)
	switch {
	case m == nil:
		return Claim{}, ""
	case m[1] != "":
		return reviewUse(quote, m[1], m[2], "", false)
	case m[3] != "":
		return reviewUse(quote, m[3], m[4], "", false)
	default:
		return reviewUse(quote, m[7], m[6], m[5], true)
	}
}

// RoleChoice adds a more specific reading to an otherwise project-wide
// decision. It is only for review, and never writes or closes a claim.
// The last flag marks a leading role phrase ("For testing, we now use …").
func RoleChoice(text string, qualified bool) (Claim, string, bool) {
	quote, sentence := reviewSentence(text, qualified)
	if sentence == "" || reviewQualifier.MatchString(text) {
		return Claim{}, "", false
	}
	if m := reviewLeadingRole.FindStringSubmatch(sentence); m != nil {
		tool := m[2]
		if tool == "" {
			tool = m[4]
		}
		choice, prior := reviewUse(quote, m[1], tool, m[3], true)
		return choice, prior, true
	}
	if m := reviewActivity.FindStringSubmatch(sentence); m != nil {
		choice, prior := reviewUse(quote, m[1], m[3], m[2], true)
		return choice, prior, false
	}
	if m := reviewUses.FindStringSubmatch(sentence); m != nil {
		choice, prior := reviewUse(quote, m[1], m[2], "", true)
		return choice, prior, false
	}
	return Claim{}, "", false
}

func reviewUse(quote, role, tool, previous string, allowLowercase bool) (Claim, string) {
	var from string
	if previous != "" {
		from = reviewTool(previous, allowLowercase)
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
	tool = reviewTool(tool, allowLowercase)
	if tool == "" || tool == role || tool == from {
		return Claim{}, ""
	}
	return Claim{Subject: role, Predicate: Uses, Object: tool, Exclusive: true, Quote: quote}, from
}

// "Moved to" may introduce a file, day or common state. Require a name,
// including a name quoted as code, and consume the entire right-hand side.
// An explicit use or replacement can also name a lowercase tool in one word.
func reviewTool(raw string, allowLowercase bool) string {
	name, quoted := strings.CutPrefix(raw, "`")
	if quoted {
		var ok bool
		name, ok = strings.CutSuffix(name, "`")
		if !ok {
			return ""
		}
	}
	single := allowLowercase && !strings.Contains(name, " ")
	if !reviewName.MatchString(name) || filePath(name) != "" || (!quoted && !toolLike(name) && !single) {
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
