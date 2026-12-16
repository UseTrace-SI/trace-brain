package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/redact"
	"github.com/UseTrace-SI/trace-brain/internal/store"
	"github.com/spf13/cobra"
)

func redactWebhookURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return (redact.Redactor{}).Text(raw)
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return (redact.Redactor{}).Text(u.String())
}

// redactWebhook hides the HMAC secret and URL credentials in CLI output.
func redactWebhook(h store.Webhook) any {
	return struct {
		ID        string `json:"id"`
		URL       string `json:"url"`
		Secret    string `json:"secret"`
		CreatedAt int64  `json:"created_at"`
	}{h.ID, redactWebhookURL(h.URL), "[redacted]", h.CreatedAt}
}

// webhookLong is the egress notice shown by `trace-brain webhook --help`.
const webhookLong = `Webhooks send data off this machine. After a memory is added, updated or
forgotten, a fact is asserted, retracted or forgotten, or a consolidation is
applied or undone (consolidation.applied, consolidation.undone), trace-brain
POSTs a JSON event to every webhook registered for the memory database, signed
with HMAC-SHA256 in the X-Trace-Signature header. Events carry memory content,
fact values and consolidation metadata. That text is redacted before it is
stored and again before it is sent, but it is still your project's data.

Registrations are kept in your user configuration directory
($XDG_CONFIG_HOME/trace-brain/webhooks.json when XDG_CONFIG_HOME is set),
keyed by the database file. They are never stored in the repository's memory
database, so a copied or shared database carries none. Targets must use https
(or http on a loopback address); private, link-local and metadata addresses
are refused and redirects are not followed. Adding a webhook requires
--allow-egress.

Releases before 0.0.1 stored webhooks in the memory database. Those
registrations are no longer used: list them with "webhook list", delete them
with "webhook remove" or move them with "webhook migrate --allow-egress".`

// webhookKey identifies the current memory database in the user registry.
func webhookKey() (string, error) {
	return store.WebhookDatabaseKey(dbPath)
}

// attachWebhooksAt loads the registrations for targetPath so changes made
// through db are delivered. A registry that cannot be read disables delivery
// and is reported on standard error; it never blocks local work.
func attachWebhooksAt(db *sql.DB, targetPath string) {
	key, err := store.WebhookDatabaseKey(targetPath)
	if err == nil {
		var hooks []store.Webhook
		if hooks, err = store.ListWebhooks(key); err == nil {
			store.AttachWebhooks(db, hooks)
			return
		}
	}
	fmt.Fprintf(os.Stderr, "trace-brain: webhooks disabled: %v\n", err)
}

func webhookHost(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return redactWebhookURL(raw)
}

