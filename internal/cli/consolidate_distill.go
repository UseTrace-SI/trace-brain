package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/store"
	"github.com/spf13/cobra"
)

func consolidateDistillCmd() *cobra.Command {
	var session string
	var limit int
	var asJSON bool
	cmd := &cobra.Command{Use: "distill", Args: cobra.NoArgs, Short: "Queue lessons and decisions from imported sessions (deterministic rules)", RunE: func(cmd *cobra.Command, _ []string) error {
		db, err := openDB()
		if err != nil {
			return err
		}
		defer closeDB(db)
		ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
		defer cancel()
		report, err := store.ScanSessionDistillation(ctx, db, session, limit, time.Now().UnixMilli())
		if err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"distill": report, "local_only": true})
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "distillation: %d sessions, %d turns, %d lessons queued (%d already queued)\n",
			report.Sessions, report.Turns, report.Queued, report.AlreadyQueued)
		if err == nil && report.Truncated {
			_, err = fmt.Fprintln(cmd.OutOrStdout(), "distillation: scan stopped at its work budget; run it again to continue")
		}
		return err
	}}
	cmd.Flags().StringVar(&session, "session", "", "only this Trace session ID")
	cmd.Flags().IntVar(&limit, "limit", store.MaxConsolidationScan, "maximum proposals to queue (1–100)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print machine-readable JSON")
	return cmd
}

// synthesisSchema constrains the model to a note and the evidence IDs it used.
