package store

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/UseTrace-SI/trace-brain/internal/extract"
	"github.com/UseTrace-SI/trace-brain/internal/redact"
)

// PreviewOptions selects one exact scope. Since is an inclusive lower bound
// on the time we learned either side, not on the age of its counterpart.
type PreviewOptions struct {
	Scope, SourceDB string
	Since, Now      int64
	Limit, Offset   int
}

// ReviewEvidence deliberately omits the source file, session, full transcript
// and internal ranking inputs. A quote can support a claim without proving it.
type ReviewEvidence struct {
	MemoryID   string `json:"memory_id"`
	FactID     string `json:"fact_id,omitempty"`
	Origin     string `json:"origin"`
	Subject    string `json:"subject,omitempty"`
	Predicate  string `json:"predicate,omitempty"`
	Object     string `json:"object,omitempty"`
	ValidFrom  int64  `json:"valid_from"`
	RecordedAt int64  `json:"recorded_at"`
	Quote      string `json:"quote"`
	Requested  bool   `json:"requested,omitempty"`
	Clipped    bool   `json:"clipped,omitempty"`
	Caution    bool   `json:"caution,omitempty"`
}

type ReviewPair struct {
	Kind    string         `json:"kind"`
	Reason  string         `json:"reason"`
	Earlier ReviewEvidence `json:"earlier"`
	Later   ReviewEvidence `json:"later"`
}

type ConsolidationPreview struct {
	Protocol       int          `json:"protocol"`
	Scope          string       `json:"scope"`
	AsOf           int64        `json:"as_of"`
	Since          int64        `json:"since"`
	Items          []ReviewPair `json:"items"`
	Total          int          `json:"total"`
	Offset         int          `json:"offset"`
	More           bool         `json:"more"`
	Truncated      bool         `json:"truncated"`
	StaleOmitted   int          `json:"stale_omitted"`
	Notes          int          `json:"notes"`
	Facts          int          `json:"facts"`
	LocalOnly      bool         `json:"local_only"`
	ReadOnly       bool         `json:"read_only"`
	SourceVerified bool         `json:"source_verified"`
}

const (
	previewRows        = 10000
	previewBytes       = 8 << 20
	previewComparisons = 100000
	previewQuote       = 400
)

type reviewClaim struct {
	openClaim
	evidence    ReviewEvidence
	conditional bool
	closedAt    sql.NullInt64
	localAt     int64  // timestamp of the actual local note supporting an extracted claim
	priorTool   string // a named predecessor must match the latest decision
	ruleSource  bool   // only deterministic rule evidence can support a role-specific reading
}

type previewScan struct {
	opts        PreviewOptions
	out         ConsolidationPreview
	claims      []reviewClaim
	comparisons int
}

// PreviewConsolidation is separate from ScanConsolidation. It opens a single
// snapshot and never creates a queue entry, marks a memory read or migrates.
func PreviewConsolidation(ctx context.Context, db *sql.DB, opts PreviewOptions) (ConsolidationPreview, error) {
	var empty ConsolidationPreview
	if opts.Limit < 1 || opts.Limit > MaxConsolidationList || opts.Offset < 0 ||
		opts.Since < 0 || opts.Now < opts.Since {
		return empty, fmt.Errorf("invalid review time, offset or limit")
	}
	scope, err := factText(opts.Scope, 1024)
	if err != nil || scope != strings.TrimSpace(opts.Scope) {
		return empty, ErrInvalidFactField
	}
	opts.Scope = scope
	s := previewScan{opts: opts, out: ConsolidationPreview{Protocol: 1, Scope: scope, AsOf: opts.Now,
		Since: opts.Since, Offset: opts.Offset, Items: []ReviewPair{}, LocalOnly: true, ReadOnly: true}}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	schema, installed, err := readClaimSchema(ctx, tx)
	if err != nil {
		return empty, err
	}
	times, err := searchTimes(ctx, tx)
	if err != nil {
		return empty, err
	}
	learned := "m.created_at"
	if times.updated {
		learned = "max(m.created_at,coalesce(m.updated_at,0))"
	}
	// A repeat run with no new anchors never fetches old evidence bodies.
	// Otherwise older rows remain eligible to explain a recent decision.
	if opts.Since > 0 {
		test := "EXISTS(SELECT 1 FROM memories m WHERE m.scope=@scope AND m.source IN ('manual','mcp') AND " + learned + " BETWEEN @start AND @end)"
		if installed {
			test += " OR EXISTS(SELECT 1 FROM facts f WHERE f.scope=@scope AND f.recorded_at BETWEEN @start AND @end)"
		}
		var changed bool
		if err := tx.QueryRowContext(ctx, "SELECT "+test, sql.Named("scope", scope), sql.Named("start", opts.Since), sql.Named("end", opts.Now)).Scan(&changed); err != nil {
			return empty, err
		}
		if !changed {
			return s.out, nil
		}
	}
	if installed {
		if err := s.loadFacts(ctx, tx, schema); err != nil {
			return empty, err
		}
	}
	if err := s.loadNotes(ctx, tx, installed, learned); err != nil {
		return empty, err
	}
	if err := s.compare(ctx); err != nil {
		return empty, err
	}

	// Stable newest-first pages even when an entire import shares a timestamp.
	items := distinctTransitions(s.out.Items)
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		at, bt := max(a.Earlier.RecordedAt, a.Later.RecordedAt), max(b.Earlier.RecordedAt, b.Later.RecordedAt)
		if at != bt {
			return at > bt
		}
		if a.Later.MemoryID != b.Later.MemoryID {
			return a.Later.MemoryID < b.Later.MemoryID
		}
		return a.Later.FactID < b.Later.FactID
	})
	s.out.Total = len(items)
	start := min(opts.Offset, len(items))
	end := min(start+opts.Limit, len(items))
	s.out.Items = items[start:end]
	s.out.More = end < len(items)
	return s.out, nil
}

