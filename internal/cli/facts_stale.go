package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/platform"
	"github.com/UseTrace-SI/trace-brain/internal/redact"
	"github.com/UseTrace-SI/trace-brain/internal/store"
	"github.com/spf13/cobra"
	_ "modernc.org/sqlite"
)

type staleFactItem struct {
	FactID         string   `json:"fact_id"`
	Subject        string   `json:"subject"`
	Predicate      string   `json:"predicate"`
	Object         string   `json:"object"`
	Status         string   `json:"status"` // verified | stale_missing | skipped
	MatchedFiles   []string `json:"matched_files,omitempty"`
	PoisonWarnings []string `json:"poison_warnings,omitempty"`
}

type staleCheckReport struct {
	GraphDB      string          `json:"graph_db"`
	Checked      int             `json:"checked"`
	Verified     int             `json:"verified"`
	StaleMissing int             `json:"stale_missing"`
	Poisoned     int             `json:"poisoned"`
	Items        []staleFactItem `json:"items"`
}

func factsCheckStaleCmd(scope *string) *cobra.Command {
	var graphDB string
	var asJSON bool
	var limit int
	cmd := &cobra.Command{
		Use:   "check-stale",
		Short: "Cross-check symbol-linked facts against trace-graph to detect stale decisions and memory poisoning",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			db, err := readMemoryDB()
			if err != nil {
				return err
			}
			defer db.Close()
			gpath := resolveGraphDBPath(graphDB)
			ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
			defer cancel()
			report, err := checkFactsAgainstGraph(ctx, db, gpath, *scope, limit)
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "checked=%d verified=%d stale_missing=%d poisoned=%d\n", report.Checked, report.Verified, report.StaleMissing, report.Poisoned)
			for _, item := range report.Items {
				if item.Status == "stale_missing" || len(item.PoisonWarnings) > 0 {
					fmt.Fprintf(cmd.OutOrStdout(), "  [%s] %s %s %s (fact=%s)\n", item.Status, item.Subject, item.Predicate, item.Object, item.FactID)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&graphDB, "graph-db", "", "path to trace-graph SQLite database (default auto-detected beside memory.db)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output structured JSON report")
	cmd.Flags().IntVar(&limit, "limit", 100, "maximum active facts to check (1–100)")
	return cmd
}

func resolveGraphDBPath(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if dbPath != "" {
		sibling := filepath.Join(filepath.Dir(filepath.Dir(dbPath)), "graph", "graph.db")
		if _, err := os.Stat(sibling); err == nil {
			return sibling
		}
	}
	for _, candidate := range []string{projectFile(filepath.Join(".trace", "graph", "graph.db")), projectFile(filepath.Join(".trace-graph", "graph.db"))} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return projectFile(filepath.Join(".trace", "graph", "graph.db"))
}

func checkFactsAgainstGraph(ctx context.Context, memDB *sql.DB, graphDBPath, scope string, limit int) (staleCheckReport, error) {
	if limit < 1 || limit > 100 {
		return staleCheckReport{}, fmt.Errorf("limit must be 1–100")
	}
	absGraph, err := filepath.Abs(graphDBPath)
	if err != nil {
		return staleCheckReport{}, err
	}
	if _, err := os.Stat(absGraph); err != nil {
		return staleCheckReport{}, fmt.Errorf("graph database not found at %s: %w", absGraph, err)
	}
	gdb, err := sql.Open("sqlite", platform.FileURI(absGraph, "mode=ro&_pragma=busy_timeout(5000)"))
	if err != nil {
		return staleCheckReport{}, fmt.Errorf("opening graph database: %w", err)
	}
	defer gdb.Close()

	now := time.Now().UnixMilli()
	found, err := store.QueryFacts(ctx, memDB, store.FactQuery{
		Scope:        scope,
		At:           now,
		KnownAt:      now,
		Limit:        limit,
		IncludeStale: true,
	})
	if err != nil {
		return staleCheckReport{}, err
	}

	report := staleCheckReport{GraphDB: absGraph, Items: []staleFactItem{}}
	for _, f := range found.Facts {
		f = readFact(f)
		item := staleFactItem{
			FactID:    f.ID,
			Subject:   f.Subject,
			Predicate: f.Predicate,
			Object:    f.Object,
			Status:    "skipped",
		}
		if warnings := redact.DetectInjection(f.Subject + " " + f.Predicate + " " + f.Object); len(warnings) > 0 {
			item.PoisonWarnings = warnings
			report.Poisoned++
		}
		isCodeClaim := f.Predicate == "defined_in" || f.Predicate == "referenced_in"
		if isCodeClaim {
			report.Checked++
			files, err := lookupGraphSymbolFiles(ctx, gdb, f.Subject)
			if err != nil {
				return staleCheckReport{}, err
			}
			if f.Predicate == "defined_in" && strings.TrimSpace(f.Object) != "" {
				obj := filepath.ToSlash(strings.TrimSpace(f.Object))
				matched := []string{}
				for _, file := range files {
					norm := filepath.ToSlash(strings.TrimSpace(file))
					if norm == obj || strings.HasSuffix(norm, "/"+strings.TrimPrefix(obj, "./")) {
						matched = append(matched, file)
					}
				}
				files = matched
			}
			if len(files) > 0 {
				item.Status = "verified"
				item.MatchedFiles = files
				report.Verified++
			} else {
				item.Status = "stale_missing"
				report.StaleMissing++
			}
		}
		report.Items = append(report.Items, item)
	}
	return report, nil
}

func lookupGraphSymbolFiles(ctx context.Context, gdb *sql.DB, symbol string) ([]string, error) {
	symbol = strings.TrimSpace(symbol)
	if symbol == "" {
		return nil, nil
	}
	rows, err := gdb.QueryContext(ctx, "SELECT DISTINCT file FROM symbols WHERE name=? OR file=? ORDER BY file LIMIT 10", symbol, symbol)
	if err != nil {
		return nil, fmt.Errorf("querying graph symbols: %w", err)
	}
	defer rows.Close()
	var files []string
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	return files, rows.Err()
}
