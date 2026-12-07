package extract

import "testing"

func claim(subject, predicate, object, quote string, exclusive bool) Claim {
	return Claim{Subject: subject, Predicate: predicate, Object: object, Quote: quote, Exclusive: exclusive}
}

func TestLessonsCoalescesRestatementsAndKeepsLatestQuote(t *testing.T) {
	lessons := Lessons([]Claim{
		claim("tests", Uses, "vitest", "We use Vitest for tests.", true),
		claim("tests", Uses, "vitest", "Tests use Vitest.", true),
	})
	if len(lessons) != 1 || lessons[0].Claim.Quote != "Tests use Vitest." || len(lessons[0].Occurrences) != 2 {
		t.Fatalf("lessons: %+v", lessons)
	}
}

func TestLessonsKeepsOnlyTheLastExclusiveValue(t *testing.T) {
	lessons := Lessons([]Claim{
		claim("storage", Uses, "sqlite", "We use SQLite for storage.", true),
		claim("storage", Uses, "postgres", "We use Postgres for storage.", true),
	})
	if len(lessons) != 1 || lessons[0].Claim.Object != "postgres" {
		t.Fatalf("lessons: %+v", lessons)
	}
}

func TestLessonsResolvesNegationPairsInBothDirections(t *testing.T) {
	for _, claims := range [][]Claim{
		{claim("storage", Uses, "sqlite", "We use SQLite.", true), claim("storage", StoppedUsing, "sqlite", "We no longer use SQLite.", true)},
		{claim("storage", StoppedUsing, "sqlite", "We no longer use SQLite.", true), claim("storage", Uses, "sqlite", "We use SQLite again.", true)},
	} {
		lessons := Lessons(claims)
		if len(lessons) != 1 || lessons[0].Claim.Predicate != claims[1].Predicate {
			t.Fatalf("lessons for %+v: %+v", claims, lessons)
		}
	}
}

func TestLessonsAllowsUnrelatedNonExclusiveClaims(t *testing.T) {
	lessons := Lessons([]Claim{
		claim("project", DependsOn, "cobra", "Added cobra.", false),
		claim("project", DependsOn, "sqlite", "Added sqlite.", false),
	})
	if len(lessons) != 2 {
		t.Fatalf("lessons: %+v", lessons)
	}
}

func TestLessonsLetsALaterRestatementWinAgain(t *testing.T) {
	lessons := Lessons([]Claim{
		claim("storage", Uses, "sqlite", "We use SQLite first.", true),
		claim("storage", Uses, "postgres", "We moved to Postgres.", true),
		claim("storage", Uses, "sqlite", "Back to SQLite.", true),
	})
	if len(lessons) != 1 || lessons[0].Claim.Object != "sqlite" || lessons[0].Claim.Quote != "Back to SQLite." {
		t.Fatalf("lessons: %+v", lessons)
	}
}
