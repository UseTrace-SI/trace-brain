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
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/platform"
	"github.com/UseTrace-SI/trace-brain/internal/redact"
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
	if h == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(h)
	if err != nil || addr.Zone() != "" || addr.Is4In6() {
		return false
	}
	return addr.IsLoopback()
}

var blockedWebhookPrefixes = func() []netip.Prefix {
	cidrs := []string{
		"0.0.0.0/8",       // "this" network (RFC 1122 / 6890)
		"100.64.0.0/10",   // shared address space / CGNAT (RFC 6598)
		"192.0.0.0/24",    // IETF protocol assignments (RFC 6890)
		"192.0.2.0/24",    // TEST-NET-1 documentation (RFC 5737)
		"192.88.99.0/24",  // 6to4 relay anycast (RFC 7526 / 6890)
		"198.18.0.0/15",   // benchmark testing (RFC 2544 / 6890)
		"198.51.100.0/24", // TEST-NET-2 documentation (RFC 5737)
		"203.0.113.0/24",  // TEST-NET-3 documentation (RFC 5737)
		"240.0.0.0/4",     // reserved / broadcast (RFC 1112 / 6890)
		"::/96",           // deprecated IPv4-compatible IPv6 (RFC 4291)
		"::ffff:0:0/96",   // IPv4-mapped IPv6 (RFC 4291)
		"64:ff9b::/96",    // NAT64 well-known prefix (RFC 6052)
		"64:ff9b:1::/48",  // NAT64 local-use prefix (RFC 8215)
		"100::/64",        // discard-only address block (RFC 6666 / 6890)
		"2001::/32",       // Teredo tunneling (RFC 4380 / 6890)
		"2001:2::/48",     // benchmarking (RFC 5180 / 6890)
		"2001:db8::/32",   // documentation (RFC 3849 / 6890)
		"2002::/16",       // 6to4 (RFC 3056 / 6890)
		"fec0::/10",       // deprecated site-local IPv6 (RFC 3879)
	}
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, raw := range cidrs {
		out = append(out, netip.MustParsePrefix(raw))
	}
	return out
}()

func isBlockedWebhookAddr(addr netip.Addr, allowLoopback bool) bool {
	if !addr.IsValid() || addr.Zone() != "" || addr.Is4In6() {
		return true
	}
	if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsInterfaceLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	if addr.IsLoopback() {
		return !allowLoopback
	}
	if addr.IsPrivate() {
		return true
	}
	for _, blocked := range blockedWebhookPrefixes {
		if blocked.Contains(addr) {
			return true
		}
	}
	return false
}

func isBlockedWebhookIP(ip net.IP, allowLoopback bool) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	return isBlockedWebhookAddr(addr, allowLoopback)
}

// ValidateWebhookURL checks that rawURL is a valid https (or loopback http)
// webhook target without embedded credentials or blocked IP literals.
func ValidateWebhookURL(rawURL string) (string, error) {
	return validateWebhookURL(rawURL)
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
	host := u.Hostname()
	if strings.Contains(host, "%") {
		return "", fmt.Errorf("webhook URL host is not permitted")
	}
	loopback := isLoopbackHost(host)
	if scheme != "https" && !(scheme == "http" && loopback) {
		return "", fmt.Errorf("webhook URL must use https (or loopback http)")
	}
	if addr, err := netip.ParseAddr(host); err == nil && isBlockedWebhookAddr(addr, loopback) {
		return "", fmt.Errorf("webhook URL host is not permitted")
	}
	return u.String(), nil
}

// Webhook registrations live in the user's configuration directory, keyed by
// the memory database file, never in the database itself: a copied or shared
// repository database must not carry delivery targets or signing secrets.

const webhookConfigVersion = 1

// maxWebhookConfigBytes bounds the registry file read.
const maxWebhookConfigBytes = 1 << 20

type webhookConfig struct {
	Version   int                  `json:"version"`
	Databases map[string][]Webhook `json:"databases"`
}

// storedWebhook is the on-disk form; Webhook never serializes its secret.
type storedWebhook struct {
	ID        string `json:"id"`
	URL       string `json:"url"`
	Secret    string `json:"secret"`
	CreatedAt int64  `json:"created_at"`
}