// A single switch can produce both "uses Vitest" and "stopped using
// Jest". Prefer the replacement when both explain the very same change.
// Match by evidence, role, old value and effective dates so unrelated
// decisions in either note survive. Extraction IDs can sort in any order.
func distinctTransitions(items []ReviewPair) []ReviewPair {
	type transition struct {
		before, after, subject, predicate, value string
		start, end                               int64
	}
	key := func(a, b ReviewEvidence) transition {
		return transition{a.MemoryID, b.MemoryID, a.Subject, a.Predicate, a.Object, a.ValidFrom, b.ValidFrom}
	}
	replaced := make(map[transition]bool)
	for i := range items {
		a, b := items[i].Earlier, items[i].Later
		if a.Predicate == b.Predicate && a.Object != b.Object {
			replaced[key(a, b)] = true
		}
	}
	out := items[:0]
	for i := range items {
		a, b := items[i].Earlier, items[i].Later
		if a.Predicate != b.Predicate && a.Object == b.Object && replaced[key(a, b)] {
			continue
		}
		out = append(out, items[i])
	}
	return out
}

// An exception marker lowers confidence. It never upgrades a claim to a
// conflict. Ordinary non-exclusive values, distinct subjects and distinct
// scopes remain independent.
var conditionalEvidence = regexp.MustCompile(`(?i)\b(?:except|unless|only|legacy|fallback|otherwise|temporar(?:y|ily)|` +
	`if|when|provided that|as long as|in (?:dev|development|staging|production|tests?|ci)|` +
	`on (?:windows|linux|macos|darwin)|exclusively|(?:limited|restricted|confined) to|just (?:for|in|on|during|until))\b`)

// A fronted qualifier can limit the decision to a particular environment,
// customer or period. Require a clause boundary and keep it in one sentence.
// An ordinary purpose such as "We use X for builds" has no such clause.
var scopedClause = regexp.MustCompile(`(?i)(?:^|[.!?;] +)(?:for|in|on|during|within|outside|under) [^,.!?;]{1,96}, +(?:we|the team|our team|this project|the project)\b`)

func cleanReviewText(text string) string {
	text = redact.SanitizeHiddenControls((redact.Redactor{}).Text(text))
	return strings.Join(strings.FieldsFunc(text, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }), " ")
}

// Redact the complete evidence before taking an excerpt. For an imported
// claim the only input permitted here is its checked sentence.
func reviewEvidence(e ReviewEvidence, content string) (ReviewEvidence, bool) {
	e.Caution = len(redact.DetectInjection(content)) > 0
	clean := cleanReviewText(content)
	e.Quote, e.Clipped = EvidenceSnippet(clean, DisplayTerms(e.Object+" "+e.Subject), previewQuote)
	return e, conditionalEvidence.MatchString(clean) || scopedClause.MatchString(clean)
}

