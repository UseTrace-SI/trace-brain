package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-brain/internal/store"
)

func TestRedactWebhookHidesSecret(t *testing.T) {
	h := store.Webhook{ID: "wh-abc", URL: "https://example.invalid/hook", Secret: "super-secret-value", CreatedAt: 1}
	b, err := json.Marshal(redactWebhook(h))
	if err != nil {
		t.Fatal(err)
	}
	out := string(b)
	if strings.Contains(out, "super-secret-value") {
		t.Fatalf("secret leaked in CLI output: %s", out)
	}
	if !strings.Contains(out, "sup") {
		t.Fatalf("expected redacted preview, got %s", out)
	}
}
