package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type factQueryInput struct {
	Scope        string `json:"scope,omitempty" jsonschema:"exact claim scope (default project)"`
	Subject      string `json:"subject,omitempty" jsonschema:"exact subject filter"`
	Predicate    string `json:"predicate,omitempty" jsonschema:"exact predicate filter, for example uses or depends_on"`
	Object       string `json:"object,omitempty" jsonschema:"exact object filter"`
	At           *int64 `json:"at,omitempty" jsonschema:"validity time in Unix milliseconds (default now)"`
	KnownAt      *int64 `json:"known_at,omitempty" jsonschema:"recorded-knowledge time in Unix milliseconds (default now)"`
	Limit        int    `json:"limit,omitempty" jsonschema:"maximum claims (1–50, default 20)"`
	IncludeStale bool   `json:"include_stale,omitempty" jsonschema:"include claims whose current evidence changed"`
	EvidenceMode string `json:"evidence_mode,omitempty" jsonschema:"current (default) checks today's evidence memory; captured requires the original captured copy"`
}
type factQueryOutput struct {
	Result        store.FactResults `json:"result"`
	At            int64             `json:"at"`
	KnownAt       int64             `json:"known_at"`
	EvidenceCheck string            `json:"evidence_check"`
}

func redactFact(f *store.Fact) {
	f.ID = redactText(f.ID)
	f.Scope = redactText(f.Scope)
	f.Subject = redactText(f.Subject)
	f.Predicate = redactText(f.Predicate)
	f.Object = redactText(f.Object)
	f.EvidenceID = redactText(f.EvidenceID)
	f.Extractor = redactText(f.Extractor)
	f.ExtractorVersion = redactText(f.ExtractorVersion)
	f.Quote = redactText(f.Quote)
	f.EvidenceSource = redactText(f.EvidenceSource)
	f.EvidenceSessionID = redactText(f.EvidenceSessionID)
	f.EvidenceTurnID = redactText(f.EvidenceTurnID)
	if f.SupersededBy != nil {
		f.SupersededBy.FactID = redactText(f.SupersededBy.FactID)
		f.SupersededBy.EvidenceID = redactText(f.SupersededBy.EvidenceID)
	}
}

func (s *Server) facts(ctx context.Context, _ *mcp.CallToolRequest, input factQueryInput) (res *mcp.CallToolResult, out factQueryOutput, err error) {
	ctx, finish := withToolDeadline(ctx, "brain_facts")
	defer func() { err = finish(err) }()
	if input.Limit == 0 {
		input.Limit = 20
	}
	if input.Limit < 1 || input.Limit > 50 {
		return nil, factQueryOutput{}, fmt.Errorf("fact result limit must be 1–50")
	}
	if input.Scope == "" {
		input.Scope = "project"
	}
	now := time.Now().UnixMilli()
	at, known := now, now
	if input.At != nil {
		at = *input.At
	}
	if input.KnownAt != nil {
		known = *input.KnownAt
	}
	result, err := store.QueryFacts(ctx, s.DB, store.FactQuery{Scope: input.Scope, Subject: input.Subject, Predicate: input.Predicate, Object: input.Object, At: at, KnownAt: known, Limit: input.Limit, IncludeStale: input.IncludeStale, EvidenceMode: input.EvidenceMode})
	for i := range result.Facts {
		redactFact(&result.Facts[i])
	}
	return nil, factQueryOutput{Result: result, At: at, KnownAt: known, EvidenceCheck: store.FactEvidenceCheck(result.EvidenceMode)}, err
}

type factEvidenceInput struct {
	ID      string `json:"id" jsonschema:"claim ID"`
	Scope   string `json:"scope,omitempty" jsonschema:"exact claim scope (default project)"`
	KnownAt *int64 `json:"known_at,omitempty" jsonschema:"recorded-knowledge time in Unix milliseconds (default now)"`
}
type factEvidenceOutput struct {
	Evidence         store.FactEvidence `json:"evidence"`
	KnownAt          int64              `json:"known_at"`
	ContentBytes     int                `json:"content_bytes"`
	ContentTruncated bool               `json:"content_truncated"`
}

func (s *Server) factEvidence(ctx context.Context, _ *mcp.CallToolRequest, input factEvidenceInput) (res *mcp.CallToolResult, out factEvidenceOutput, err error) {
	ctx, finish := withToolDeadline(ctx, "brain_fact_evidence")
	defer func() { err = finish(err) }()
	if input.Scope == "" {
		input.Scope = "project"
	}
	known := time.Now().UnixMilli()
	if input.KnownAt != nil {
		known = *input.KnownAt
	}
	evidence, err := store.GetFactEvidence(ctx, s.DB, input.ID, input.Scope, known)
	if err != nil {
		return nil, factEvidenceOutput{}, err
	}
	content, bytes, truncated := store.CapFactEvidenceContent(evidence.Content)
	evidence.Content = content
	return nil, factEvidenceOutput{Evidence: evidence, KnownAt: known, ContentBytes: bytes, ContentTruncated: truncated}, nil
}

type factHistoryInput struct {
	Scope     string `json:"scope,omitempty" jsonschema:"exact claim scope (default project)"`
	Subject   string `json:"subject" jsonschema:"exact subject whose claims to list"`
	Predicate string `json:"predicate,omitempty" jsonschema:"exact predicate filter"`
	KnownAt   *int64 `json:"known_at,omitempty" jsonschema:"recorded-knowledge time in Unix milliseconds (default now)"`
	Limit     int    `json:"limit,omitempty" jsonschema:"maximum claims (1–50, default 20)"`
}
type factHistoryOutput struct {
	Result        store.FactResults `json:"result"`
	KnownAt       int64             `json:"known_at"`
	Scope         string            `json:"scope"`
	EvidenceCheck string            `json:"evidence_check"`
}

// maxFactHistoryBytes bounds the encoded brain_fact_history payload.
const maxFactHistoryBytes = 64 << 10

// factHistory returns every claim about one subject known at known_at,
// including values later superseded, with their effective validity.
func (s *Server) factHistory(ctx context.Context, _ *mcp.CallToolRequest, input factHistoryInput) (res *mcp.CallToolResult, out factHistoryOutput, err error) {
	ctx, finish := withToolDeadline(ctx, "brain_fact_history")
	defer func() { err = finish(err) }()
	if input.Limit == 0 {
		input.Limit = 20
	}
	if input.Limit < 1 || input.Limit > 50 {
		return nil, factHistoryOutput{}, fmt.Errorf("fact history limit must be 1–50")
	}
	if input.Scope == "" {
		input.Scope = "project"
	}
	known := time.Now().UnixMilli()
	if input.KnownAt != nil {
		known = *input.KnownAt
	}
	result, err := store.FactTimeline(ctx, s.DB, store.TimelineQuery{Scope: input.Scope, Subject: input.Subject, Predicate: input.Predicate, KnownAt: known, Limit: input.Limit})
	if err != nil {
		return nil, factHistoryOutput{}, err
	}
	for i := range result.Facts {
		redactFact(&result.Facts[i])
	}
	out = factHistoryOutput{Result: result, KnownAt: known, Scope: redactText(input.Scope), EvidenceCheck: "current_memory_hash_or_quote"}
	for {
		encoded, err := json.Marshal(out)
		if err != nil {
			return nil, factHistoryOutput{}, err
		}
		if len(encoded) <= maxFactHistoryBytes || len(out.Result.Facts) == 0 {
			return nil, out, nil
		}
		out.Result.Facts = out.Result.Facts[:len(out.Result.Facts)-1]
		out.Result.Truncated = true
	}
}