func (s *previewScan) loadFacts(ctx context.Context, tx *sql.Tx, schema claimSchema) error {
	// Join on the evidence's scope as well. A moved note is no longer proof
	// in its previous scope. Only exact, source-scoped extraction quotes from
	// imports are eligible. Manual assertions on a transcript do not expose it.
	allowed := "(m.scope=f.scope AND m.source IN ('manual','mcp'))"
	args := []any{sql.Named("scope", s.opts.Scope), sql.Named("known", s.opts.Now)}
	if s.opts.SourceDB != "" && schema.sources {
		var imports bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='memory_imports')`).Scan(&imports); err != nil {
			return err
		}
		if imports {
			// The importer stores a turn in the "turns" collection, while
			// scanExtractionMemory assigns its facts to "project". Only bridge
			// these scopes for a turn mapped to this exact history and ID.
			allowed += ` OR (s.fact_id IS NOT NULL AND EXISTS(
 SELECT 1 FROM memory_imports i WHERE i.memory_id=m.id AND i.source_db=@source
 AND (m.scope=f.scope OR (f.scope='project' AND m.scope='turns' AND m.source='trace-import'
  AND m.session_id<>'' AND m.turn_id<>'' AND i.source='trace-import'
  AND i.entity_kind='turns' AND i.entity_id=m.turn_id))))`
			args = append(args, sql.Named("source", s.opts.SourceDB))
		}
	}
	where := `f.scope=@scope AND f.valid_from<=@known AND f.recorded_at<=@known
 AND (f.valid_to IS NULL OR f.valid_to>@known) AND (f.retracted_at IS NULL OR f.retracted_at>@known) AND (` + allowed + ")"
	rows, err := tx.QueryContext(ctx, claimSelect(schema, where)+" ORDER BY recorded_at DESC,id LIMIT 10001", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	size := 0
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		row, err := scanClaim(rows)
		if err != nil {
			return err
		}
		size += len(row.content.String) + len(row.captured.String) + len(row.fact.Quote)
		if size > previewBytes || s.out.Facts >= previewRows {
			s.out.Truncated = true
			break
		}
		s.out.Facts++
		row.evaluate(s.opts.Now)
		f := row.fact
		content := row.content.String
		if f.Origin == OriginExtracted {
			content = f.Quote
		}
		if f.EvidenceStale || f.RecordedAt < 0 || f.ValidFrom < 0 || content == "" || !utf8.ValidString(content) || len(content) > 65536 ||
			!factIDPattern.MatchString(f.ID) || f.EvidenceID == "" || len(f.EvidenceID) > 1024 ||
			len(f.Subject) > 256 || len(f.Predicate) > 64 || len(f.Object) > 1024 {
			s.out.StaleOmitted++
			continue
		}
		// Older rules treated a request with "instead of" as an accomplished
		// change. A read-only preview cannot repair its history. Exclude
		// that automatic claim until normal rules extraction reconciles it.
		if f.Extractor == ExtractorRules && f.Predicate == extract.Uses && extract.ReplacementRequest(content) {
			continue
		}
		e, conditional := reviewEvidence(ReviewEvidence{MemoryID: cleanReviewText(f.EvidenceID), FactID: f.ID, Origin: f.Origin,
			Subject: cleanReviewText(f.Subject), Predicate: cleanReviewText(f.Predicate), Object: cleanReviewText(f.Object), ValidFrom: f.ValidFrom, RecordedAt: f.RecordedAt}, content)
		c := openClaim{id: f.ID, scope: f.Scope, subject: f.Subject, predicate: f.Predicate, object: f.Object,
			validFrom: f.ValidFrom, recorded: f.RecordedAt, exclusive: f.Exclusive, extracted: f.Origin == OriginExtracted}
		s.claims = append(s.claims, reviewClaim{openClaim: c, evidence: e, conditional: conditional, closedAt: row.closedAt, ruleSource: f.Extractor == ExtractorRules})
	}
	return rows.Err()
}

// Read plain user notes as well as indexed assertions. Running the offline
// rules in memory means a first review needs neither a model nor an index
// refresh. A note with no claims after deterministic extraction can still
// supply a review-only phrasing. Never revive persisted or withdrawn claims.
func (s *previewScan) loadNotes(ctx context.Context, tx *sql.Tx, installed bool, at string) error {
	linked := make(map[string][]int)
	for i, c := range s.claims {
		if c.extracted {
			linked[c.evidence.MemoryID] = append(linked[c.evidence.MemoryID], i)
		}
	}
	known := "0"
	if installed {
		known = "EXISTS(SELECT 1 FROM facts f WHERE f.evidence_id=m.id)"
	}
	var state bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='fact_extraction_state')`).Scan(&state); err != nil {
		return err
	}
	checked := "NULL"
	var args []any
	if state {
		known += ` OR EXISTS(SELECT 1 FROM fact_extraction_state x WHERE x.memory_id=m.id
 AND (x.extractor<>? OR x.version<>? OR x.claims<>0 OR x.extracted_at NOT BETWEEN 0 AND ?))`
		checked = "(SELECT x.content_hash FROM fact_extraction_state x WHERE x.memory_id=m.id AND x.extractor=?)"
		args = append(args, ExtractorRules, extract.RulesVersion, s.opts.Now, ExtractorRules)
	}
	args = append(args, s.opts.Scope, s.opts.Now)
	rows, err := tx.QueryContext(ctx, `SELECT m.id,substr(m.content,1,65537),`+at+` AS learned,`+known+","+checked+` FROM memories m
 WHERE m.source IN ('manual','mcp') AND m.scope=? AND `+at+`<=? ORDER BY learned DESC,m.id DESC LIMIT 10001`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	notes := make(map[string]ReviewEvidence)
	size := 0
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var id, content string
		var learned int64
		var claimed bool
		var checkedHash sql.NullString
		if err := rows.Scan(&id, &content, &learned, &claimed, &checkedHash); err != nil {
			return err
		}
		size += len(content) + len(id)
		if size > previewBytes || s.out.Notes >= previewRows {
			s.out.Truncated = true
			break
		}
		s.out.Notes++
		if id == "" || len(id) > 1024 || len(content) > 65536 || !utf8.ValidString(content) || learned < 0 {
			s.out.Truncated = true
			continue
		}
		content = (redact.Redactor{}).Text(content)
		key := normalizeForDedup(content)
		if key == "" {
			continue
		}
		note, conditional := reviewEvidence(ReviewEvidence{MemoryID: cleanReviewText(id), Origin: "note", ValidFrom: learned, RecordedAt: learned}, content)
		if next, ok := notes[key]; ok && next.RecordedAt >= s.opts.Since {
			s.add("duplicate", "These notes match after normalizing case, spacing and redaction markers. Check the original context before merging.", note, next)
		}
		notes[key] = note
		choice, priorTool, leadingRole := extract.RoleChoice(content, conditional)
		var derived []extract.Claim
		requested := false
		var linkedChoice bool
		if claimed {
			// The matched sentence can omit an exception in the next one.
			// Only use context from this local note. Imported transcript
			// bodies are never read by the local note query.
			for _, i := range linked[id] {
				c := &s.claims[i]
				c.localAt = learned
				if choice.Subject != "" && c.ruleSource && c.subject == extract.ProjectSubject &&
					c.predicate == extract.Uses && c.object == choice.Object && c.evidence.Quote == cleanReviewText(choice.Quote) {
					linkedChoice = true
				}
				c.evidence.Caution = c.evidence.Caution || note.Caution
				if conditional {
					c.conditional = true
					if !note.Clipped {
						c.evidence.Quote = note.Quote
					} else {
						c.evidence.Clipped = true
					}
				}
			}
			if !linkedChoice {
				continue
			}
		} else {
			derived = extract.Rules(extract.Input{Text: content})
			if checkedHash.Valid && (checkedHash.String != extractionHash(content) || len(derived) > 0) {
				continue // stale evidence or an extraction that deliberately stored no claims
			}
		}
		if choice.Subject != "" {
			// Compare the specific role without writing a new fact or
			// treating that role alone as an environmental exception.
			if leadingRole {
				clean := cleanReviewText(content)
				conditional = conditionalEvidence.MatchString(clean) || len(scopedClause.FindAllStringIndex(clean, 2)) > 1
			}
			derived = []extract.Claim{choice}
		} else if len(derived) == 0 {
			candidate, from := extract.ReviewChoice(content, conditional)
			if candidate.Subject == "" {
				continue
			}
			derived, priorTool, requested = []extract.Claim{candidate}, from, from != ""
		}
		candidates, _ := normalizeClaims(s.opts.Scope, content, derived)
		for _, candidate := range candidates {
			if len(s.claims) >= 2*previewRows {
				s.out.Truncated = true
				break
			}
			e := note
			e.Origin = "suggested"
			e.Requested = requested
			e.Subject, e.Predicate, e.Object = cleanReviewText(candidate.Subject), candidate.Predicate, cleanReviewText(candidate.Object)
			// Long notes show the matched sentence rather than an unrelated
			// prefix. The flag keeps omitted qualifications visible to users.
			if note.Clipped {
				e.Quote = cleanReviewText(candidate.Quote)
			}
			c := openClaim{id: id, scope: s.opts.Scope, subject: candidate.Subject, predicate: candidate.Predicate, object: candidate.Object,
				validFrom: learned, recorded: learned, exclusive: extract.Exclusive(candidate.Subject, candidate.Predicate)}
			s.claims = append(s.claims, reviewClaim{openClaim: c, evidence: e, conditional: conditional, priorTool: priorTool})
		}
	}
	return rows.Err()
}

