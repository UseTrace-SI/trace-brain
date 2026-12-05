package semantic

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/UseTrace-SI/trace-brain/internal/store"
)

const fusionRankConstant = 60

// searchHybrid reads the two ranked windows from the same database snapshot.
// Fusion uses ranks because the keyword score and cosine are on different scales.
func searchHybrid(ctx context.Context, db searchReader, in SearchRequest, out SearchResponse, identity []any, scorer cachedVectorScorer) (SearchResponse, error) {
	limit := in.Limit
	in.Limit = min(3*limit, store.MaxSearchLimit)
	out, err := searchVectors(ctx, db, in, out, identity, scorer)
	if err != nil {
		return out, err
	}
	lexical, err := store.Search(ctx, db, store.SearchOpts{
		Query: in.Query, Scope: in.Scope, SourceDB: in.SourceDB, Limit: in.Limit,
		IncludeLocalDocuments: !in.ExcludeDocuments, ExcludeDocuments: in.ExcludeDocuments,
	})
	if err != nil {
		return out, err
	}
	out.Ranking, out.VectorStatus = "reciprocal_rank_fusion", out.Status
	contents, err := hybridKeywordContents(ctx, db, lexical)
	if err != nil {
		return out, err
	}
	matches := make(map[string]SearchMemory, len(lexical)+len(out.Memories))
	skipped := 0
	for i, found := range lexical {
		item := SearchMemory{ID: found.ID, Scope: found.Scope, Source: found.Source, SessionID: found.SessionID,
			TurnID: found.TurnID, CreatedAt: found.CreatedAt, KeywordRank: i + 1}
		content, ok := contents[item.ID]
		if !validProvenance(item) || !ok || len(content) > 65536 || !utf8.ValidString(content) {
			skipped++
			continue
		}
		item.Content, item.ContentTruncated = snippet(content)
		matches[item.ID] = item
	}
	if skipped > 0 {
		out.SkippedMalformed += skipped
		out.Warnings = append(out.Warnings, fmt.Sprintf("skipped %d keyword matches with invalid text or protected provenance", skipped))
	}
	if len(out.Memories) == 0 && len(matches) > 0 {
		out.Status = "keyword_only"
	}
	for i, item := range out.Memories {
		cosine := item.Score
		item.CosineScore = &cosine
		item.SemanticRank = i + 1
		item.KeywordRank = matches[item.ID].KeywordRank
		matches[item.ID] = item
	}
	out.Memories = make([]SearchMemory, 0, len(matches))
	for _, item := range matches {
		item.Score = rankContribution(item.KeywordRank) + rankContribution(item.SemanticRank)
		out.Memories = append(out.Memories, item)
	}
	sort.Slice(out.Memories, func(i, j int) bool {
		a, b := out.Memories[i], out.Memories[j]
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		// Prefer the stronger literal match when the sum is tied, then
		// use recency and ID for a stable order.
		if a.KeywordRank != b.KeywordRank {
			return a.KeywordRank > 0 && (b.KeywordRank == 0 || a.KeywordRank < b.KeywordRank)
		}
		if a.CreatedAt != b.CreatedAt {
			return a.CreatedAt > b.CreatedAt
		}
		return a.ID < b.ID
	})
	out.Memories = out.Memories[:min(len(out.Memories), limit)]
	return out, ctx.Err()
}

// Redact the bounded, full text before clipping a hybrid result. A secret
// crossing the keyword snippet boundary is still recognizable this way.
func hybridKeywordContents(ctx context.Context, db searchReader, matches []store.SearchResult) (map[string]string, error) {
	contents := make(map[string]string, len(matches))
	if len(matches) == 0 {
		return contents, nil
	}
	ids := make([]any, len(matches))
	for i, match := range matches {
		ids[i] = match.ID
	}
	rows, err := db.QueryContext(ctx, `SELECT id,substr(CAST(content AS BLOB),1,65537) FROM memories WHERE id IN (`+
		strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`)`, ids...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var content []byte
		if err := rows.Scan(&id, &content); err != nil {
			return nil, err
		}
		contents[id] = string(content)
	}
	return contents, rows.Err()
}

func rankContribution(rank int) float64 {
	if rank == 0 {
		return 0
	}
	return 1 / float64(fusionRankConstant+rank)
}
