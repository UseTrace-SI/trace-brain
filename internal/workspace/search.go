// Package workspace ranks keyword results from explicitly selected local indexes.
package workspace

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/UseTrace-SI/trace-brain/internal/redact"
	"github.com/UseTrace-SI/trace-brain/internal/store"
)

const (
	maxDatabases            = 16
	maxPathBytes            = 4096
	maxWorkspaceConcurrency = 4
)

// readWorkspaceSource reads one member database; tests may replace it to
// simulate slow or timed-out members deterministically.
var readWorkspaceSource = readSource

var validLabel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// Source pairs a public display name with a local database path. Tool calls
// receive the name only and cannot supply paths.
type Source struct {
	label string
	path  string
}

type SourceStatus struct {
	Database string `json:"database"`
	Status   string `json:"status"`
}

type Memory struct {
	Database         string   `json:"database"`
	Rank             int      `json:"rank"`
	MatchedAllTerms  bool     `json:"matched_all_terms"`
	ID               string   `json:"id"`
	Scope            string   `json:"scope"`
	Content          string   `json:"content"`
	ContentTruncated bool     `json:"content_truncated,omitempty"`
	Source           string   `json:"source"`
	SessionID        string   `json:"session_id,omitempty"`
	TurnID           string   `json:"turn_id,omitempty"`
	CreatedAt        int64    `json:"created_at"`
	SourceAt         *int64   `json:"source_at,omitempty"`
	PoisonWarnings   []string `json:"poison_warnings,omitempty"`
}

func (m Memory) eventTime() int64 {
	if m.SourceAt != nil {
		return *m.SourceAt
	}
	return m.CreatedAt
}

type Response struct {
	Protocol        int            `json:"protocol"`
	Ranking         string         `json:"ranking"`
	Partial         bool           `json:"partial"`
	Sources         []SourceStatus `json:"sources"`
	Memories        []Memory       `json:"memories"`
	ResultTruncated bool           `json:"result_truncated,omitempty"`
}

func canonicalDatabase(raw string) (string, error) {
	if raw == "" || len(raw) > maxPathBytes || strings.ContainsRune(raw, 0) || !utf8.ValidString(raw) {
		return "", fmt.Errorf("use a valid database path of at most %d bytes", maxPathBytes)
	}
	path, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("could not resolve database path: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	if len(path) > maxPathBytes {
		return "", fmt.Errorf("resolved database path exceeds %d bytes", maxPathBytes)
	}
	return path, nil
}

// LocalSources uses canonical paths as labels for the local CLI. Duplicate
// paths are ignored so repeating a database cannot change the ranking.
func LocalSources(paths []string) ([]Source, error) {
	if len(paths) < 1 || len(paths) > maxDatabases {
		return nil, fmt.Errorf("select 1–%d --databases paths", maxDatabases)
	}
	sources := make([]Source, 0, len(paths))
	seen := map[string]bool{}
	for _, raw := range paths {
		path, err := canonicalDatabase(raw)
		if err != nil {
			return nil, err
		}
		if !seen[path] {
			sources = append(sources, Source{label: path, path: path})
			seen[path] = true
		}
	}
	return sources, nil
}

// NamedSources accepts label=/absolute/path at server startup. Labels and
// canonical paths must be unique. Missing indexes remain selectable so the
// server can report them as unavailable and use them once they are ready.
func NamedSources(specs []string) ([]Source, error) {
	if len(specs) > maxDatabases {
		return nil, fmt.Errorf("select at most %d --workspace-database entries", maxDatabases)
	}
	sources := make([]Source, 0, len(specs))
	labels, paths := map[string]bool{}, map[string]bool{}
	for _, spec := range specs {
		label, raw, ok := strings.Cut(spec, "=")
		if !ok || !validLabel.MatchString(label) || !filepath.IsAbs(raw) {
			return nil, fmt.Errorf("--workspace-database requires a unique label and absolute path as label=/path/to/memory.db")
		}
		path, err := canonicalDatabase(raw)
		if err != nil {
			return nil, err
		}
		if labels[label] || paths[path] {
			return nil, fmt.Errorf("--workspace-database labels and database paths must be unique")
		}
		labels[label], paths[path] = true, true
		sources = append(sources, Source{label: label, path: path})
	}
	return sources, nil
}