func (s *previewScan) add(kind, reason string, a, b ReviewEvidence) {
	if a.MemoryID == b.MemoryID {
		return
	}
	if a.Caution || b.Caution {
		kind, reason = "uncertain", "An excerpt contains possible instructions or hidden characters. Inspect the source and keep both versions."
	}
	s.out.Items = append(s.out.Items, ReviewPair{Kind: kind, Reason: reason, Earlier: a, Later: b})
}

func (s *previewScan) describe(a, b reviewClaim) {
	kind, reason := "conflict", "These statements assign different values to one role. Check which one still applies."
	if a.predicate != b.predicate {
		reason = "These statements disagree about the same value. Check which one still applies."
	}
	switch {
	case a.conditional || b.conditional:
		kind, reason = "exception", "A qualification may limit where one decision applies. Keep both until you check the exception."
	case a.validFrom == b.validFrom:
		kind, reason = "uncertain", "Both decisions start at the same time. Their order is unknown."
	case a.recorded > b.recorded && !(a.extracted && a.localAt > 0 && a.localAt < b.recorded && b.evidence.Origin == "suggested"):
		kind, reason = "uncertain", "The earlier decision was recorded later. Check the effective dates before deciding."
	case b.evidence.Requested:
		kind, reason = "change", "The later note requests a replacement. Check whether the team made this change."
	case a.recorded > b.recorded:
		kind, reason = "change", "Brain extracted the older note after the newer note was written. Check whether the suggested change took effect."
	case a.closedAt.Valid && b.evidence.FactID != "":
		kind, reason = "changed", "Brain already treats the earlier claim as historical. Both sources are available for review."
	case a.evidence.Origin == "suggested" || b.evidence.Origin == "suggested":
		kind, reason = "change", "These notes suggest a change in decision. The local rules found different answers in the same scope."
	}
	s.add(kind, reason, a.evidence, b.evidence)
}

