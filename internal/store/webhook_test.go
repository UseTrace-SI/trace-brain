package store

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func webhookRegistry(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("TRACE_HOME", t.TempDir())
}

func TestWebhookValidationAndRedirectRefusal(t *testing.T) {
	webhookRegistry(t)
	path := filepath.Join(t.TempDir(), "memory.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	key, err := WebhookDatabaseKey(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if _, err := AddWebhook(key, "http://example.com/hook", "sec", 1); err == nil {
		t.Fatal("expected non-loopback http webhook to be rejected")
	}
	if _, err := AddWebhook(key, "https://user:pass@example.com/hook", "sec", 1); err == nil {
		t.Fatal("expected webhook with userinfo to be rejected")
	}
	if _, err := AddWebhook(key, "http://169.254.169.254/latest/meta-data", "sec", 1); err == nil {
		t.Fatal("expected metadata IP webhook to be rejected")
	}

	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirector.Close()

	if _, err := AddWebhook(key, redirector.URL, "supersecret", 1); err != nil {
		t.Fatalf("loopback httptest URL should be accepted: %v", err)
	}
	hooks, err := ListWebhooks(key)
	if err != nil || len(hooks) != 1 {
		t.Fatalf("registry: %v %v", hooks, err)
	}
	AttachWebhooks(db, hooks)
	defer DetachWebhooks(db)
	if err := Remember(ctx, db, "m1", "project", "hello", "manual", time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("webhook client followed redirect!")
	}
}

// Registrations live in a private user-level file, never in the database,
// so a copied database delivers nowhere.
func TestWebhooksStayOutOfTheDatabase(t *testing.T) {
	webhookRegistry(t)
	dir := t.TempDir()
	path := filepath.Join(dir, ".trace-brain", "memory.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	key, err := WebhookDatabaseKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AddWebhook(key, "https://hooks.example.invalid/brain", "signing-secret-value", 1); err != nil {
		t.Fatal(err)
	}
	legacy, err := ListLegacyWebhooks(context.Background(), db)
	if err != nil || len(legacy) != 0 {
		t.Fatalf("registration written to the database: %v %v", legacy, err)
	}
	db.Close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "hooks.example.invalid") || strings.Contains(string(data), "signing-secret-value") {
		t.Fatal("database file contains the webhook")
	}
	config, err := WebhookConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(config)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("registry mode %v", info.Mode().Perm())
	}
	copied := filepath.Join(t.TempDir(), "copy", "memory.db")
	if err := os.MkdirAll(filepath.Dir(copied), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copied, data, 0o600); err != nil {
		t.Fatal(err)
	}
	copyKey, err := WebhookDatabaseKey(copied)
	if err != nil {
		t.Fatal(err)
	}
	if hooks, err := ListWebhooks(copyKey); err != nil || len(hooks) != 0 {
		t.Fatalf("copied database has webhooks: %v %v", hooks, err)
	}
	if hooks, err := ListWebhooks(key); err != nil || len(hooks) != 1 {
		t.Fatalf("original registration lost: %v %v", hooks, err)
	}
	if removed, err := RemoveWebhook(key, "https://hooks.example.invalid/brain"); err != nil || !removed {
		t.Fatalf("remove: %v %v", removed, err)
	}
}

// Every string of an event is redacted again before delivery.
func TestWebhookPayloadsAreRedacted(t *testing.T) {
	webhookRegistry(t)
	db, err := Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	bodies := make(chan string, 4)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies <- string(body)
	}))
	defer target.Close()
	AttachWebhooks(db, []Webhook{{ID: "wh-test", URL: target.URL, Secret: "s", CreatedAt: 1}})
	defer DetachWebhooks(db)
	DispatchEvent(context.Background(), db, "memory.added", map[string]any{"content": "cache redis://:pw4redis9@cache.example.invalid", "nested": map[string]any{"list": []any{"API_TOKEN=abcdefghijklmnopqrstuvwxyz012345"}}})
	select {
	case body := <-bodies:
		if strings.Contains(body, "pw4redis9") || strings.Contains(body, "abcdefghijklmnopqrstuvwxyz012345") || !strings.Contains(body, "redacted") {
			t.Fatalf("payload not redacted: %s", body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no delivery")
	}
}

// Rows an older release stored are never delivered to, and move to the
// registry only when asked.
func TestLegacyWebhookRowsAreInertAndMovable(t *testing.T) {
	webhookRegistry(t)
	path := filepath.Join(t.TempDir(), "memory.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer target.Close()
	if _, err := db.Exec("INSERT INTO webhooks(id,url,secret,created_at) VALUES('wh-old',?,'old-secret',1),('wh-bad','http://169.254.169.254/x','s',2)", target.URL); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := Remember(ctx, db, "m1", "project", "hello", "manual", 1); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 0 {
		t.Fatal("a legacy database row received an event")
	}
	key, err := WebhookDatabaseKey(path)
	if err != nil {
		t.Fatal(err)
	}
	moved, err := MoveLegacyWebhooks(ctx, db, key)
	if err != nil || len(moved) != 1 || moved[0].ID != "wh-old" {
		t.Fatalf("moved %v %v", moved, err)
	}
	if legacy, err := ListLegacyWebhooks(ctx, db); err != nil || len(legacy) != 0 {
		t.Fatalf("legacy rows left: %v %v", legacy, err)
	}
	if hooks, err := ListWebhooks(key); err != nil || len(hooks) != 1 || hooks[0].Secret != "old-secret" {
		t.Fatalf("registry %v %v", hooks, err)
	}
}
