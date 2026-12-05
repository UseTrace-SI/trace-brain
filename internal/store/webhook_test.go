package store

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestWebhookValidationAndRedirectRefusal(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()

	if _, err := AddWebhook(ctx, db, "http://example.com/hook", "sec", 1); err == nil {
		t.Fatal("expected non-loopback http webhook to be rejected")
	}
	if _, err := AddWebhook(ctx, db, "https://user:pass@example.com/hook", "sec", 1); err == nil {
		t.Fatal("expected webhook with userinfo to be rejected")
	}
	if _, err := AddWebhook(ctx, db, "http://169.254.169.254/latest/meta-data", "sec", 1); err == nil {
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

	if _, err := AddWebhook(ctx, db, redirector.URL, "supersecret", 1); err != nil {
		t.Fatalf("loopback httptest URL should be accepted: %v", err)
	}
	if err := Remember(ctx, db, "m1", "project", "hello", "manual", time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("webhook client followed redirect!")
	}
}