func (s *previewScan) compare(ctx context.Context) error {
	sort.SliceStable(s.claims, func(i, j int) bool { return claimPrecedes(s.claims[i].openClaim, s.claims[j].openClaim) })
	// Reuse consolidation's predicate families and exclusivity rules. Keep
	// the nearest different decision, skipping older repetitions. A bounded
	// comparison budget protects against a pathological single hot subject.
	type group struct{ subject, family, value string }
	changed := make(map[group]bool)
	exclusive := make(map[group]bool)
	for _, c := range s.claims {
		key := group{subject: c.subject, family: canonicalPredicateFamily(c.predicate)}
		if c.recorded >= s.opts.Since {
			changed[key] = true
		}
		if c.exclusive {
			exclusive[key] = true
		}
	}
	prior := make(map[group][]reviewClaim)
	for _, b := range s.claims {
		if err := ctx.Err(); err != nil {
			return err
		}
		key := group{subject: b.subject, family: canonicalPredicateFamily(b.predicate)}
		if !changed[key] {
			continue
		}
		// Multiple dependencies can all be valid. Without an exclusive
		// claim, only the negation of the exact value can disagree.
		if !exclusive[key] {
			if extract.Negation(b.predicate) == "" {
				continue
			}
			key.value = b.object
		}
		history := prior[key]
		for i := len(history) - 1; i >= 0; i-- {
			s.comparisons++
			if s.comparisons > previewComparisons {
				s.out.Truncated = true
				return nil
			}
			a := history[i]
			if b.priorTool != "" && (a.predicate != extract.Uses || a.object != b.priorTool) {
				break // the note names a different previous choice
			}
			if a.predicate == b.predicate && a.object == b.object {
				break
			}
			if a.evidence.MemoryID == b.evidence.MemoryID || (a.closedAt.Valid && a.closedAt.Int64 != b.validFrom) ||
				!contradictsClaim(a.openClaim, b.openClaim) {
				continue
			}
			if max(a.recorded, b.recorded) >= s.opts.Since {
				s.describe(a, b)
			}
			break
		}
		if !b.evidence.Requested {
			prior[key] = append(history, b)
		}
	}
	return nil
}
