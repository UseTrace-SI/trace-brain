package semantic

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-brain/internal/store"
)

func TestRegressionHybridSearchCombinesLabeledKeywordAndVectorResults(t *testing.T) {
	db := searchDB(t)
	searchSeed(t, db, "exact", "project", "automobile checkout", 1, nil)
	searchSeed(t, db, "both", "project", "automobile checkout supports booking renovations with employee fleet reservations", 1, []float32{0.9, 0.4})
	searchSeed(t, db, "meaning", "project", "shared vehicle fleet reservations", 1, []float32{1, 0})
	searchSeed(t, db, "keyword-noise", "project", "automobile nostalgia", 1, nil)
	searchSeed(t, db, "vector-noise", "project", "international train timetable", 1, []float32{0.6, 0.8})
	searchSeed(t, db, "outside", "other", "automobile checkout", 99, []float32{1, 0})
	ctx := context.Background()
	request := SearchRequest{Query: "automobile checkout", Model: "test:1", Scope: "project", Limit: 3, MinScore: 0.5}
	keyword, err := store.Search(ctx, db, store.SearchOpts{Query: request.Query, Scope: request.Scope, Limit: request.Limit})
	if err != nil {
		t.Fatal(err)
	}
	vectors, err := Search(ctx, db, &searchModel{}, request)
	if err != nil {
		t.Fatal(err)
	}
	request.Hybrid = true
	hybrid, err := Search(ctx, db, &searchModel{}, request)
	if err != nil {
		t.Fatal(err)
	}
	relevant := []string{"exact", "both", "meaning"}
	ids := func(memories []SearchMemory) []string {
		var result []string
		for _, memory := range memories {
			result = append(result, memory.ID)
		}
		return result
	}
	var lexicalIDs []string
	for _, match := range keyword {
		lexicalIDs = append(lexicalIDs, match.ID)
	}
	hits := func(result []string) int {
		n := 0
		for _, id := range result {
			if slices.Contains(relevant, id) {
				n++
			}
		}
		return n
	}
	if k, v, h := hits(lexicalIDs), hits(ids(vectors.Memories)), hits(ids(hybrid.Memories)); k != 2 || v != 2 || h != 3 {
		t.Fatalf("labeled recall@3 keyword=%d, vector=%d, hybrid=%d; hybrid results: %+v", k, v, h, hybrid.Memories)
	} else {
		t.Logf("labeled recall@3 keyword %d/3, vector %d/3, hybrid %d/3", k, v, h)
	}
	got := hybrid.Memories
	if !slices.Equal(ids(got), []string{"both", "exact", "meaning"}) || hybrid.Status != "ready" ||
		hybrid.Ranking != "reciprocal_rank_fusion" || hybrid.VectorStatus != "ready" {
		t.Fatalf("wrong hybrid rank or metadata: %+v", hybrid)
	}
	if got[0].KeywordRank == 0 || got[0].SemanticRank == 0 || got[0].CosineScore == nil ||
		got[1].KeywordRank == 0 || got[1].SemanticRank != 0 || got[1].CosineScore != nil ||
		got[2].KeywordRank != 0 || got[2].SemanticRank != 1 || got[2].CosineScore == nil || *got[2].CosineScore != 1 {
		t.Fatalf("lost rank sources: %+v", got)
	}
}

func TestRegressionHybridSearchRedactsFullLegacyTextAndReportsMissingVectors(t *testing.T) {
	db := searchDB(t)
	searchSeed(t, db, "legacy", "project", "truck", 1, nil)
	secret := "ghp_" + strings.Repeat("A", 36)
	// The raw token begins just before the snippet boundary.
	raw := "truck " + strings.Repeat("x", 2031) + " " + secret
	if _, err := db.Exec("UPDATE memories SET content=? WHERE id='legacy'", raw); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DROP TABLE semantic_embeddings; PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	request := SearchRequest{Query: "truck", Model: "test:1", Scope: "project", Limit: 2, MinScore: 0.5, Hybrid: true}
	out, err := Search(context.Background(), db, &searchModel{}, request)
	if err != nil || out.Status != "keyword_only" || out.VectorStatus != "needs_embeddings" || out.MissingVectors != 1 ||
		len(out.Memories) != 1 || out.Memories[0].KeywordRank != 1 || !out.Memories[0].ContentTruncated ||
		strings.Contains(out.Memories[0].Content, "ghp_") {
		t.Fatalf("legacy fallback and redaction failed: status=%s err=%v", out.Status, err)
	}
}
