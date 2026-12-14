package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/store"
)

func TestReviewFactsUseRecordedCutoffAndCapturedProjectEvidence(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path, mine, other := filepath.Join(dir, "memory.db"), filepath.Join(dir, "trace.db"), filepath.Join(dir, "other.db")
	for _, file := range []string{mine, other} {
		if err := os.WriteFile(file, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	mine, err := filepath.EvalSymlinks(mine)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	remember := func(id, scope, source, origin string) {
		t.Helper()
		if err := store.Remember(ctx, db, id, scope, "private snapshot for "+id, source, 100); err != nil {
			t.Fatal(err)
		}
		if origin != "" {
			if _, err := db.Exec(`INSERT INTO memory_imports(source_db,source,entity_kind,entity_id,fingerprint,memory_id)
				VALUES(?,'trace-import','turns',?,'fixture',?)`, origin, id, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	assert := func(memory, object string, from, recorded int64) store.Fact {
		t.Helper()
		fact, err := store.AssertFact(ctx, db, store.Fact{Scope: "project", Subject: "storage", Predicate: "uses", Object: object, EvidenceID: memory, ValidFrom: from}, recorded)
		if err != nil {
			t.Fatal(err)
		}
		return fact
	}
	remember("local", "project", "manual", "")
	remember("imported", "turns", "trace-import", mine)
	remember("unrelated", "turns", "trace-import", other)
	remember("global", "global", "manual", "")
	old := assert("local", "SQLite", 1000, 1000)
	good := assert("imported", "WAL", 1200, 1200)
	assert("local", "future-known", 500, 5000)
	assert("local", "future-valid", 5000, 1500)
	assert("unrelated", "foreign-project", 1000, 1000)
	assert("global", "global-only", 1000, 1000)
	broken := assert("local", "altered-capture", 1000, 1000)
	legacy := assert("local", "legacy-predicate", 1000, 1000)
	const secret = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	if err := store.RetractFact(ctx, db, old.ID, 3000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE memories SET content='edited source' WHERE id='local'"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE facts SET evidence_hash='mismatched' WHERE id=?", broken.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE facts SET predicate=? WHERE id=?", secret, legacy.ID); err != nil {
		t.Fatal(err)
	}

	read := func(asOf int64, extra ...string) reviewFactsReport {
		t.Helper()
		args := []string{"facts", "review", "--query", "storage sqlite", "--as-of", time.UnixMilli(asOf).UTC().Format(time.RFC3339Nano)}
		data := runBrain(t, path, append(args, extra...)...)
		var report reviewFactsReport
		if strings.Contains(string(data), "private snapshot") || strings.Contains(string(data), "edited source") || strings.Contains(string(data), secret) {
			t.Fatalf("raw memory escaped the evidence contract: %s", data)
		}
		if err := json.Unmarshal(data, &report); err != nil || report.Status != "ready" || report.AsOf != asOf || report.EvidenceCheck != "assertion_capture_hash" {
			t.Fatalf("unexpected evidence report: %v %s", err, data)
		}
		return report
	}
	before := read(2000, "--trace-db", mine)
	if len(before.Claims) != 2 || before.Claims[0].ID != old.ID || before.Claims[1].ID != good.ID || before.TraceDB != mine {
		t.Fatalf("rank, scope or recorded cutoff was wrong: %+v", before)
	}
	if after := read(3000, "--trace-db", mine); len(after.Claims) != 1 || after.Claims[0].ID != good.ID {
		t.Fatalf("retraction was not effective at the cutoff: %+v", after)
	}
	if manual := read(2000); len(manual.Claims) != 1 || manual.Claims[0].ID != old.ID {
		t.Fatalf("unselected Trace imports were included: %+v", manual)
	}
	nonASCII := assert("local", "Écriture", 3100, 3100)
	localized := runBrain(t, path, "facts", "review", "--query", "Écriture", "--as-of", time.UnixMilli(3500).UTC().Format(time.RFC3339Nano))
	if !strings.Contains(string(localized), nonASCII.ID) {
		t.Fatalf("literal Unicode query lost its match: %s", localized)
	}
	for i := range store.MaxReviewFacts + 1 {
		assert("local", fmt.Sprintf("storage fixture %d", i), 0, int64(4000+i))
	}
	if bounded := read(4500, "--trace-db", mine); len(bounded.Claims) != store.MaxReviewFacts || !bounded.Truncated {
		t.Fatalf("review facts did not report their result cap: %+v", bounded)
	}
	missing := filepath.Join(dir, "uninitialized", "memory.db")
	out := runBrain(t, missing, "facts", "review", "--query", "storage", "--as-of", "2024-01-01T00:00:00Z")
	if !strings.Contains(string(out), `"status":"missing_index"`) {
		t.Fatalf("missing index response: %s", out)
	}
	if _, err := os.Stat(filepath.Dir(missing)); !os.IsNotExist(err) {
		t.Fatalf("read created Brain state: %v", err)
	}
}

func TestReviewFactsRankWholeWordsAcrossTemporalCutoffs(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "memory.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Remember(ctx, db, "manual", "project", "storage decision fixture", "manual", 100); err != nil {
		t.Fatal(err)
	}
	assert := func(object string, from, until, recorded int64) string {
		t.Helper()
		input := store.Fact{Scope: "project", Subject: "storage", Predicate: "uses", Object: object, EvidenceID: "manual", ValidFrom: from}
		if until != 0 {
			input.ValidTo = &until
		}
		fact, err := store.AssertFact(ctx, db, input, recorded)
		if err != nil {
			t.Fatal(err)
		}
		return fact.ID
	}
	old := assert("WAL archives", 1000, 3000, 1000)
	current := assert("WAL rotation schedule", 3000, 5000, 2000)
	late := assert("WAL rotation delayed correction", 3000, 0, 5000)
	localized := assert("Écriture", 1000, 0, 1000)
	for i := range 205 {
		assert(fmt.Sprintf("firewall rotations rollout %d", i), 1000, 0, int64(1500+i))
	}
	read := func(query string, asOf int64) reviewFactsReport {
		t.Helper()
		data := runBrain(t, path, "facts", "review", "--query", query, "--as-of", time.UnixMilli(asOf).UTC().Format(time.RFC3339Nano))
		var report reviewFactsReport
		if err := json.Unmarshal(data, &report); err != nil || report.Status != "ready" {
			t.Fatalf("unexpected evidence report: %v %s", err, data)
		}
		return report
	}
	for _, tc := range []struct {
		asOf int64
		want string
	}{{2999, old}, {3000, current}, {4999, current}, {5000, late}} {
		t.Run(fmt.Sprint(tc.asOf), func(t *testing.T) {
			report := read("WAL rotation", tc.asOf)
			if len(report.Claims) != store.MaxReviewFacts || !report.Truncated || report.Claims[0].ID != tc.want {
				t.Fatalf("want %s first and a bounded result, got %+v", tc.want, report)
			}
			for _, claim := range report.Claims[1:] {
				if !strings.HasPrefix(claim.Object, "firewall rotations") {
					t.Fatalf("returned a claim outside its temporal cutoff: %+v", claim)
				}
			}
		})
	}
	if report := read("éCRITURE", 3000); len(report.Claims) != 1 || report.Claims[0].ID != localized {
		t.Fatalf("Unicode whole-word match lost: %+v", report)
	}
}

func TestReviewFactsSeparateValidityFromRecordedCutoff(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "memory.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Remember(ctx, db, "policy", "project", "retention decision evidence", "manual", 500); err != nil {
		t.Fatal(err)
	}
	assert := func(value string, from, to, recorded int64) string {
		t.Helper()
		claim := store.Fact{Scope: "project", Subject: "retention", Predicate: "requires", Object: value, EvidenceID: "policy", ValidFrom: from}
		if to != 0 {
			claim.ValidTo = &to
		}
		fact, err := store.AssertFact(ctx, db, claim, recorded)
		if err != nil {
			t.Fatal(err)
		}
		return fact.ID
	}
	current := assert("thirty days", 1000, 5000, 1000)
	planned := assert("ninety days", 5000, 10000, 2000)
	replacement := assert("sixty days", 5000, 0, 4200)
	lateCapture := assert("newly verified policy", 5000, 0, 2500)
	// Simulate an on-disk capture timestamp later than the original assertion.
	if _, err := db.Exec("DROP TRIGGER fact_evidence_immutable"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE fact_evidence SET captured_at=4990 WHERE fact_id=?", lateCapture); err != nil {
		t.Fatal(err)
	}
	if err := store.RetractFact(ctx, db, planned, 4100); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		known, valid int64
		want         string
	}{
		{4000, 4999, current}, {4000, 5000, planned}, {4099, 5000, planned}, {4100, 5000, ""},
		{4200, 5000, replacement}, {4600, 5000, replacement}, {6000, 4999, current},
	} {
		t.Run(fmt.Sprintf("known_%d_valid_%d", tc.known, tc.valid), func(t *testing.T) {
			data := runBrain(t, path, "facts", "review", "--query", "retention",
				"--as-of", time.UnixMilli(tc.known).UTC().Format(time.RFC3339Nano),
				"--valid-at", time.UnixMilli(tc.valid).UTC().Format(time.RFC3339Nano))
			var report reviewFactsReport
			if err := json.Unmarshal(data, &report); err != nil || report.AsOf != tc.known || report.ValidAt == nil || *report.ValidAt != tc.valid {
				t.Fatalf("incorrect review times: %v %s", err, data)
			}
			if tc.want == "" {
				if len(report.Claims) != 0 {
					t.Fatalf("ineligible decision was included: %+v", report.Claims)
				}
			} else if len(report.Claims) != 1 || report.Claims[0].ID != tc.want {
				t.Fatalf("want only %s, got %+v", tc.want, report.Claims)
			}
		})
	}
}

func TestRegressionReviewFactsRedactSubjectAndObjectOnRead(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "memory.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Remember(ctx, db, "ev1", "project", "storage note", "manual", 100); err != nil {
		t.Fatal(err)
	}
	fact, err := store.AssertFact(ctx, db, store.Fact{
		Scope: "project", Subject: "storage", Predicate: "uses", Object: "sqlite",
		EvidenceID: "ev1", ValidFrom: 1000,
	}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	secret := "ghp_abcdefghijklmnopqrstuvwxyz123456"
	// Emulate a legacy row with unredacted secrets in both subject and object.
	if _, err := db.Exec("UPDATE facts SET subject=?, object=? WHERE id=?",
		"storage "+secret, "sqlite "+secret, fact.ID); err != nil {
		t.Fatal(err)
	}
	data := runBrain(t, path, "facts", "review", "--query", "storage", "--as-of", time.UnixMilli(2000).UTC().Format(time.RFC3339Nano))
	if strings.Contains(string(data), secret) {
		t.Fatalf("facts review leaked unredacted subject/object secret: %s", data)
	}
	var report reviewFactsReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Claims) != 1 || !strings.Contains(report.Claims[0].Subject, "redacted:") || !strings.Contains(report.Claims[0].Object, "redacted:") {
		t.Fatalf("expected redacted subject and object in review claim: %+v", report.Claims)
	}
}
