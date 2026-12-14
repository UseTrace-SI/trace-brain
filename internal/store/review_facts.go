package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"slices"
	"strings"

	"github.com/UseTrace-SI/trace-brain/internal/redact"
	"modernc.org/sqlite"
)

const MaxReviewFacts = 8

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("trace_review_word_rank", 2, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		text, textOK := args[0].(string)
		query, queryOK := args[1].(string)
		if !textOK || !queryOK || query == "" {
			return int64(0), nil
		}
		// Match the word boundaries used by QueryTerms, including identifiers
		// and non-ASCII text. One whole word beats every possible partial match.
		text = strings.ToLower(text)
		words := strings.FieldsFunc(text, isWordSeparator)
		var rank int64
		for term := range strings.FieldsSeq(query) {
			if slices.Contains(words, term) {
				rank += maxQueryTerms + 1
			} else if strings.Contains(text, term) {
				rank++
			}
		}
		return rank, nil
	})
}

// ReviewFact identifies an explicit local assertion. The captured evidence is
// checked during selection, and its body stays in the local database.
type ReviewFact struct {
	ID         string `json:"id"`
	Subject    string `json:"subject"`
	Predicate  string `json:"predicate"`
	Object     string `json:"object"`
	RecordedAt int64  `json:"recorded_at"`
}

func ReviewFacts(ctx context.Context, db queryer, words []string, knownAt, validAt int64, sourceDB string) ([]ReviewFact, bool, error) {
	if len(words) == 0 || len(words) > maxQueryTerms || knownAt < 0 || validAt < 0 {
		return nil, false, fmt.Errorf("review facts require a query word and nonnegative validity and recorded times")
	}
	facts := []ReviewFact{}
	schema, installed, err := readClaimSchema(ctx, db)
	if err != nil || !installed || !schema.captures {
		return facts, false, err
	}
	args := []any{sql.Named("known", knownAt), sql.Named("valid", validAt), sql.Named("words", strings.ToLower(strings.Join(words, " ")))}
	evidence := "(m.scope='project' AND m.source='manual')"
	if sourceDB != "" {
		var imports bool
		if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='memory_imports')").Scan(&imports); err != nil {
			return nil, false, err
		}
		if imports {
			evidence += ` OR (m.source='trace-import' AND EXISTS(SELECT 1 FROM memory_imports i
				WHERE i.memory_id=m.id AND i.source_db=@source AND i.source='trace-import' AND i.entity_kind='turns'))`
			args = append(args, sql.Named("source", sourceDB))
		}
	}
	origin := ""
	if schema.sources {
		origin = " AND NOT EXISTS(SELECT 1 FROM fact_sources s WHERE s.fact_id=f.id)"
	}
	const candidateLimit = 200
	args = append(args, sql.Named("limit", candidateLimit+1))
	rows, err := db.QueryContext(ctx, `WITH candidates AS (
		SELECT f.id,substr(f.subject,1,257) AS subject,substr(f.predicate,1,65) AS predicate,substr(f.object,1,1025) AS object,
		f.recorded_at,f.evidence_hash AS hash,trace_review_word_rank(
		CAST(substr(f.subject,1,257)||' '||substr(f.predicate,1,65)||' '||substr(f.object,1,1025) AS TEXT),CAST(@words AS TEXT)) AS rank
		FROM facts f JOIN memories m ON m.id=f.evidence_id JOIN fact_evidence e ON e.fact_id=f.id
		WHERE f.scope='project' AND f.recorded_at<=@known AND f.valid_from<=@valid AND (f.valid_to IS NULL OR f.valid_to>@valid)
		AND (f.retracted_at IS NULL OR f.retracted_at>@known) AND e.captured_at<=@known AND (`+evidence+`)`+origin+`
		AND rank>0 ORDER BY rank DESC,f.recorded_at DESC,f.id LIMIT @limit
		) SELECT c.id,c.subject,c.predicate,c.object,c.recorded_at,c.hash,substr(e.content,1,65537),e.captured_at
		FROM candidates c JOIN fact_evidence e ON e.fact_id=c.id ORDER BY c.rank DESC,c.recorded_at DESC,c.id`, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	bytes := 0
	redactor := redact.Redactor{}
	for i := 0; rows.Next(); i++ {
		if i == candidateLimit {
			return facts, true, nil
		}
		var fact ReviewFact
		var hash, content string
		var capturedAt int64
		if err := rows.Scan(&fact.ID, &fact.Subject, &fact.Predicate, &fact.Object, &fact.RecordedAt, &hash, &content, &capturedAt); err != nil {
			return nil, false, err
		}
		if bytes += len(content); bytes > 8<<20 {
			return facts, true, nil
		}
		if !factIDPattern.MatchString(fact.ID) || !predicatePattern.MatchString(fact.Predicate) || redactor.Text(fact.Predicate) != fact.Predicate || fact.RecordedAt < 0 ||
			!validFactCapture(content, hash, capturedAt, knownAt) {
			continue
		}
		// Reject fields truncated by SQL substr before trimming/redaction.
		if len(fact.Subject) > 256 || len(fact.Object) > 1024 {
			continue
		}
		fact.Subject, err = factText(redactor.Text(fact.Subject), 256)
		if err != nil {
			continue
		}
		fact.Object, err = factText(redactor.Text(fact.Object), 1024)
		if err != nil {
			continue
		}
		if len(facts) == MaxReviewFacts {
			return facts, true, nil
		}
		facts = append(facts, fact)
	}
	return facts, false, rows.Err()
}
