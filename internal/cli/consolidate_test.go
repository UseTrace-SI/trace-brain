package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-brain/internal/semantic"
	"github.com/UseTrace-SI/trace-brain/internal/store"
)

func runBrainError(t *testing.T, path string, args ...string) error {
	t.Helper()
	cmd := newRoot()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs(append([]string{"--db", path}, args...))
	return cmd.Execute()
}

type reviewedProposals struct {
	Proposals []store.Consolidation `json:"proposals"`
	Truncated bool                  `json:"truncated"`
}

func reviewProposals(t *testing.T, path string, args ...string) reviewedProposals {
	t.Helper()
	var review reviewedProposals
	if err := json.Unmarshal(runBrain(t, path, append([]string{"consolidate", "review", "--json"}, args...)...), &review); err != nil {
		t.Fatal(err)
	}
	return review
}

func TestConsolidateScanReviewApplyUndo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	runBrain(t, path, "remember", "We use Vitest for tests.")
	runBrain(t, path, "remember", "We use Vitest for tests.")
	scan := string(runBrain(t, path, "consolidate", "scan"))
	if !strings.Contains(scan, "1 merge") || !strings.Contains(scan, "0 supersede") {
		t.Fatalf("scan: %s", scan)
	}
	if again := string(runBrain(t, path, "consolidate", "scan")); !strings.Contains(again, "0 merge") || !strings.Contains(again, "1 already queued") {
		t.Fatalf("second scan: %s", again)
	}
	review := reviewProposals(t, path)
	if len(review.Proposals) != 1 || review.Proposals[0].Kind != store.ConsolidationMerge || review.Truncated {
		t.Fatalf("review: %+v", review)
	}
	id := review.Proposals[0].ID
	var shown struct {
		Proposal store.Consolidation `json:"proposal"`
	}
	if err := json.Unmarshal(runBrain(t, path, "consolidate", "show", id), &shown); err != nil || shown.Proposal.Payload == nil || shown.Proposal.Payload.CanonicalID == "" || shown.Proposal.Payload.DuplicateID == "" {
		t.Fatalf("show: %+v %v", shown, err)
	}
	var applied map[string]any
	if err := json.Unmarshal(runBrain(t, path, "consolidate", "apply", id), &applied); err != nil || applied["state"] != store.ConsolidationApplied || applied["undo_available"] != true {
		t.Fatalf("apply: %v %v", applied, err)
	}
	if pending := reviewProposals(t, path); len(pending.Proposals) != 0 {
		t.Fatalf("pending after apply: %+v", pending)
	}
	var inspected struct {
		Undo json.RawMessage `json:"undo"`
	}
	if err := json.Unmarshal(runBrain(t, path, "consolidate", "show", id, "--undo"), &inspected); err != nil || len(inspected.Undo) == 0 {
		t.Fatalf("show --undo: %+v %v", inspected, err)
	}
	var undone map[string]any
	if err := json.Unmarshal(runBrain(t, path, "consolidate", "undo", id), &undone); err != nil || undone["state"] != store.ConsolidationUndone {
		t.Fatalf("undo: %v %v", undone, err)
	}
	if err := runBrainError(t, path, "consolidate", "undo", id); err == nil {
		t.Fatal("undid an undone proposal")
	}
}

func TestConsolidateSynthesisIsOptInAndQueuesReviewedNote(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	runBrain(t, path, "remember", "Payments use Stripe for cards.")
	runBrain(t, path, "remember", "Refunds go through Stripe.")
	original := generatorFactory
	defer func() { generatorFactory = original }()
	generatorFactory = func(string) (semantic.Generator, error) {
		t.Fatal("synthesis contacted a model without --model")
		return nil, nil
	}
	if err := runBrainError(t, path, "consolidate", "synthesize", "--query", "stripe"); err == nil || !strings.Contains(err.Error(), "--model") {
		t.Fatalf("synthesis without a model: %v", err)
	}
	fake := &fakeGenerator{origin: "http://127.0.0.1:11434", digests: []string{strings.Repeat("a", 64)}}
	ids := regexp.MustCompile(`\[(mem-[a-f0-9]+)\]`)
	fake.output = func(prompt string) string {
		found := ids.FindAllStringSubmatch(prompt, -1)
		if len(found) < 2 {
			t.Fatalf("prompt carried fewer than two evidence blocks: %s", prompt)
		}
		return fmt.Sprintf(`{"note":"Stripe handles payments and refunds.","evidence":["%s","%s"]}`, found[0][1], found[1][1])
	}
	generatorFactory = func(string) (semantic.Generator, error) { return fake, nil }
	var queued struct {
		Proposal store.Consolidation `json:"proposal"`
		Queued   bool                `json:"queued"`
	}
	if err := json.Unmarshal(runBrain(t, path, "consolidate", "synthesize", "--query", "stripe", "--model", "m:1", "--json"), &queued); err != nil {
		t.Fatal(err)
	}
	if !queued.Queued || queued.Proposal.Kind != store.ConsolidationSynthesis || len(queued.Proposal.Payload.Evidence) != 2 || queued.Proposal.Payload.Note != "Stripe handles payments and refunds." {
		t.Fatalf("synthesis proposal: %+v", queued)
	}
	if len(fake.prompts) != 1 {
		t.Fatalf("model calls: %d", len(fake.prompts))
	}
	var applied map[string]any
	if err := json.Unmarshal(runBrain(t, path, "consolidate", "apply", queued.Proposal.ID), &applied); err != nil || applied["output_id"] == "" {
		t.Fatalf("apply: %v %v", applied, err)
	}
}

func TestConsolidateSynthesizeValidatesInputsBeforeOpeningDatabase(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "sub", "memory.db")
	for _, args := range [][]string{
		{"consolidate", "synthesize", "--query", "stripe", "--model", "bad model!", "--endpoint", "http://127.0.0.1:11434"},
		{"consolidate", "synthesize", "--query", "stripe", "--model", "m:1", "--endpoint", "https://remote.example.invalid"},
		{"consolidate", "synthesize", "--query", "stripe", "--model", "m:1", "--endpoint", "http://127.0.0.1:11434"},
	} {
		if err := runBrainError(t, missing, args...); err == nil {
			t.Fatalf("%v succeeded on missing DB or bad input", args)
		}
		if _, err := os.Stat(missing); !os.IsNotExist(err) {
			t.Fatalf("%v created empty DB file", args)
		}
	}
}