func webhookCmd() *cobra.Command {
	parent := &cobra.Command{Use: "webhook", Short: "Manage signed webhooks that send brain changes off this machine", Long: webhookLong}
	var allowEgress bool
	var secretFlag, secretEnv string
	var secretStdin bool
	add := &cobra.Command{Use: "add <url>", Args: cobra.ExactArgs(1), Short: "Register a signed webhook URL (sends memory and fact changes to it; requires --allow-egress)", RunE: func(cmd *cobra.Command, args []string) error {
		sources := 0
		if cmd.Flags().Changed("secret") {
			sources++
		}
		if cmd.Flags().Changed("secret-env") {
			sources++
		}
		if secretStdin {
			sources++
		}
		if sources == 0 {
			return fmt.Errorf("webhook secret is required: pass --secret-env, --secret-stdin, or --secret")
		}
		if sources > 1 {
			return fmt.Errorf("specify only one of --secret, --secret-env, or --secret-stdin")
		}
		if !allowEgress {
			return fmt.Errorf("webhooks send memory content and fact changes to %s; rerun with --allow-egress to allow this", webhookHost(args[0]))
		}
		secret := secretFlag
		if cmd.Flags().Changed("secret-env") {
			envName := strings.TrimSpace(secretEnv)
			if envName == "" {
				return fmt.Errorf("--secret-env requires a non-empty environment variable name")
			}
			val, ok := os.LookupEnv(envName)
			if !ok || strings.TrimSpace(val) == "" {
				return fmt.Errorf("environment variable %s is unset or empty", envName)
			}
			secret = val
		} else if secretStdin {
			const maxSecretBytes = 4096
			raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), maxSecretBytes+1))
			if err != nil {
				return fmt.Errorf("reading webhook secret from stdin: %w", err)
			}
			if len(raw) > maxSecretBytes {
				return fmt.Errorf("webhook secret exceeds %d bytes", maxSecretBytes)
			}
			secret = strings.TrimSpace(string(raw))
			if secret == "" {
				return fmt.Errorf("webhook secret from stdin is empty")
			}
		}
		if strings.TrimSpace(secret) == "" {
			return fmt.Errorf("webhook secret is required")
		}
		if _, err := store.ValidateWebhookURL(args[0]); err != nil {
			return err
		}
		db, err := openDB()
		if err != nil {
			return err
		}
		closeDB(db)
		key, err := webhookKey()
		if err != nil {
			return err
		}
		hook, err := store.AddWebhook(key, args[0], secret, time.Now().UnixMilli())
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "trace-brain: memory and fact changes in %s will be sent to %s\n", key, webhookHost(hook.URL))
		return json.NewEncoder(cmd.OutOrStdout()).Encode(redactWebhook(hook))
	}}
	add.Flags().StringVar(&secretFlag, "secret", "", "HMAC secret used to sign deliveries (prefer --secret-env or --secret-stdin to avoid exposing secrets in argv)")
	add.Flags().StringVar(&secretEnv, "secret-env", "", "name of environment variable holding the HMAC signing secret")
	add.Flags().BoolVar(&secretStdin, "secret-stdin", false, "read the HMAC signing secret from standard input")
	add.Flags().BoolVar(&allowEgress, "allow-egress", false, "confirm that changes may be sent to this URL")
	list := &cobra.Command{Use: "list", Args: cobra.NoArgs, Short: "List webhooks registered for this memory database", RunE: func(cmd *cobra.Command, _ []string) error {
		key, err := webhookKey()
		if err != nil {
			return err
		}
		hooks, err := store.ListWebhooks(key)
		if err != nil {
			return err
		}
		out := make([]any, 0, len(hooks))
		for _, h := range hooks {
			out = append(out, redactWebhook(h))
		}
		db, err := readMemoryDB()
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			defer db.Close()
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
			defer cancel()
			legacy, err := store.ListLegacyWebhooks(ctx, db)
			if err != nil {
				return err
			}
			for _, h := range legacy {
				out = append(out, legacyWebhook(h))
			}
			if len(legacy) > 0 {
				fmt.Fprintf(cmd.ErrOrStderr(), "trace-brain: %d webhook(s) stored in the database by an older release are not used; remove them or run \"trace-brain webhook migrate --allow-egress\"\n", len(legacy))
			}
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
	}}
	remove := &cobra.Command{Use: "remove <id-or-url>", Args: cobra.ExactArgs(1), Short: "Remove a registered webhook", RunE: func(cmd *cobra.Command, args []string) error {
		key, err := webhookKey()
		if err != nil {
			return err
		}
		removed, err := store.RemoveWebhook(key, args[0])
		if err != nil {
			return err
		}
		if db, err := readMemoryDB(); err == nil {
			db.Close()
			writable, err := openDB()
			if err != nil {
				return err
			}
			defer closeDB(writable)
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
			defer cancel()
			legacy, err := store.RemoveLegacyWebhook(ctx, writable, strings.TrimSpace(args[0]))
			if err != nil {
				return err
			}
			removed = removed || legacy
		}
		if !removed {
			return fmt.Errorf("webhook not found")
		}
		fmt.Fprintf(cmd.OutOrStdout(), "removed %s\n", redactWebhookURL(args[0]))
		return nil
	}}
	var migrateEgress bool
	migrate := &cobra.Command{Use: "migrate", Args: cobra.NoArgs, Short: "Move webhooks an older release stored in the database to the user registry (requires --allow-egress)", RunE: func(cmd *cobra.Command, _ []string) error {
		if err := requireExistingDB(); err != nil {
			return err
		}
		db, err := openDB()
		if err != nil {
			return err
		}
		defer closeDB(db)
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
		defer cancel()
		legacy, err := store.ListLegacyWebhooks(ctx, db)
		if err != nil {
			return err
		}
		if !migrateEgress {
			hosts := []string{}
			for _, h := range legacy {
				hosts = append(hosts, webhookHost(h.URL))
			}
			if len(hosts) == 0 {
				return json.NewEncoder(cmd.OutOrStdout()).Encode([]any{})
			}
			return fmt.Errorf("moving these webhooks lets memory content and fact changes be sent to %s; rerun with --allow-egress to allow this", strings.Join(hosts, ", "))
		}
		key, err := webhookKey()
		if err != nil {
			return err
		}
		moved, err := store.MoveLegacyWebhooks(ctx, db, key)
		if err != nil {
			return err
		}
		out := make([]any, 0, len(moved))
		for _, h := range moved {
			fmt.Fprintf(cmd.ErrOrStderr(), "trace-brain: memory and fact changes in %s will be sent to %s\n", key, webhookHost(h.URL))
			out = append(out, redactWebhook(h))
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
	}}
	migrate.Flags().BoolVar(&migrateEgress, "allow-egress", false, "confirm that changes may be sent to the moved URLs")
	parent.AddCommand(add, list, remove, migrate)
	return parent
}

// legacyWebhook describes a registration an older release stored in the
// database; it is not used.
func legacyWebhook(h store.Webhook) any {
	return struct {
		ID        string `json:"id"`
		URL       string `json:"url"`
		Secret    string `json:"secret"`
		CreatedAt int64  `json:"created_at"`
		Legacy    bool   `json:"legacy"`
		Active    bool   `json:"active"`
	}{h.ID, redactWebhookURL(h.URL), "[redacted]", h.CreatedAt, true, false}
}
