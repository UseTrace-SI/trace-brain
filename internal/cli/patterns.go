package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/store"
	"github.com/spf13/cobra"
)

type toolCallSummary struct {
	Name string `json:"name"`
}

func patternsCmd() *cobra.Command {
	var traceDB string
	var minCount int
	var asJSON bool
	cmd := &cobra.Command{Use: "patterns", Short: "Discover recurring prompt patterns and tool sequences from Trace sessions", RunE: func(cmd *cobra.Command, _ []string) error {
		if traceDB == "" {
			traceDB = ".trace/trace.db"
		}
		path, err := filepath.Abs(traceDB)
		if err != nil {
			return err
		}
		path, err = filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("opening Trace source: %w", err)
		}
		u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
		src, err := sql.Open("sqlite", u.String())
		if err != nil {
			return err
		}
		defer src.Close()

		ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
		defer cancel()

		promptCounts := map[string]int{}
		promptExample := map[string]string{}
		sequenceCounts := map[string]int{}
		sequenceExample := map[string]string{}

		rows, err := src.QueryContext(ctx, "SELECT prompt, tool_calls FROM turns")
		if err != nil {
			return err
		}
		for rows.Next() {
			var prompt, toolCalls sql.NullString
			if err := rows.Scan(&prompt, &toolCalls); err != nil {
				rows.Close()
				return err
			}
			normalized := normalizePatternText(prompt.String)
			if normalized != "" {
				promptCounts[normalized]++
				if _, ok := promptExample[normalized]; !ok {
					example := strings.TrimSpace(prompt.String)
					if len(example) > 200 {
						example = example[:200]
					}
					promptExample[normalized] = example
				}
			}
			names := []string{}
			if toolCalls.Valid && strings.TrimSpace(toolCalls.String) != "" {
				var calls []toolCallSummary
				if err := json.Unmarshal([]byte(toolCalls.String), &calls); err == nil {
					for _, c := range calls {
						if strings.TrimSpace(c.Name) != "" {
							names = append(names, strings.TrimSpace(c.Name))
						}
					}
				}
			}
			if len(names) > 0 {
				seq := strings.Join(names, " -> ")
				sequenceCounts[seq]++
				if _, ok := sequenceExample[seq]; !ok {
					sequenceExample[seq] = seq
				}
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		if minCount < 1 {
			minCount = 1
		}
		now := time.Now().UnixMilli()
		patterns := []store.Pattern{}
		for p, count := range promptCounts {
			if count >= minCount {
				patterns = append(patterns, store.Pattern{Kind: "prompt", Pattern: p, Count: count, Example: promptExample[p], CreatedAt: now})
			}
		}
		for seq, count := range sequenceCounts {
			if count >= minCount {
				patterns = append(patterns, store.Pattern{Kind: "tool_sequence", Pattern: seq, Count: count, Example: sequenceExample[seq], CreatedAt: now})
			}
		}
		sort.Slice(patterns, func(i, j int) bool {
			if patterns[i].Count != patterns[j].Count {
				return patterns[i].Count > patterns[j].Count
			}
			if patterns[i].Kind != patterns[j].Kind {
				return patterns[i].Kind < patterns[j].Kind
			}
			return patterns[i].Pattern < patterns[j].Pattern
		})
		// assign ids
		for i := range patterns {
			sum := sha256.Sum256([]byte(patterns[i].Kind + "\x00" + patterns[i].Pattern))
			patterns[i].ID = "pat-" + hex.EncodeToString(sum[:8])
		}

		db, err := openDB()
		if err != nil {
			return err
		}
		defer db.Close()
		if err := store.ReplacePatterns(ctx, db, patterns); err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(patterns)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "patterns: %d\n", len(patterns))
		for _, p := range patterns {
			fmt.Fprintf(cmd.OutOrStdout(), "[%s] %d %s\n", p.Kind, p.Count, p.Pattern)
		}
		return nil
	}}
	cmd.Flags().StringVar(&traceDB, "trace-db", ".trace/trace.db", "path to Trace database")
	cmd.Flags().IntVar(&minCount, "min", 2, "minimum occurrences to report")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print machine-readable JSON")
	return cmd
}

func normalizePatternText(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(s))), " ")
}

