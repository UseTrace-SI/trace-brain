package extract

import (
	"strings"
	"testing"
)

func TestReviewChoiceIsBoundedAndSeparateFromStoredRules(t *testing.T) {
	for _, tc := range []struct{ text, subject, tool, from string }{
		{"Our CI provider is now Buildkite.", "ci", "buildkite", ""},
		{"Linting has moved to `eslint`.", "linting", "eslint", ""},
		{"Please replace Black with Ruff for code formatting.", "code formatting", "ruff", "black"},
	} {
		choice, prior := ReviewChoice(tc.text, false)
		if choice.Subject != tc.subject || choice.Predicate != Uses || !choice.Exclusive ||
			choice.Object != tc.tool || choice.Quote != tc.text || prior != tc.from {
			t.Errorf("%q yielded %+v, prior %q", tc.text, choice, prior)
		}
		if got := Rules(Input{Text: tc.text}); len(got) != 0 {
			t.Errorf("review-only text produced stored claims %+v", got)
		}
	}
	for _, text := range []string{
		"Our formatter is Black or Ruff.", "Our formatter is now `foo.", "Our CI provider is now Atlas?",
		"Scheduling has moved to Monday.", "Linting moved to config/eslint.js.", "It moved to GitHub.",
		"Replace Black with black for code formatting.", "Our formatter is Black. We may switch soon.",
		"Our formatter is Black." + strings.Repeat(" ", MaxQuoteBytes), "Our formatter is Black.\xff",
	} {
		if got, from := ReviewChoice(text, false); got != (Claim{}) || from != "" {
			t.Errorf("unexpected review %q: %+v, prior %q", text, got, from)
		}
	}
}
