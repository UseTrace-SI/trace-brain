package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/embed"
	"github.com/UseTrace-SI/trace-brain/internal/redact"
	"github.com/UseTrace-SI/trace-brain/internal/semantic"
	"github.com/spf13/cobra"
)

type modelProvider = semantic.Provider
type modelFactory = semantic.Factory

func localModelProvider(endpoint string) (modelProvider, error) { return semantic.NewOllama(endpoint) }

func embedCmd(factory modelFactory) *cobra.Command {
	var model, endpoint string
	var limit, offset int
	var force bool
	cmd := &cobra.Command{Use: "embed", Short: "Explicitly index memories with an installed local Ollama embedding model", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if limit < 1 || limit > 1000 || offset < 0 || offset > 1_000_000 {
			return fmt.Errorf("limit must be 1–1000 and offset 0–1000000")
		}
		if err := semantic.ValidateModel(model); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Minute)
		defer cancel()
		provider, err := factory(endpoint)
		if err != nil {
			return err
		}
		defer provider.Close()
		digest, err := provider.Digest(ctx, model)
		if err != nil {
			return err
		}
		db, err := openDB()
		if err != nil {
			return err
		}
		defer closeDB(db)
		rows, err := db.QueryContext(ctx, `SELECT m.id,substr(m.content,1,65537),COALESCE(e.content_hash,'') FROM memories m LEFT JOIN semantic_embeddings e ON e.memory_id=m.id AND e.endpoint=? AND e.model=? AND e.digest=? ORDER BY m.id LIMIT ? OFFSET ?`, provider.Origin(), model, digest, limit+1, offset)
		if err != nil {
			return err
		}
		type input struct{ id, content, hash string }
		inputs := []input{}
		limited := false
		selected, unchanged, totalBytes := 0, 0, 0
		for rows.Next() {
			if selected == limit {
				limited = true
				break
			}
			selected++
			var item input
			var oldHash string
			if err := rows.Scan(&item.id, &item.content, &oldHash); err != nil {
				rows.Close()
				return err
			}
			if len(item.content) > 65536 {
				rows.Close()
				return fmt.Errorf("memory exceeds the 64 KiB embedding input budget")
			}
			item.hash = semantic.ContentHash(item.content)
			if !force && item.hash == oldHash {
				unchanged++
				continue
			}
			totalBytes += len(item.content)
			if totalBytes > 16<<20 {
				rows.Close()
				return fmt.Errorf("selected memory text exceeds 16 MiB; use a smaller limit")
			}
			inputs = append(inputs, item)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		embedded, changed, dim := 0, 0, 0
		for start := 0; start < len(inputs); start += 16 {
			end := start + 16
			if end > len(inputs) {
				end = len(inputs)
			}
			batch := inputs[start:end]
			texts := make([]string, len(batch))
			for i, item := range batch {
				texts[i] = (redact.Redactor{}).Text(item.content)
			}
			vectors, err := provider.Embed(ctx, model, texts)
			if err != nil {
				return err
			}
			current, err := provider.Digest(ctx, model)
			if err != nil {
				return err
			}
			if current != digest {
				return fmt.Errorf("model digest changed during indexing; refresh with a stable model")
			}
			if dim == 0 {
				dim = len(vectors[0])
			}
			if dim != len(vectors[0]) {
				return fmt.Errorf("model dimensions changed between batches")
			}
			// No transaction is held during model inference. Each batch commits
			// independently, and changed/deleted source rows are never cached.
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			for i, item := range batch {
				result, err := tx.ExecContext(ctx, `INSERT INTO semantic_embeddings(memory_id,endpoint,model,digest,content_hash,dim,vector) SELECT id,?,?,?,?,?,? FROM memories WHERE id=? AND content=? ON CONFLICT(memory_id,endpoint,model,digest) DO UPDATE SET content_hash=excluded.content_hash,dim=excluded.dim,vector=excluded.vector`, provider.Origin(), model, digest, item.hash, dim, embed.Encode(vectors[i]), item.id, item.content)
				if err != nil {
					tx.Rollback()
					return err
				}
				count, err := result.RowsAffected()
				if err != nil {
					tx.Rollback()
					return err
				}
				if count == 0 {
					changed++
				} else {
					embedded++
				}
			}
			if err := tx.Commit(); err != nil {
				return err
			}
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"protocol": 1, "model": model, "model_digest": digest, "embedded": embedded, "unchanged": unchanged, "changed_during_inference": changed, "limited": limited, "next_offset": offset + selected})
	}}
	cmd.Flags().StringVar(&model, "model", "", "exact installed Ollama model name (required)")
	cmd.Flags().StringVar(&endpoint, "endpoint", "http://127.0.0.1:11434", "local Ollama origin; remote endpoints and redirects are refused")
	cmd.Flags().IntVar(&limit, "limit", 1000, "maximum selected memories (1–1000)")
	cmd.Flags().IntVar(&offset, "offset", 0, "offset into memories ordered by ID")
	cmd.Flags().BoolVar(&force, "force", false, "recompute vectors even when memory content is unchanged")
	return cmd
}

func semanticCmd(factory modelFactory) *cobra.Command {
	var model, endpoint, scope string
	var limit int
	var minScore float64
	var hybrid bool
	cmd := &cobra.Command{Use: "semantic <query>", Short: "Search learned vectors using an explicitly selected local Ollama model", Args: cobra.MinimumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		in := semantic.SearchRequest{Query: strings.Join(args, " "), Scope: scope, Model: model, Limit: limit, MinScore: minScore, Hybrid: hybrid}
		if err := semantic.ValidateSearch(in); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), time.Minute)
		defer cancel()
		db, err := readMemoryDB()
		if err != nil {
			return err
		}
		defer db.Close()
		provider, err := factory(endpoint)
		if err != nil {
			return err
		}
		defer provider.Close()
		out, err := semantic.Search(ctx, db, provider, in)
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
	}}
	cmd.Flags().StringVar(&model, "model", "", "exact installed Ollama model name (required)")
	cmd.Flags().StringVar(&endpoint, "endpoint", "http://127.0.0.1:11434", "local Ollama origin; remote endpoints and redirects are refused")
	cmd.Flags().StringVar(&scope, "scope", "", "exact memory scope filter")
	cmd.Flags().IntVar(&limit, "limit", 20, "maximum returned memories (1–50)")
	cmd.Flags().Float64Var(&minScore, "min-score", -1, "optional cosine similarity threshold (-1–1); default ranks all valid vectors")
	cmd.Flags().BoolVar(&hybrid, "hybrid", false, "combine keyword and vector ranks, including matching memories without a current embedding")
	return cmd
}
