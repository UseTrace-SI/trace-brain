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
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxWebhooks = 16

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

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func isBlockedWebhookIP(ip net.IP, allowLoopback bool) bool {
	if ip == nil {
		return true
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if ip.IsLoopback() {
		return !allowLoopback
	}
	if ip.IsPrivate() {
		return true
	}
	// Block IPv4-mapped IPv6 private/link-local addresses as well.
	if v4 := ip.To4(); v4 != nil {
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return true
		}
	}
	return false
}

func validateWebhookURL(rawURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme == "" || u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("webhook URL must be valid http or https")
	}
	if u.User != nil {
		return "", fmt.Errorf("webhook URL must not include embedded credentials")
	}
	scheme := strings.ToLower(u.Scheme)
	loopback := isLoopbackHost(u.Hostname())
	if scheme != "https" && !(scheme == "http" && loopback) {
		return "", fmt.Errorf("webhook URL must use https (or loopback http)")
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && isBlockedWebhookIP(ip, loopback) {
		return "", fmt.Errorf("webhook URL host is not permitted")
	}
	return u.String(), nil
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
	cleanURL, err := validateWebhookURL(rawURL)
	if err != nil {
		return Webhook{}, err
	}
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM webhooks").Scan(&count); err != nil {
		return Webhook{}, err
	}
	if count >= maxWebhooks {
		return Webhook{}, fmt.Errorf("webhook limit (%d) reached", maxWebhooks)
	}
	hook := Webhook{ID: newWebhookID(), URL: cleanURL, Secret: secret, CreatedAt: at}
	if at <= 0 {
		hook.CreatedAt = time.Now().UnixMilli()
	}
	_, err = db.ExecContext(ctx, "INSERT INTO webhooks(id,url,secret,created_at) VALUES(?,?,?,?)", hook.ID, hook.URL, hook.Secret, hook.CreatedAt)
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

func webhookHTTPClient(allowLoopback bool, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: min(timeout, 500*time.Millisecond)}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil || len(ips) == 0 {
				return nil, fmt.Errorf("resolving webhook host failed")
			}
			for _, ipAddr := range ips {
				if isBlockedWebhookIP(ipAddr.IP, allowLoopback) {
					return nil, fmt.Errorf("webhook target IP blocked")
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// DispatchEvent POSTs a signed JSON payload to every registered webhook.
// Delivery is best-effort and bounded so brain writes never stall past tool deadlines.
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
	perHookTimeout := 1500 * time.Millisecond
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 100*time.Millisecond {
			return
		}
		budget := remaining / time.Duration(len(hooks)+1)
		if budget < perHookTimeout {
			perHookTimeout = max(150*time.Millisecond, budget)
		}
	}
	for _, hook := range hooks {
		cleanURL, err := validateWebhookURL(hook.URL)
		if err != nil {
			continue
		}
		parsed, err := url.Parse(cleanURL)
		if err != nil {
			continue
		}
		allowLoopback := isLoopbackHost(parsed.Hostname())

		mac := hmac.New(sha256.New, []byte(hook.Secret))
		mac.Write(body)
		signature := "sha256=" + hex.EncodeToString(mac.Sum(nil))

		reqCtx, cancel := context.WithTimeout(ctx, perHookTimeout)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, cleanURL, bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Trace-Event", event)
			req.Header.Set("X-Trace-Signature", signature)
			req.Header.Set("X-Hub-Signature-256", signature)
			req.Header.Set("X-Signature", signature)
			client := webhookHTTPClient(allowLoopback, perHookTimeout)
			resp, err := client.Do(req)
			if resp != nil {
				resp.Body.Close()
			}
			client.CloseIdleConnections()
			_ = err
		}
		cancel()
	}
}
