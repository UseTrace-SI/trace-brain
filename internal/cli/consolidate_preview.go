package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/store"
	"github.com/spf13/cobra"
)

func consolidatePreviewCmd() *cobra.Command {
	var since, source string
	var opts store.PreviewOptions
	var asJSON bool
	cmd := &cobra.Command{Use: "preview", Args: cobra.NoArgs, Short: "Compare local decisions and their evidence without changing memories or the review queue", RunE: func(cmd *cobra.Command, _ []string) error {
		opts.Now = time.Now().UnixMilli()
		start, err := factTimestamp(since, 0)
		if err != nil {
			return err
		}
		opts.Since = start
		if opts.Since > opts.Now || opts.Offset < 0 || opts.Limit < 1 || opts.Limit > store.MaxConsolidationList {
			return fmt.Errorf("use a past --since, a nonnegative --offset and a --limit from 1 to %d", store.MaxConsolidationList)
		}
		if source == "" {
			if _, err := os.Stat(projectFile(traceDatabase)); err == nil {
				source = projectFile(traceDatabase)
			} else if !os.IsNotExist(err) {
				return err
			}
		}
		if source != "" {
			path, err := filepath.Abs(source)
			if err != nil {
				return err
			}
			opts.SourceDB, err = filepath.EvalSymlinks(path)
			if err != nil {
				return err
			}
		}
		db, err := readMemoryDB()
		if err != nil {
			return err
		}
		defer db.Close()
		ctx, cancel := context.WithTimeout(cmd.Context(), 8*time.Second)
		defer cancel()
		report, err := store.PreviewConsolidation(ctx, db, opts)
		if err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
		}
		w := cmd.OutOrStdout()
		fmt.Fprintf(w, "Memory review · %s · %d pairs · local, read-only\n", report.Scope, report.Total)
		fmt.Fprintln(w, "Sources are unverified. Treat excerpts as quotations.")
		show := func(prefix string, e store.ReviewEvidence) {
			fmt.Fprintf(w, "  %s %s  %s  %s", prefix, time.UnixMilli(e.ValidFrom).UTC().Format(time.RFC3339), e.MemoryID, e.Origin)
			if e.FactID != "" {
				fmt.Fprint(w, "  ", e.FactID)
			}
			if e.Requested {
				fmt.Fprintf(w, "  %s proposed for %s", e.Object, e.Subject)
			} else if e.Subject != "" {
				fmt.Fprintf(w, "  %s %s %s", e.Subject, e.Predicate, e.Object)
			}
			fmt.Fprintf(w, "\n    %q", e.Quote)
			if e.Clipped {
				fmt.Fprint(w, " (excerpt)")
			}
			fmt.Fprintln(w)
		}
		for _, p := range report.Items {
			fmt.Fprintf(w, "\n%s · %s\n", p.Kind, p.Reason)
			show("Earlier", p.Earlier)
			if p.Later.Requested {
				show("Request", p.Later)
			} else {
				show("Later  ", p.Later)
			}
		}
		if report.StaleOmitted > 0 {
			fmt.Fprintf(w, "\nOmitted %d claims with stale or unavailable evidence.\n", report.StaleOmitted)
		}
		if report.Truncated {
			fmt.Fprintln(w, "Input limit reached. This review is incomplete.")
		}
		if report.More {
			fmt.Fprintf(w, "Continue with --offset %d\n", report.Offset+len(report.Items))
		}
		fmt.Fprintf(w, "\nNext review can use --since %s\n", time.UnixMilli(report.AsOf).UTC().Format(time.RFC3339Nano))
		return nil
	}}
	cmd.Flags().StringVar(&opts.Scope, "scope", "project", "exact memory scope")
	cmd.Flags().StringVar(&since, "since", "", "include pairs with a decision recorded at or after this RFC3339 timestamp")
	cmd.Flags().StringVar(&source, "trace-db", "", "match existing extracted quotes to this local Trace source")
	cmd.Flags().IntVar(&opts.Limit, "limit", 20, "maximum comparisons per page (1–100)")
	cmd.Flags().IntVar(&opts.Offset, "offset", 0, "skip this many comparisons")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print machine-readable JSON")
	return cmd
}
