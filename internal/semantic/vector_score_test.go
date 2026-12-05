package semantic

import (
	"context"
	"database/sql"
	"math"
	"math/rand"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-brain/internal/embed"
)

func TestRegressionCachedVectorScoreMatchesDecodedCosine(t *testing.T) {
	rng := rand.New(rand.NewSource(93))
	for _, dim := range []int{1, 2, 384, 8192} {
		samples := [][]float32{make([]float32, dim), make([]float32, dim)}
		for _, vector := range samples {
			for i := range vector {
				vector[i] = rng.Float32()*2 - 1
			}
		}
		query := samples[0]
		scorer, ok := newCachedVectorScorer(query)
		if !ok {
			t.Fatalf("failed to prepare a valid %d-dimensional query", dim)
		}
		for _, vector := range samples {
			got, valid := scorer.score(embed.Encode(vector))
			want := math.Max(-1, math.Min(1, embed.Cosine(query, vector)))
			if !valid || math.Float64bits(got) != math.Float64bits(want) {
				t.Fatalf("dimension %d scored %.17g, want %.17g", dim, got, want)
			}
		}
	}
	tiny := []float32{math.SmallestNonzeroFloat32, 0}
	scorer, ok := newCachedVectorScorer(tiny)
	if c, valid := scorer.score(embed.Encode([]float32{-math.MaxFloat32, 0})); !ok || !valid || c != -1 {
		t.Fatalf("tiny or very large finite vector was lost: %v, %v", c, valid)
	}
}

type refreshedBeforeDetails struct {
	*sql.DB
	refresh func() error
}

func (r refreshedBeforeDetails) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if strings.Contains(query, "WHERE m.rowid IN (") {
		if err := r.refresh(); err != nil {
			return nil, err
		}
	}
	return r.DB.QueryContext(ctx, query, args...)
}

func TestRegressionSemanticSearchDoesNotGiveRefreshedContentAnOlderScore(t *testing.T) {
	db := searchDB(t)
	searchSeed(t, db, "updated", "project", "old automobile note", 2, []float32{1, 0})
	searchSeed(t, db, "stable", "project", "another car note", 1, []float32{1, 0.1})
	ctx := context.Background()
	reader := refreshedBeforeDetails{DB: db, refresh: func() error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		const newContent = "unrelated scheduling note"
		if _, err := tx.ExecContext(ctx, "UPDATE memories SET content=? WHERE id='updated'", newContent); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE semantic_embeddings SET content_hash=?, vector=? WHERE memory_id='updated'",
			ContentHash(newContent), embed.Encode([]float32{0, 1})); err != nil {
			return err
		}
		return tx.Commit()
	}}
	request := searchRequest()
	request.Limit = 1
	scorer, _ := newCachedVectorScorer([]float32{1, 0})
	out, err := searchVectors(ctx, reader, request, SearchResponse{Status: "needs_embeddings"},
		[]any{"http://127.0.0.1:11434", request.Model, strings.Repeat("a", 64)}, scorer)
	if err != nil || len(out.Memories) != 1 || out.Memories[0].ID != "stable" || out.StaleVectors != 1 || out.IndexedMemories != 1 {
		t.Fatalf("a refreshed row reused the previous content's score: %+v %v", out, err)
	}
}

func TestRegressionSemanticSearchRechecksScopeWhenLoadingResults(t *testing.T) {
	db := searchDB(t)
	searchSeed(t, db, "moved", "project", "old automobile note", 2, []float32{1, 0})
	searchSeed(t, db, "stable", "project", "another car note", 1, []float32{1, 0.1})
	ctx := context.Background()
	reader := refreshedBeforeDetails{DB: db, refresh: func() error {
		_, err := db.ExecContext(ctx, "UPDATE memories SET scope='other' WHERE id='moved'")
		return err
	}}
	request := searchRequest()
	request.Limit = 1
	scorer, _ := newCachedVectorScorer([]float32{1, 0})
	out, err := searchVectors(ctx, reader, request, SearchResponse{Status: "needs_embeddings"},
		[]any{"http://127.0.0.1:11434", request.Model, strings.Repeat("a", 64)}, scorer)
	if err != nil || len(out.Memories) != 1 || out.Memories[0].ID != "stable" || out.Memories[0].Scope != "project" {
		t.Fatalf("a memory outside the requested scope escaped the filter: %+v %v", out, err)
	}
}

func TestRegressionCachedVectorScoreRejectsInvalidStoredAndQueryValues(t *testing.T) {
	invalid := [][]float32{{0, 0}, {1, float32(math.NaN())}, {1, float32(math.Inf(1))}, {float32(math.Inf(-1)), 1}}
	scorer, ok := newCachedVectorScorer([]float32{1, 0})
	if !ok {
		t.Fatal("valid query rejected")
	}
	for _, vector := range invalid {
		if _, ok := newCachedVectorScorer(vector); ok {
			t.Fatalf("invalid query accepted: %v", vector)
		}
		if _, ok := scorer.score(embed.Encode(vector)); ok {
			t.Fatalf("invalid cached vector accepted: %v", vector)
		}
	}
	if _, ok := newCachedVectorScorer(make([]float32, 8193)); ok {
		t.Fatal("oversized query accepted")
	}
	encoded := embed.Encode([]float32{0, 1})
	for _, blob := range [][]byte{nil, encoded[:7], append(encoded, 0)} {
		if _, ok := scorer.score(blob); ok {
			t.Fatalf("invalid encoded length accepted: %d", len(blob))
		}
	}
}