// WebhookConfigPath returns the user-level webhook registry:
// $XDG_CONFIG_HOME/trace-brain/webhooks.json when XDG_CONFIG_HOME is set,
// otherwise trace-brain/webhooks.json in the operating system's user
// configuration directory (os.UserConfigDir).
func WebhookConfigPath() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir != "" && !filepath.IsAbs(dir) {
		dir = ""
	}
	if dir == "" {
		var err error
		if dir, err = os.UserConfigDir(); err != nil {
			return "", fmt.Errorf("locating the user configuration directory: %w", err)
		}
	}
	return filepath.Join(dir, "trace-brain", "webhooks.json"), nil
}

// WebhookDatabaseKey identifies a memory database in the registry by its
// absolute path with symbolic links resolved, so a copy elsewhere has no
// registrations.
func WebhookDatabaseKey(databasePath string) (string, error) {
	absolute, err := filepath.Abs(databasePath)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(absolute)); err == nil {
		absolute = filepath.Join(resolved, filepath.Base(absolute))
	}
	return absolute, nil
}

func readWebhookConfig() (webhookConfig, string, error) {
	config := webhookConfig{Version: webhookConfigVersion, Databases: map[string][]Webhook{}}
	path, err := WebhookConfigPath()
	if err != nil {
		return config, "", err
	}
	f, err := platform.OpenRegularNoFollow(path)
	if errors.Is(err, os.ErrNotExist) {
		return config, path, nil
	}
	if err != nil {
		if errors.Is(err, platform.ErrNotRegularFile) {
			return config, path, fmt.Errorf("%s must be a regular file of at most 1 MiB", path)
		}
		return config, path, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return config, path, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxWebhookConfigBytes {
		return config, path, fmt.Errorf("%s must be a regular file of at most 1 MiB", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxWebhookConfigBytes+1))
	if err != nil {
		return config, path, err
	}
	if len(data) > maxWebhookConfigBytes {
		return config, path, fmt.Errorf("%s must be a regular file of at most 1 MiB", path)
	}
	var stored struct {
		Version   int                        `json:"version"`
		Databases map[string][]storedWebhook `json:"databases"`
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		return config, path, fmt.Errorf("reading %s: %w", path, err)
	}
	if stored.Version != webhookConfigVersion {
		return config, path, fmt.Errorf("%s has unsupported version %d", path, stored.Version)
	}
	for key, hooks := range stored.Databases {
		for _, h := range hooks {
			config.Databases[key] = append(config.Databases[key], Webhook(h))
		}
	}
	return config, path, nil
}

var webhookConfigMu sync.Mutex

// withWebhookConfigLock serializes read-modify-write updates to webhooks.json
// both within this process and across processes using an advisory lock file.
func withWebhookConfigLock(fn func(path string) error) error {
	path, err := WebhookConfigPath()
	if err != nil {
		return err
	}
	webhookConfigMu.Lock()
	defer webhookConfigMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lockFile, err := platform.OpenLockFile(path + ".lock")
	if err != nil {
		return fmt.Errorf("locking webhook registry: %w", err)
	}
	defer lockFile.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		err = platform.TryLock(lockFile)
		if err == nil {
			break
		}
		if !platform.LockHeld(err) || time.Now().After(deadline) {
			return fmt.Errorf("locking webhook registry: %w", err)
		}
		time.Sleep(15 * time.Millisecond)
	}
	defer platform.Unlock(lockFile)
	return fn(path)
}

// writeWebhookConfig replaces the registry atomically with owner-only
// permissions and fsyncs the file before renaming.
func writeWebhookConfig(config webhookConfig, path string) error {
	stored := struct {
		Version   int                        `json:"version"`
		Databases map[string][]storedWebhook `json:"databases"`
	}{webhookConfigVersion, map[string][]storedWebhook{}}
	for key, hooks := range config.Databases {
		if len(hooks) == 0 {
			continue
		}
		for _, h := range hooks {
			stored.Databases[key] = append(stored.Databases[key], storedWebhook(h))
		}
	}
	data, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".webhooks-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(append(data, '\n')); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return platform.Rename(temporary.Name(), path)
}

// AddWebhook registers a delivery target for the database identified by key
// (see WebhookDatabaseKey) in the user-level registry.
func AddWebhook(key, rawURL, secret string, at int64) (Webhook, error) {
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
	var hook Webhook
	err = withWebhookConfigLock(func(path string) error {
		config, _, err := readWebhookConfig()
		if err != nil {
			return err
		}
		if len(config.Databases[key]) >= maxWebhooks {
			return fmt.Errorf("webhook limit (%d) reached", maxWebhooks)
		}
		hook = Webhook{ID: newWebhookID(), URL: cleanURL, Secret: secret, CreatedAt: at}
		if at <= 0 {
			hook.CreatedAt = time.Now().UnixMilli()
		}
		config.Databases[key] = append(config.Databases[key], hook)
		return writeWebhookConfig(config, path)
	})
	if err != nil {
		return Webhook{}, err
	}
	return hook, nil
}

