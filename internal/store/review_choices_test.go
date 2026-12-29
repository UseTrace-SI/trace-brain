package store

import (
	"context"
	"strings"
	"testing"
)

func TestPreviewRoleChangesWithoutWritingFacts(t *testing.T) {
	for _, tc := range []struct {
		old, next, before, after string
		requested                bool
	}{
		{"We use Flynn for deployment.", "Our deployment provider is now Heroku.", "flynn", "heroku", false},
		{"We use Quartz for scheduling.", "Scheduling has moved to Agenda.", "quartz", "agenda", false},
		{"Our code formatter is YAPF.", "Replace YAPF with Autopep8 for code formatting.", "yapf", "autopep8", true},
	} {
		t.Run(tc.before, func(t *testing.T) {
			db := consolidationDB(t)
			seedNote(t, db, "first", tc.old, 10)
			seedNote(t, db, "next", tc.next, 20)
			for _, indexed := range []bool{false, true} {
				if indexed {
					extractAll(t, db, 300)
				}
				p := previewAt(t, db, PreviewOptions{Since: 20})
				if p.Total != 1 || p.Items[0].Kind != "change" {
					t.Fatalf("indexed=%v: %+v", indexed, p)
				}
				pair := p.Items[0]
				if pair.Earlier.Object != tc.before || pair.Later.Object != tc.after ||
					pair.Earlier.Quote != tc.old || pair.Later.Quote != tc.next ||
					pair.Later.Origin != "suggested" || pair.Later.FactID != "" ||
					pair.Earlier.MemoryID != "first" || pair.Later.MemoryID != "next" ||
					pair.Earlier.Requested || pair.Later.Requested != tc.requested ||
					strings.Contains(pair.Reason, "request") != tc.requested {
					t.Fatalf("indexed=%v: %+v", indexed, pair)
				}
				if p := previewAt(t, db, PreviewOptions{Since: 301}); p.Total != 0 {
					t.Fatalf("stale result %+v", p)
				}
				if got := pendingProposals(t, db); len(got) != 0 {
					t.Fatalf("unexpected proposal %+v", got)
				}
			}
			var facts int
			if err := db.QueryRow("SELECT count(*) FROM facts WHERE evidence_id='next'").Scan(&facts); err != nil || facts != 0 {
				t.Fatalf("unexpected stored choice: %d %v", facts, err)
			}
		})
	}
}

func TestPreviewRequestIsNotTheNewChoice(t *testing.T) {
	db := consolidationDB(t)
	seedNote(t, db, "old", "Our formatter is Prettier.", 10)
	seedNote(t, db, "initial", "Replace Prettier with Biome for formatting.", 20)
	seedNote(t, db, "unrelated", "Replace Biome with Ruff for formatting.", 30)
	seedNote(t, db, "later", "Our formatter is now Dprint.", 40)
	extractAll(t, db, 100)
	got := previewAt(t, db, PreviewOptions{})
	if got.Total != 2 || got.Items[0].Earlier.MemoryID != "old" || got.Items[0].Later.MemoryID != "later" ||
		got.Items[1].Earlier.MemoryID != "old" || got.Items[1].Later.MemoryID != "initial" {
		t.Fatalf("a request became evidence of a completed choice: %+v", got)
	}
	if p := previewAt(t, db, PreviewOptions{Since: 30}); p.Total != 1 || p.Items[0].Earlier.MemoryID != "old" {
		t.Fatalf("wrong earlier evidence %+v", p)
	}
}

func TestPreviewNewPhrasingRespectsPriorEvidence(t *testing.T) {
	db := consolidationDB(t)
	seedNote(t, db, "a", "We use Monit for monitoring.", 100)
	seedNote(t, db, "b", "Monitoring has moved to Sensu.", 200)
	extractAll(t, db, 350)
	p := previewAt(t, db, PreviewOptions{})
	if p.Total != 1 || p.Items[0].Earlier.FactID == "" {
		t.Fatalf("missing pair %+v", p)
	}
	for _, change := range []string{
		"claims=1", "extractor='other'", "version='unknown'", "content_hash='different'", "extracted_at=1200",
	} {
		if _, err := db.Exec("UPDATE fact_extraction_state SET " + change + " WHERE memory_id='b'"); err != nil {
			t.Fatal(err)
		}
		if q := previewAt(t, db, PreviewOptions{}); q.Total != 0 {
			t.Fatalf("%s revived a choice: %+v", change, q)
		}
		if _, err := db.Exec("DELETE FROM fact_extraction_state WHERE memory_id='b'"); err != nil {
			t.Fatal(err)
		}
		extractAll(t, db, 350)
	}
	if err := RetractFact(context.Background(), db, p.Items[0].Earlier.FactID, 360); err != nil {
		t.Fatal(err)
	}
	if q := previewAt(t, db, PreviewOptions{}); q.Total != 0 {
		t.Fatalf("revived retracted choice: %+v", q)
	}
}

func TestPreviewUnclearReplacementAndIndependentSubjects(t *testing.T) {
	for _, note := range []string{
		"Replace Other with Gleam for processing.", "Replace Rust with Gleam for testing.",
		"Processing may move to Gleam.", "We should replace Rust with Gleam for processing.",
		"Our processing provider is now Rust.", "Has processing moved to Gleam?",
		"Processing has moved to Friday.", "Our processing provider is now offline.",
		"Processing has moved to lib/core.go.", "Processing has moved to Gleam or Elixir.",
		"Processing has not moved to Gleam.", "Processing has moved to Gleam. This is a proposal.",
	} {
		t.Run(note, func(t *testing.T) {
			db := consolidationDB(t)
			seedNote(t, db, "a", "We use Rust for processing.", 10)
			seedNote(t, db, "b", note, 20)
			if p := previewAt(t, db, PreviewOptions{}); p.Total != 0 {
				t.Fatalf("misleading comparison %+v", p)
			}
		})
	}
}

func TestPreviewRoleQualifierAndAmbiguousDate(t *testing.T) {
	db := consolidationDB(t)
	seedNote(t, db, "x", "Our formatter is Biome.", 10)
	seedNote(t, db, "y", "Replace Biome with Dprint for formatting. Only for local use.", 20)
	seedNote(t, db, "a", "We use Mocha for tests.", 30)
	seedNote(t, db, "b", "Tests have moved to Jasmine.", 30)
	extractAll(t, db, 70)
	got := previewAt(t, db, PreviewOptions{})
	if got.Total != 2 || got.Items[0].Kind != "uncertain" || got.Items[1].Kind != "exception" ||
		!strings.Contains(got.Items[1].Later.Quote, "Only for local use.") {
		t.Fatalf("qualifier or timing lost %+v", got)
	}
}
