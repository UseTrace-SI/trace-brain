package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/store"
	"github.com/spf13/cobra"
)

func readMemoryDB() (*sql.DB, error) {
	return openReadOnlyMemory(dbPath)
}

func openReadOnlyMemory(databasePath string) (*sql.DB, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return store.OpenReadOnly(ctx, databasePath)
}

func getCmd() *cobra.Command {
	var metadata bool
	cmd := &cobra.Command{Use: "get <id>", Short: "Read one memory with provenance as JSON", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
		defer cancel()
		db, err := readMemoryDB()
		if err != nil {
			return err
		}
		defer db.Close()
		read := store.Get
		if metadata {
			read = store.GetMetadata
		}
		m, err := read(ctx, db, args[0])
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(m)
	}}
	cmd.Flags().BoolVar(&metadata, "metadata-only", false, "read memory identifiers and scope with empty content")
	return cmd
}

func updateCmd() *cobra.Command {
	var scope string
	cmd := &cobra.Command{Use: "update <id> <content>", Short: "Revise a manual memory, preserving local version history", Args: cobra.MinimumNArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		if err := requireExistingDB(); err != nil {
			return err
		}
		db, err := openDB()
		if err != nil {
			return err
		}
		defer closeDB(db)
		if err := store.Update(cmd.Context(), db, args[0], scope, strings.Join(args[1:], " "), time.Now().UnixMilli()); err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"id": args[0], "updated": true})
	}}
	cmd.Flags().StringVar(&scope, "scope", "", "new scope (empty preserves the existing scope)")
	return cmd
}
func forgetCmd() *cobra.Command {
	return &cobra.Command{Use: "forget <id>", Short: "Delete a memory and its local revisions, vectors and import links", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if err := requireExistingDB(); err != nil {
			return err
		}
		db, err := openDB()
		if err != nil {
			return err
		}
		defer closeDB(db)
		if err := store.Forget(cmd.Context(), db, args[0]); err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"id": args[0], "forgotten": true, "source_unchanged": true})
	}}
}
func historyCmd() *cobra.Command {
	return &cobra.Command{Use: "history <id>", Short: "Read up to 50 local memory revisions as JSON", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
		defer cancel()
		db, err := readMemoryDB()
		if err != nil {
			return err
		}
		defer db.Close()
		if _, err := store.Get(ctx, db, args[0]); err != nil {
			return err
		}
		items, err := store.History(ctx, db, args[0])
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"id": args[0], "revisions": items})
	}}
}
