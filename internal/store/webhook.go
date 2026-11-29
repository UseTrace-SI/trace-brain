package store

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Webhook is a registered delivery target for signed brain-change events.
// Secret is retained for signing but never serialized.
type Webhook struct {
	ID        string `json:"id"`
	URL       string `json:"url"`
	Secret    string `json:"-"`
	CreatedAt int64  `json:"created_at"`
}

func newWebhookID() string {
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return fmt.Sprintf("wh-%d", time.Now().UnixNano())
	}
	return "wh-" + hex.EncodeToString(random[:])
}

func AddWebhook(ctx context.Context, db *sql.DB, rawURL, secret string, at int64) (Webhook, error) {
	rawURL = strings.TrimSpace(rawURL)
	secret = strings.TrimSpace(secret)
	if rawURL == "" {
		return Webhook{}, fmt.Errorf("webhook URL is required")
	}
	if secret == "" {
		return Webhook{}, fmt.Errorf("webhook secret is required")
	}
	if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
		return Webhook{}, fmt.Errorf("webhook URL must be http or https")
	}
	hook := Webhook{ID: newWebhookID(), URL: rawURL, Secret: secret, CreatedAt: at}
	if at <= 0 {
		hook.CreatedAt = time.Now().UnixMilli()
	}
	_, err := db.ExecContext(ctx, "INSERT INTO webhooks(id,url,secret,created_at) VALUES(?,?,?,?)", hook.ID, hook.URL, hook.Secret, hook.CreatedAt)
	if err != nil {
		return Webhook{}, err
	}
	return hook, nil
}

func ListWebhooks(ctx context.Context, db *sql.DB) ([]Webhook, error) {
	rows, err := db.QueryContext(ctx, "SELECT id,url,secret,created_at FROM webhooks ORDER BY created_at,id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hooks := []Webhook{}
	for rows.Next() {
		var h Webhook
		if err := rows.Scan(&h.ID, &h.URL, &h.Secret, &h.CreatedAt); err != nil {
			return nil, err
		}
		hooks = append(hooks, h)
	}
	return hooks, rows.Err()
}

func RemoveWebhook(ctx context.Context, db *sql.DB, idOrURL string) error {
	idOrURL = strings.TrimSpace(idOrURL)
	if idOrURL == "" {
		return fmt.Errorf("webhook id or URL is required")
	}
	res, err := db.ExecContext(ctx, "DELETE FROM webhooks WHERE id=? OR url=?", idOrURL, idOrURL)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("webhook not found")
	}
	return nil
}

// DispatchEvent POSTs a signed JSON payload to every registered webhook.
// Delivery is best-effort: failures are ignored so brain writes never fail
// because a remote endpoint is unavailable.
func DispatchEvent(ctx context.Context, db *sql.DB, event string, payload map[string]any) {
	hooks, err := ListWebhooks(ctx, db)
	if err != nil || len(hooks) == 0 {
		return
	}
	envelope := map[string]any{
		"event":     event,
		"type":      event,
		"timestamp": time.Now().UnixMilli(),
	}
	for k, v := range payload {
		envelope[k] = v
	}
	envelope["data"] = payload
	body, err := json.Marshal(envelope)
	if err != nil {
		return
	}
	for _, hook := range hooks {
		mac := hmac.New(sha256.New, []byte(hook.Secret))
		mac.Write(body)
		signature := "sha256=" + hex.EncodeToString(mac.Sum(nil))

		reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, hook.URL, bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Trace-Event", event)
			req.Header.Set("X-Trace-Signature", signature)
			req.Header.Set("X-Hub-Signature-256", signature)
			req.Header.Set("X-Signature", signature)
			client := &http.Client{Timeout: 5 * time.Second}
			resp, err := client.Do(req)
			if resp != nil {
				resp.Body.Close()
			}
			_ = err
		}
		cancel()
	}
}
