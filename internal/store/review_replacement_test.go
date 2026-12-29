package store

import (
	"context"
	"testing"

	"github.com/UseTrace-SI/trace-brain/internal/extract"
)

func TestReviewReplacementGuardSurvivesExtraction(t *testing.T) {
	for _, tc := range []struct {
		later, kind string
		requested   bool
	}{
		{"Please use SAML instead of LDAP for login.", "change", true},
		{"Use SAML rather than LDAP for login.", "change", true},
		{"Please switch from LDAP to SAML for login.", "change", true},
		{"Migrate from LDAP to SAML for login. Only for tests.", "exception", true},
		{"Please use SAML instead of OIDC for login.", "", false},
		{"Use SAML instead of LDAP for payroll.", "", false},
		{"Do not switch from LDAP to SAML for login.", "", false},
		{"Switch from LDAP to SAML or OIDC for login.", "", false},
		{"Move from LDAP to SAML for login?", "", false},
		{"For login, we now use SAML.", "change", false},
		{"For login, we switched from LDAP to SAML.", "change", false},
		{"Login now uses SAML.", "change", false},
		{"Login moved from LDAP to SAML.", "change", false},
		{"Login moved from OIDC to SAML.", "", false},
		{"For login, we now use SAML. Only for training.", "exception", false},
	} {
		t.Run(tc.later, func(t *testing.T) {
			db := consolidationDB(t)
			seedNote(t, db, "first", "We use LDAP for login.", 10)
			seedNote(t, db, "next", tc.later, 20)
			for _, indexed := range []bool{false, true} {
				if indexed {
					extractAll(t, db, 100)
				}
				p := previewAt(t, db, PreviewOptions{})
				if tc.kind == "" {
					if p.Total != 0 {
						t.Fatalf("indexed=%v unexpected comparison %+v", indexed, p)
					}
					continue
				}
				if p.Total != 1 || p.Items[0].Kind != tc.kind {
					t.Fatalf("indexed=%v %+v", indexed, p)
				}
				a, b := p.Items[0].Earlier, p.Items[0].Later
				if a.Requested || a.Object != "ldap" || b.Object != "saml" || b.Quote != tc.later ||
					b.Subject != "login" || b.Requested != tc.requested || b.Origin != "suggested" || b.FactID != "" {
					t.Fatalf("indexed=%v %+v", indexed, p.Items)
				}
			}
			if len(pendingProposals(t, db)) != 0 {
				t.Fatal("review created a proposal")
			}
			if tc.requested {
				var count int
				if err := db.QueryRow("SELECT count(*) FROM facts WHERE evidence_id='next'").Scan(&count); err != nil || count != 0 {
					t.Fatalf("unexpected facts %d %v", count, err)
				}
			}
		})
	}
}

func TestReviewLegacyRequestDoesNotBecomeADecision(t *testing.T) {
	ctx := context.Background()
	db := consolidationDB(t)
	seedNote(t, db, "old", "We use LDAP for login.", 10)
	extractAll(t, db, 15)
	const note = "Please use SAML instead of OIDC for login."
	seedNote(t, db, "ask", note, 20)
	// Recreate the specific interpretation made by the previous rules,
	// retaining original source times and provenance.
	prior := ExtractorID{Kind: ExtractorRules, Version: "rules-v1"}
	pending, err := PendingExtraction(ctx, db, prior, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	found := false
	for _, mem := range pending {
		if mem.ID != "ask" {
			continue
		}
		report, err := ApplyExtraction(ctx, tx, mem, prior, []extract.Claim{{Subject: "login", Predicate: extract.Uses, Object: "saml", Quote: note, Exclusive: true}}, 30)
		if err != nil || report.Added != 1 {
			t.Fatalf("legacy fixture %+v %v", report, err)
		}
		found = true
	}
	if !found {
		t.Fatal("missing legacy memory")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if p := previewAt(t, db, PreviewOptions{}); p.Total != 0 {
		t.Fatalf("old request appeared in review %+v", p)
	}
	// The read-only preview must leave the historical row alone.
	var rows int
	if err := db.QueryRow("SELECT count(*) FROM facts WHERE evidence_id='ask' AND retracted_at IS NULL").Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("preview wrote history %d %v", rows, err)
	}
	if report := extractAll(t, db, 60); report.Retracted != 1 || report.Added != 0 {
		t.Fatalf("unexpected reconciliation %+v", report)
	}
	if report := extractAll(t, db, 70); report.Memories != 0 || report.Retracted != 0 {
		t.Fatalf("not idempotent %+v", report)
	}
	if p := previewAt(t, db, PreviewOptions{}); p.Total != 0 {
		t.Fatalf("review revived a retracted fact %+v", p)
	}
	var quote string
	if err := db.QueryRow("SELECT content FROM memories WHERE id='ask'").Scan(&quote); err != nil || quote != note {
		t.Fatalf("edited the note %q %v", quote, err)
	}
}

func TestReviewRequestNeverSuppliesALaterBaseline(t *testing.T) {
	db := consolidationDB(t)
	seedNote(t, db, "start", "We use MySQL for storage.", 10)
	seedNote(t, db, "ask", "Migrate from MySQL to SQLite for storage.", 20)
	seedNote(t, db, "wrong", "Switch from SQLite to Redis for storage.", 30)
	seedNote(t, db, "final", "For storage, we now use PostgreSQL.", 40)
	for _, indexed := range []bool{false, true} {
		if indexed {
			extractAll(t, db, 300)
		}
		got := previewAt(t, db, PreviewOptions{})
		// A batch can assign the old fact the same recorded time in
		// both comparisons. Check source identities independently of order.
		want := map[string]bool{"ask": true, "final": false}
		for _, item := range got.Items {
			request, ok := want[item.Later.MemoryID]
			if !ok || item.Earlier.MemoryID != "start" || item.Earlier.Requested || item.Later.Requested != request {
				t.Fatalf("indexed=%v %+v", indexed, item)
			}
			delete(want, item.Later.MemoryID)
		}
		if got.Total != 2 || len(want) != 0 {
			t.Fatalf("indexed=%v %+v", indexed, got)
		}
	}
}
