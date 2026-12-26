package redact

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// paritySet is testdata/redaction-parity.json, shared with trace-cli. Its cli
// outputs come from trace-cli's redactor at trace_cli_commit; brain records
// trace-brain's output where its supplement (supplement.go) masks more.
type paritySet struct {
	TraceCLICommit string `json:"trace_cli_commit"`
	RedactGoSHA256 string `json:"trace_cli_redact_go_sha256"`
	Vectors        []struct {
		Name         string   `json:"name"`
		Input        string   `json:"input"`
		PII          bool     `json:"pii"`
		Secrets      []string `json:"secrets"`
		BrainSecrets []string `json:"brain_secrets"`
		CLI          string   `json:"cli"`
		Brain        string   `json:"brain"`
	} `json:"vectors"`
}

func loadParitySet(t *testing.T) paritySet {
	t.Helper()
	data, err := os.ReadFile("testdata/redaction-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var set paritySet
	if err := json.Unmarshal(data, &set); err != nil {
		t.Fatal(err)
	}
	if len(set.Vectors) < 100 {
		t.Fatalf("parity corpus has only %d vectors", len(set.Vectors))
	}
	return set
}

// Every shared vector must redact exactly as trace-cli does, except where the
// corpus records trace-brain's stricter output, and no listed secret may
// survive. A rule changed in only one repository fails here or in trace-cli's
// copy of this corpus.
func TestParityCorpus(t *testing.T) {
	for _, v := range loadParitySet(t).Vectors {
		t.Run(v.Name, func(t *testing.T) {
			redactor := Redactor{PII: v.PII}
			once := redactor.Text(v.Input)
			want := v.CLI
			if v.Brain != "" {
				want = v.Brain
			}
			if got := Canonical(once); got != want {
				t.Fatalf("Text(%q) = %q; want %q (trace-cli: %q)", v.Input, got, want, v.CLI)
			}
			for _, secret := range append(append([]string{}, v.Secrets...), v.BrainSecrets...) {
				if strings.Contains(once, secret) {
					t.Fatalf("secret %q survived: %q", secret, once)
				}
			}
			if twice := redactor.Text(once); twice != once {
				t.Fatalf("redaction changed on a second pass: %q -> %q", once, twice)
			}
		})
	}
}

// redact.go is trace-cli's internal/redact/redact.go with Text and LineText
// routed through withSupplement. Pinning its hash makes a rule edited in only
// one repository fail the build: land the change in trace-cli, copy the file,
// regenerate the corpus and update the pin.
func TestParityRulesMatchTraceCLI(t *testing.T) {
	set := loadParitySet(t)
	data, err := os.ReadFile("redact.go")
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	const (
		localText, sharedText = "return r.withSupplement(s, false)", "return r.text(s, false)"
		localLine, sharedLine = "return r.withSupplement(s, true)", "return r.text(s, true)"
	)
	if bytes.Count(data, []byte(localText)) != 1 || bytes.Count(data, []byte(localLine)) != 1 {
		t.Fatalf("redact.go must call withSupplement once each from Text and LineText")
	}
	normalized := bytes.Replace(data, []byte(localText), []byte(sharedText), 1)
	normalized = bytes.Replace(normalized, []byte(localLine), []byte(sharedLine), 1)
	sum := sha256.Sum256(normalized)
	if got := hex.EncodeToString(sum[:]); got != set.RedactGoSHA256 {
		t.Fatalf("redact.go differs from the pinned CLI rules (sha256 %s, pinned %s, output vectors from %s); change redaction rules in both repositories", got, set.RedactGoSHA256, set.TraceCLICommit)
	}
}