// ListWebhooks returns the registrations for the database identified by key.
func ListWebhooks(key string) ([]Webhook, error) {
	config, _, err := readWebhookConfig()
	if err != nil {
		return nil, err
	}
	hooks := append([]Webhook{}, config.Databases[key]...)
	return hooks, nil
}

// RemoveWebhook deletes a registration by ID or URL. It reports whether one
// was found in the registry.
func RemoveWebhook(key, idOrURL string) (bool, error) {
	idOrURL = strings.TrimSpace(idOrURL)
	if idOrURL == "" {
		return false, fmt.Errorf("webhook id or URL is required")
	}
	var removed bool
	err := withWebhookConfigLock(func(path string) error {
		config, _, err := readWebhookConfig()
		if err != nil {
			return err
		}
		kept := []Webhook{}
		for _, h := range config.Databases[key] {
			if h.ID != idOrURL && h.URL != idOrURL {
				kept = append(kept, h)
			}
		}
		if len(kept) == len(config.Databases[key]) {
			return nil
		}
		config.Databases[key] = kept
		if err := writeWebhookConfig(config, path); err != nil {
			return err
		}
		removed = true
		return nil
	})
	return removed, err
}

// Legacy registrations: releases before 0.0.1 stored webhooks in the memory
// database. They are never delivered to; they can be listed, removed or moved
// to the user-level registry with explicit consent.

// ListLegacyWebhooks returns webhook rows stored in the database by an older
// release.
func ListLegacyWebhooks(ctx context.Context, db *sql.DB) ([]Webhook, error) {
	var exists int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='webhooks'").Scan(&exists); err != nil || exists == 0 {
		return []Webhook{}, err
	}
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

// RemoveLegacyWebhook deletes a legacy row by ID or URL and reports whether
// one existed.
func RemoveLegacyWebhook(ctx context.Context, db *sql.DB, idOrURL string) (bool, error) {
	var exists int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='webhooks'").Scan(&exists); err != nil || exists == 0 {
		return false, err
	}
	res, err := db.ExecContext(ctx, "DELETE FROM webhooks WHERE id=? OR url=?", idOrURL, idOrURL)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// MoveLegacyWebhooks copies valid legacy rows into the user-level registry
