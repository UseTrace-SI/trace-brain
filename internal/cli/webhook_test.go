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

func TestWebhookAddRequiresEgressConsentAndCopiesCarryNone(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("TRACE_HOME", t.TempDir())
	dir := filepath.Join(t.TempDir(), ".trace-brain")
	database := filepath.Join(dir, "memory.db")
	run := func(args ...string) (string, error) {
		var out, errOut bytes.Buffer
		cmd := newRoot()
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		cmd.SetArgs(append([]string{"--db", database}, args...))
		err := cmd.Execute()
		return out.String() + errOut.String(), err
	}
	out, err := run("webhook", "add", "https://hooks.example.invalid/brain", "--secret", "signing-secret")
	if err == nil || !strings.Contains(out, "--allow-egress") || !strings.Contains(out, "hooks.example.invalid") {
		t.Fatalf("add without --allow-egress: %v %q", err, out)
	}
	out, err = run("webhook", "add", "https://hooks.example.invalid/brain", "--secret", "signing-secret", "--allow-egress")
	if err != nil || !strings.Contains(out, "will be sent to hooks.example.invalid") || strings.Contains(out, "signing-secret") {
		t.Fatalf("add: %v %q", err, out)
	}
	out, err = run("webhook", "list")
	if err != nil || !strings.Contains(out, "hooks.example.invalid") {
		t.Fatalf("list: %v %q", err, out)
	}
	// cp -r .trace-brain elsewhere: the copy lists no webhooks.
	copyDir := filepath.Join(t.TempDir(), "x")
	if err := os.MkdirAll(copyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(copyDir, entry.Name()), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	database = filepath.Join(copyDir, "memory.db")
	out, err = run("webhook", "list")
	if err != nil || strings.TrimSpace(out) != "[]" {
		t.Fatalf("copied database lists webhooks: %v %q", err, out)
	}
}

func TestWebhookHelpDescribesEgress(t *testing.T) {
	var out bytes.Buffer
	cmd := newRoot()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"webhook", "--help"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"send data off this machine", "--allow-egress", "never stored in the repository's memory"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("webhook help lacks %q:\n%s", want, &out)
		}
	}
}

func TestWebhookAddSupportsSecretEnvAndSecretStdin(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("TRACE_HOME", t.TempDir())
	t.Setenv("TEST_WEBHOOK_HMAC_SECRET", "env-secret-value")
	database := filepath.Join(t.TempDir(), "memory.db")

	run := func(stdin string, args ...string) (string, error) {
		var out, errOut bytes.Buffer
		cmd := newRoot()
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		if stdin != "" {
			cmd.SetIn(strings.NewReader(stdin))
		}
		cmd.SetArgs(append([]string{"--db", database}, args...))
		err := cmd.Execute()
		return out.String() + errOut.String(), err
	}
	// Missing secret flag fails clearly.
	if _, err := run("", "webhook", "add", "https://hooks.example.invalid/a", "--allow-egress"); err == nil {
		t.Fatal("expected error when no secret source is provided")
	}
	// Conflicting secret flags fail clearly.
	if _, err := run("", "webhook", "add", "https://hooks.example.invalid/a", "--secret", "x", "--secret-env", "TEST_WEBHOOK_HMAC_SECRET", "--allow-egress"); err == nil {
		t.Fatal("expected error when multiple secret flags are passed")
	}
	// --secret-env succeeds without echoing the secret.
	out, err := run("", "webhook", "add", "https://hooks.example.invalid/env", "--secret-env", "TEST_WEBHOOK_HMAC_SECRET", "--allow-egress")
	if err != nil || strings.Contains(out, "env-secret-value") {
		t.Fatalf("--secret-env failed or leaked secret: %v %q", err, out)
	}
	// --secret-stdin succeeds without echoing the secret.
	out, err = run("stdin-secret-value\n", "webhook", "add", "https://hooks.example.invalid/stdin", "--secret-stdin", "--allow-egress")
	if err != nil || strings.Contains(out, "stdin-secret-value") {
		t.Fatalf("--secret-stdin failed or leaked secret: %v %q", err, out)
	}
	key, err := store.WebhookDatabaseKey(database)
	if err != nil {
		t.Fatal(err)
	}
	hooks, err := store.ListWebhooks(key)
	if err != nil || len(hooks) != 2 {
		t.Fatalf("expected 2 stored webhooks, got %d (%v)", len(hooks), err)
	}
	if hooks[0].Secret != "env-secret-value" || hooks[1].Secret != "stdin-secret-value" {
		t.Fatalf("stored secrets did not match env/stdin inputs: %+v", hooks)
	}
}

func TestWebhookAddAndMigrateDoNotCreateEmptyDatabaseOnInvalidOrMissingInput(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("TRACE_HOME", t.TempDir())
	missing := filepath.Join(t.TempDir(), "sub", "memory.db")
	for _, args := range [][]string{
		{"webhook", "add", "http://example.com/hook", "--secret", "s", "--allow-egress"},
		{"webhook", "add", "https://169.254.169.254/latest", "--secret", "s", "--allow-egress"},
		{"webhook", "migrate", "--allow-egress"},
	} {
		var out bytes.Buffer
		cmd := newRoot()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"--db", missing}, args...))
		if err := cmd.Execute(); err == nil {
			t.Fatalf("%v succeeded unexpectedly", args)
		}
		if _, err := os.Stat(missing); !os.IsNotExist(err) {
			t.Fatalf("%v created empty database %s", args, missing)
		}
		if _, err := os.Stat(filepath.Dir(missing)); !os.IsNotExist(err) {
			t.Fatalf("%v created empty database directory", args)
		}
	}
}
