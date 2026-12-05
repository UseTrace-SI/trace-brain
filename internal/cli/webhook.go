package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func webhookCmd() *cobra.Command {
	parent := &cobra.Command{Use: "webhook", Short: "Manage signed webhooks for brain changes"}
	add := &cobra.Command{Use: "add <url>", Args: cobra.ExactArgs(1), Short: "Register a signed webhook URL", RunE: func(cmd *cobra.Command, args []string) error {
		secret, _ := cmd.Flags().GetString("secret")
		db, err := openDB()
		if err != nil {
			return err
		}
		defer db.Close()
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
		defer cancel()
		hook, err := store.AddWebhook(ctx, db, args[0], secret, time.Now().UnixMilli())
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(redactWebhook(hook))
	}}
	add.Flags().String("secret", "", "HMAC secret used to sign deliveries (required)")
	if err := add.MarkFlagRequired("secret"); err != nil {
		panic(err)
	}
	list := &cobra.Command{Use: "list", Args: cobra.NoArgs, Short: "List registered webhooks", RunE: func(cmd *cobra.Command, _ []string) error {
		db, err := readMemoryDB()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return json.NewEncoder(cmd.OutOrStdout()).Encode([]any{})
			}
			return err
		}
		defer db.Close()
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
		defer cancel()
		hooks, err := store.ListWebhooks(ctx, db)
		if err != nil {
			if strings.Contains(err.Error(), "no such table") {
				return json.NewEncoder(cmd.OutOrStdout()).Encode([]any{})
			}
			return err
		}
		out := make([]any, 0, len(hooks))
		for _, h := range hooks {
			out = append(out, redactWebhook(h))
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
	}}
	remove := &cobra.Command{Use: "remove <id-or-url>", Args: cobra.ExactArgs(1), Short: "Remove a registered webhook", RunE: func(cmd *cobra.Command, args []string) error {
		db, err := openDB()
		if err != nil {
			return err
		}
		defer db.Close()
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
		defer cancel()
		if err := store.RemoveWebhook(ctx, db, args[0]); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "removed %s\n", redactWebhookURL(args[0]))
		return nil
	}}
	parent.AddCommand(add, list, remove)
	return parent
}