// for key and then deletes every legacy row (invalid targets are dropped).
// It returns the registrations moved.
func MoveLegacyWebhooks(ctx context.Context, db *sql.DB, key string) ([]Webhook, error) {
	legacy, err := ListLegacyWebhooks(ctx, db)
	if err != nil || len(legacy) == 0 {
		return []Webhook{}, err
	}
	var moved []Webhook
	err = withWebhookConfigLock(func(path string) error {
		config, _, err := readWebhookConfig()
		if err != nil {
			return err
		}
		moved = []Webhook{}
		for _, h := range legacy {
			cleanURL, err := validateWebhookURL(h.URL)
			if err != nil || strings.TrimSpace(h.Secret) == "" {
				continue
			}
			duplicate := false
			for _, existing := range config.Databases[key] {
				duplicate = duplicate || existing.URL == cleanURL
			}
			if duplicate {
				continue
			}
			if len(config.Databases[key]) >= maxWebhooks {
				return fmt.Errorf("webhook limit (%d) reached", maxWebhooks)
			}
			h.URL = cleanURL
			config.Databases[key] = append(config.Databases[key], h)
			moved = append(moved, h)
		}
		if len(moved) > 0 {
			if err := writeWebhookConfig(config, path); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM webhooks"); err != nil {
		return nil, err
	}
	return moved, nil
}

// attached maps an open database to the registrations a command loaded for
// it. Databases without an entry, such as those opened by tests or by other
// tools, never deliver events.
var attached sync.Map // *sql.DB -> []Webhook

// AttachWebhooks makes later changes through db deliver to hooks.
func AttachWebhooks(db *sql.DB, hooks []Webhook) {
	if len(hooks) == 0 {
		attached.Delete(db)
		return
	}
	attached.Store(db, append([]Webhook{}, hooks...))
}

// DetachWebhooks stops deliveries for db.
func DetachWebhooks(db *sql.DB) { attached.Delete(db) }

func attachedWebhooks(db *sql.DB) []Webhook {
	if hooks, ok := attached.Load(db); ok {
		return hooks.([]Webhook)
	}
	return nil
}

// redactPayload re-applies redaction to every string of an event, so a value
// that bypassed write-time redaction never leaves the machine.
func redactPayload(value any) any {
	switch v := value.(type) {
	case string:
		return (redact.Redactor{}).Text(v)
	case map[string]any:
		for key, item := range v {
			v[key] = redactPayload(item)
		}
		return v
	case []any:
		for i, item := range v {
			v[i] = redactPayload(item)
		}
		return v
	default:
		return v
	}
}

// lookupWebhookAddrs resolves host to IP addresses; tests may replace it.
var lookupWebhookAddrs = func(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func webhookHTTPClient(requireLoopback, allowLoopback bool, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: min(timeout, 500*time.Millisecond)}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			addrs, err := lookupWebhookAddrs(ctx, host)
			if err != nil || len(addrs) == 0 {
				return nil, fmt.Errorf("resolving webhook host failed")
			}
			// Dual-stack resolvers answer plain v4 hosts with IPv4-mapped
			// IPv6 (::ffff:a.b.c.d). Normalize to the native v4 address so
			// the policy checks and the dial itself evaluate the real
			// target (same To4() normalization as isBlockedWebhookIP).
			for i, ipAddr := range addrs {
				addrs[i] = ipAddr.Unmap()
			}
			for _, ipAddr := range addrs {
				if isBlockedWebhookAddr(ipAddr, allowLoopback) {
					return nil, fmt.Errorf("webhook target IP blocked")
				}
				if requireLoopback && !ipAddr.IsLoopback() {
					return nil, fmt.Errorf("plaintext http webhook must resolve to loopback")
				}
			}
			var lastErr error
			for _, ipAddr := range addrs {
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			if lastErr == nil {
				lastErr = fmt.Errorf("dialing webhook host failed")
			}
			return nil, lastErr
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

// DispatchEvent POSTs a signed JSON payload to every webhook attached to db
// (see AttachWebhooks). Every string in the payload is redacted again first.
// Delivery is best-effort and bounded so brain writes never stall past tool
// deadlines.
func DispatchEvent(ctx context.Context, db *sql.DB, event string, payload map[string]any) {
	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	hooks := attachedWebhooks(db)
	if len(hooks) == 0 {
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
	encoded, err := json.Marshal(envelope)
	if err != nil {
		return
	}
	// Round-trip through generic JSON so nested structs are redacted too.
	var generic any
	if err := json.Unmarshal(encoded, &generic); err != nil {
		return
	}
	body, err := json.Marshal(redactPayload(generic))
	if err != nil {
		return
	}
	totalBudget := min(time.Duration(len(hooks))*1500*time.Millisecond, 5*time.Second)
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 150*time.Millisecond {
			return
		}
		// Leave headroom so best-effort delivery never pushes a committed write
		// past the caller's deadline (e.g. MCP tool timeouts).
		capped := min(remaining/2, 1500*time.Millisecond)
		if capped < totalBudget {
			totalBudget = capped
		}
	}
	perHookTimeout := min(1500*time.Millisecond, max(150*time.Millisecond, totalBudget/time.Duration(len(hooks))))
	dispatchCtx, dispatchCancel := context.WithTimeout(context.WithoutCancel(ctx), totalBudget)
	defer dispatchCancel()
	for _, hook := range hooks {
		if errors.Is(ctx.Err(), context.Canceled) || dispatchCtx.Err() != nil {
			return
		}
		cleanURL, err := validateWebhookURL(hook.URL)
		if err != nil {
			continue
		}
		parsed, err := url.Parse(cleanURL)
		if err != nil {
			continue
		}
		allowLoopback := isLoopbackHost(parsed.Hostname())
		requireLoopback := strings.EqualFold(parsed.Scheme, "http")

		mac := hmac.New(sha256.New, []byte(hook.Secret))
		mac.Write(body)
		signature := "sha256=" + hex.EncodeToString(mac.Sum(nil))

		reqCtx, cancel := context.WithTimeout(dispatchCtx, perHookTimeout)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, cleanURL, bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Trace-Event", event)
			req.Header.Set("X-Trace-Signature", signature)
			req.Header.Set("X-Hub-Signature-256", signature)
			req.Header.Set("X-Signature", signature)
			client := webhookHTTPClient(requireLoopback, allowLoopback, perHookTimeout)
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