func Search(ctx context.Context, sources []Source, query, scope string, limit int) (Response, error) {
	if limit < 1 || limit > store.MaxSearchLimit {
		return Response{}, fmt.Errorf("limit must be 1–%d", store.MaxSearchLimit)
	}
	if len(scope) > 1024 || !utf8.ValidString(scope) || strings.ContainsRune(scope, 0) {
		return Response{}, fmt.Errorf("scope must be valid text of at most 1024 bytes")
	}
	if _, err := store.QueryTerms(query); err != nil {
		return Response{}, err
	}
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	out := Response{Protocol: 1, Ranking: "all_terms_then_source_rank_then_recency",
		Sources: make([]SourceStatus, len(sources)), Memories: []Memory{}}
	if len(sources) == 0 {
		return out, nil
	}
	now := time.Now()
	perSourceMemories := make([][]Memory, len(sources))
	readyFlags := make([]bool, len(sources))
	sem := make(chan struct{}, min(maxWorkspaceConcurrency, len(sources)))
	var wg sync.WaitGroup
	for i, source := range sources {
		wg.Add(1)
		go func(idx int, src Source) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				out.Sources[idx] = SourceStatus{Database: src.label, Status: "unavailable"}
				return
			}
			if ctx.Err() != nil {
				out.Sources[idx] = SourceStatus{Database: src.label, Status: "unavailable"}
				return
			}
			sourceCtx := ctx
			cancel := func() {}
			if deadline, ok := ctx.Deadline(); ok {
				remaining := time.Until(deadline)
				if remaining > 100*time.Millisecond {
					perSourceTimeout := min(800*time.Millisecond, max(150*time.Millisecond, remaining/2))
					sourceCtx, cancel = context.WithTimeout(ctx, perSourceTimeout)
				}
			} else {
				sourceCtx, cancel = context.WithTimeout(ctx, 2*time.Second)
			}
			results, err := readWorkspaceSource(sourceCtx, src.path, store.SearchOpts{Query: query, Scope: scope, Limit: limit, Now: now})
			cancel()
			status := SourceStatus{Database: src.label, Status: "ready"}
			if err != nil {
				status.Status = "unavailable"
			} else {
				readyFlags[idx] = true
				mems := make([]Memory, 0, len(results))
				for rank, m := range results {
					mems = append(mems, Memory{Database: src.label, Rank: rank + 1, MatchedAllTerms: m.MatchedAllTerms,
						ID: m.ID, Scope: m.Scope, Content: m.Content, ContentTruncated: m.ContentTruncated, Source: m.Source,
						SessionID: m.SessionID, TurnID: m.TurnID, CreatedAt: m.CreatedAt, SourceAt: m.SourceAt})
				}
				perSourceMemories[idx] = mems
			}
			out.Sources[idx] = status
		}(i, source)
	}
	wg.Wait()
	if errors.Is(ctx.Err(), context.Canceled) {
		return Response{}, ctx.Err()
	}
	readyCount := 0
	for i := range sources {
		if readyFlags[i] {
			readyCount++
			out.Memories = append(out.Memories, perSourceMemories[i]...)
		} else {
			out.Partial = true
		}
	}
	if ctx.Err() != nil && readyCount == 0 {
		return Response{}, ctx.Err()
	}
	// A complete term match is meaningful across corpora. Raw local BM25
	// magnitudes and their normalized scores are specific to each database.
	slices.SortFunc(out.Memories, func(a, b Memory) int {
		if a.MatchedAllTerms != b.MatchedAllTerms {
			if a.MatchedAllTerms {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.Rank, b.Rank), cmp.Compare(b.eventTime(), a.eventTime()),
			cmp.Compare(a.Database, b.Database), cmp.Compare(a.ID, b.ID))
	})
	out.Memories = out.Memories[:min(limit, len(out.Memories))]
	return out, nil
}

func readSource(ctx context.Context, path string, opts store.SearchOpts) ([]store.SearchResult, error) {
	db, err := store.OpenReadOnly(ctx, path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	results, err := store.Search(ctx, db, opts)
	if err != nil {
		return nil, err
	}
	r := redact.Redactor{}
	for i := range results {
		m := &results[i]
		for _, field := range []*string{&m.ID, &m.Source, &m.SessionID, &m.TurnID} {
			*field = r.Text(*field)
		}
	}
	return results, nil
}
