package cli

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/UseTrace-SI/trace-brain/internal/store"
)

func TestConsolidateDistillQueuesSessionLessons(t *testing.T) {
	dir := t.TempDir()
	path, source := filepath.Join(dir, "memory.db"), filepath.Join(dir, "trace.db")
	traceHistory(t, source)
	runBrain(t, path, "setup", source)
	var report struct {
		Distill store.DistillScan `json:"distill"`
	}
	if err := json.Unmarshal(runBrain(t, path, "consolidate", "distill", "--json"), &report); err != nil {
		t.Fatal(err)
	}
	if report.Distill.Sessions != 1 || report.Distill.Turns != 3 || report.Distill.Queued < 2 {
		t.Fatalf("distill: %+v", report)
	}
	review := reviewProposals(t, path, "--kind", "distill")
	if len(review.Proposals) != report.Distill.Queued {
		t.Fatalf("review: %+v", review)
	}
	found := false
	for _, entry := range review.Proposals {
		var detail struct {
			Proposal store.Consolidation `json:"proposal"`
		}
		if err := json.Unmarshal(runBrain(t, path, "consolidate", "show", entry.ID), &detail); err != nil {
			t.Fatal(err)
		}
		if detail.Proposal.Payload.Claim != nil && detail.Proposal.Payload.Claim.Object == "postgres" {
			found = true
			if detail.Proposal.Payload.SessionID != "s" || len(detail.Proposal.Payload.TurnIDs) == 0 {
				t.Fatalf("lesson provenance: %+v", detail.Proposal.Payload)
			}
			if err := runBrainError(t, path, "consolidate", "undo", entry.ID); err == nil {
				t.Fatal("undid a pending proposal")
			}
			var applied map[string]any
			if err := json.Unmarshal(runBrain(t, path, "consolidate", "apply", entry.ID), &applied); err != nil || applied["output_id"] == "" {
				t.Fatalf("apply: %v %v", applied, err)
			}
		}
	}
	if !found {
		t.Fatalf("final storage decision was not distilled: %+v", review)
	}
}
