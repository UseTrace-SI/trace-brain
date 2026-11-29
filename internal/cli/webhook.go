package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/store"
	"github.com/spf13/cobra"
)

// redactWebhook hides the HMAC secret in any CLI output.
func redactWebhook(h store.Webhook) any {
	shown := ""
	if len(h.Secret) > 4 {
		shown = h.Secret[:4] + "…"
	}
	return struct {
		ID        string `json:"id"`
		URL       string `json:"url"`
		Secret    string `json:"secret"`
		CreatedAt int64  `json:"created_at"`
	}{h.ID, h.URL, shown, h.CreatedAt}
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
			// Fall back to writable open so an empty/missing database still lists.
			db2, err2 := openDB()
			if err2 != nil {
				return err
			}
			db = db2
		}
		defer db.Close()
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
		defer cancel()
		hooks, err := store.ListWebhooks(ctx, db)
		if err != nil {
			return err
		}
		if hooks == nil {
			hooks = []store.Webhook{}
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
		fmt.Fprintf(cmd.OutOrStdout(), "removed %s\n", args[0])
		return nil
	}}
	parent.AddCommand(add, list, remove)
	return parent
}
