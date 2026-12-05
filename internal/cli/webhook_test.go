package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-brain/internal/store"
)

func TestRedactWebhookHidesSecretAndCredentials(t *testing.T) {
	h := store.Webhook{ID: "wh-abc", URL: "https://user:pass@example.invalid/hook?token=secret", Secret: "super-secret-value", CreatedAt: 1}
	b, err := json.Marshal(redactWebhook(h))
	if err != nil {
		t.Fatal(err)
	}
	out := string(b)
	if strings.Contains(out, "super-secret-value") || strings.Contains(out, "super") {
		t.Fatalf("secret or prefix leaked in CLI output: %s", out)
	}
	if strings.Contains(out, "pass") || strings.Contains(out, "token=secret") {
		t.Fatalf("URL credentials/query leaked in CLI output: %s", out)
	}
	if !strings.Contains(out, "[redacted]") {
		t.Fatalf("expected [redacted] placeholder, got %s", out)
	}
}

func TestWebhookListDoesNotCreateMissingDatabase(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.db")
	cmd := newRoot()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--db", missing, "webhook", "list"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("webhook list on missing DB failed: %v", err)
	}
	if strings.TrimSpace(out.String()) != "[]" {
		t.Fatalf("expected empty JSON array, got %q", out.String())
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("webhook list created missing DB file")
	}
}
