package semantic

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestGenerateIsDeterministicSchemaBoundAndValidatesTheReply(t *testing.T) {
	schema := json.RawMessage(`{"type":"object"}`)
	var seen map[string]any
	provider := testOllama(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/generate" || r.Method != http.MethodPost {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		seen = map[string]any{}
		if err := json.NewDecoder(r.Body).Decode(&seen); err != nil {
			t.Error(err)
		}
		w.Write([]byte(`{"model":"m:1","response":"{\"claims\":[]}","done":true,"done_reason":"stop"}`))
	}))
	out, err := provider.Generate(context.Background(), "m:1", "extract", schema)
	if err != nil || out != `{"claims":[]}` {
		t.Fatalf("generate: %q %v", out, err)
	}
	options, _ := seen["options"].(map[string]any)
	if seen["stream"] != false || seen["model"] != "m:1" || options["temperature"] != float64(0) || options["num_ctx"] == nil || seen["format"] == nil {
		t.Fatalf("request was not deterministic and schema-bound: %+v", seen)
	}
	truncated := testOllama(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"model":"m:1","response":"{\"claims\":[","done":true,"done_reason":"length"}`))
	}))
	if _, err := truncated.Generate(context.Background(), "m:1", "extract", schema); !errors.Is(err, ErrCompletionTruncated) {
		t.Fatalf("truncated completion not reported distinctly: %v", err)
	}
	for _, body := range []string{
		`{"model":"other","response":"{}","done":true}`,
		`{"model":"m:1","response":"{}","done":false}`,
		`{"model":"m:1","response":"{}","done":true,"done_reason":"unload"}`,
		`{"model":"m:1","response":"` + strings.Repeat("x", MaxGenerateResponseBytes+1) + `","done":true}`,
		`not json`,
	} {
		provider := testOllama(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) }))
		if _, err := provider.Generate(context.Background(), "m:1", "extract", schema); err == nil {
			t.Errorf("accepted %.60s", body)
		}
	}
	for _, prompt := range []string{"", strings.Repeat("p", MaxGeneratePromptBytes+1), "bad \xff"} {
		if _, err := provider.Generate(context.Background(), "m:1", prompt, schema); err == nil {
			t.Errorf("accepted prompt of %d bytes", len(prompt))
		}
	}
	if _, err := provider.Generate(context.Background(), "m:1", "extract", json.RawMessage(`{`)); err == nil {
		t.Error("accepted an invalid schema")
	}
}

func TestOllamaGenerateDefersToCallerContextDeadline(t *testing.T) {
	provider, err := NewOllama("http://127.0.0.1:11434")
	if err != nil {
		t.Fatal(err)
	}
	defer provider.Close()
	if provider.client.Timeout != 0 {
		t.Fatalf("expected Ollama client wall timeout to be lifted for caller ctx control, got %s", provider.client.Timeout)
	}
	tr, ok := provider.client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", provider.client.Transport)
	}
	if tr.ResponseHeaderTimeout != 0 {
		t.Fatalf("expected ResponseHeaderTimeout to be lifted for non-streaming Generate, got %s", tr.ResponseHeaderTimeout)
	}
	if tr.TLSHandshakeTimeout <= 0 || tr.IdleConnTimeout <= 0 {
		t.Fatalf("expected sensible TLS/idle timeouts, got tls=%s idle=%s", tr.TLSHandshakeTimeout, tr.IdleConnTimeout)
	}
	// Verify caller context deadline governs Generate cancellation.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	slow := testOllama(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	// Use a blocking round-tripper that observes request context directly.
	slow.client.Transport = blockingRoundTripper{}
	if _, err := slow.Generate(ctx, "m:1", "extract", json.RawMessage(`{"type":"object"}`)); err == nil {
		t.Fatal("expected Generate to fail when caller context deadline expires")
	}

	// Verify Generate attaches a default deadline when the caller context has none.
	var sawDeadline bool
	inspect := testOllama(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	inspect.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		_, sawDeadline = req.Context().Deadline()
		return nil, errors.New("stop")
	})
	_, _ = inspect.Generate(context.Background(), "m:1", "extract", json.RawMessage(`{"type":"object"}`))
	if !sawDeadline {
		t.Fatal("Generate did not apply a default timeout when ctx had no deadline")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type blockingRoundTripper struct{}

func (blockingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	<-req.Context().Done()
	return nil, req.Context().Err()
}
