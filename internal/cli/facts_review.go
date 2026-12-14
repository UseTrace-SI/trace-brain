package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/redact"
	"github.com/UseTrace-SI/trace-brain/internal/store"
	"github.com/spf13/cobra"
)

type reviewFactsReport struct {
	Protocol      int                `json:"protocol"`
	Status        string             `json:"status"`
	Database      string             `json:"database"`
	TraceDB       string             `json:"trace_db"`
	AsOf          int64              `json:"as_of"`
	ValidAt       *int64             `json:"valid_at,omitempty"`
	EvidenceCheck string             `json:"evidence_check"`
	Claims        []store.ReviewFact `json:"claims"`
	Truncated     bool               `json:"truncated"`
}

func factsReviewCmd(scope *string) *cobra.Command {
	var query, cutoff, validTime, source string
	cmd := &cobra.Command{Use: "review", Short: "Read bounded project decision evidence as of an RFC3339 cutoff", Args: cobra.NoArgs,
		SilenceUsage: true, SilenceErrors: true, RunE: func(cmd *cobra.Command, _ []string) error {
			if *scope != "project" || cutoff == "" {
				return fmt.Errorf("decision evidence requires project scope and --as-of")
			}
			asOf, err := factTimestamp(cutoff, 0)
			if err != nil {
				return err
			}
			validAt := asOf
			if cmd.Flags().Changed("valid-at") {
				validAt, err = factTimestamp(validTime, -1)
				if err != nil || validAt < 0 {
					return fmt.Errorf("--valid-at needs an RFC3339 date at or after 1970")
				}
			}
			words, err := store.QueryTerms(query)
			if err != nil || len(words) == 0 {
				return fmt.Errorf("--query requires at least one search word and at most %d bytes", store.MaxQueryBytes)
			}
			path, err := filepath.Abs(dbPath)
			if err != nil {
				return err
			}
			out := reviewFactsReport{Protocol: 1, Status: "missing_index", Database: path, AsOf: asOf,
				EvidenceCheck: store.FactEvidenceCheck("captured"), Claims: []store.ReviewFact{}}
			if cmd.Flags().Changed("valid-at") {
				out.ValidAt = &validAt
			}
			path, err = filepath.EvalSymlinks(path)
			if os.IsNotExist(err) {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
			}
			if err != nil {
				return err
			}
			out.Database = path
			if source != "" {
				absolute, err := filepath.Abs(source)
				if err != nil {
					return err
				}
				out.TraceDB, err = filepath.EvalSymlinks(absolute)
				if err != nil {
					return fmt.Errorf("resolving Trace history for decision evidence: %w", err)
				}
			}
			db, err := openReadOnlyMemory(path)
			if err != nil {
				return err
			}
			defer db.Close()
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
			defer cancel()
			out.Claims, out.Truncated, err = store.ReviewFacts(ctx, db, words, asOf, validAt, out.TraceDB)
			if err != nil {
				return err
			}
			r := redact.Redactor{}
			for i := range out.Claims {
				out.Claims[i].Subject = r.Text(out.Claims[i].Subject)
				out.Claims[i].Object = r.Text(out.Claims[i].Object)
			}
			out.Status = "ready"
			return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
		}}
	cmd.Flags().StringVar(&query, "query", "", "words to match in claim fields (required)")
	cmd.Flags().StringVar(&cutoff, "as-of", "", "recording and evidence cutoff (RFC3339, required)")
	cmd.Flags().StringVar(&validTime, "valid-at", "", "when decisions must apply (RFC3339, defaults to --as-of)")
	cmd.Flags().StringVar(&source, "trace-db", "", "also allow asserted claims backed by turns imported from this Trace database")
	return cmd
}
