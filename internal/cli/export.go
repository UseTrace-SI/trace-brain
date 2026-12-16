package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/platform"
	"github.com/UseTrace-SI/trace-brain/internal/redact"
	"github.com/UseTrace-SI/trace-brain/internal/store"
	"github.com/spf13/cobra"
)

type exportedMemory struct {
	ID        string `json:"id"`
	Scope     string `json:"scope"`
	Content   string `json:"content"`
	Source    string `json:"source,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

type brainExportPayload struct {
	Protocol       int              `json:"protocol"`
	ExportedAt     string           `json:"exported_at"`
	Scope          string           `json:"scope,omitempty"`
	Memories       []exportedMemory `json:"memories"`
	Facts          []store.Fact     `json:"facts"`
	FactsTruncated bool             `json:"facts_truncated"`
	LocalOnly      bool             `json:"local_only"`
}

func loadExportedMemories(ctx context.Context, db *sql.DB, scope string, limit int) ([]exportedMemory, error) {
	var hasUpdatedAt int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info('memories') WHERE name='updated_at'").Scan(&hasUpdatedAt); err != nil {
		return nil, fmt.Errorf("checking memory columns: %w", err)
	}
	updatedExpr := "0"
	if hasUpdatedAt > 0 {
		updatedExpr = "COALESCE(updated_at,0)"
	}
	q := "SELECT id, scope, substr(content,1,65536), COALESCE(source,''), COALESCE(session_id,''), created_at, " + updatedExpr + " FROM memories"
	var args []any
	if scope != "" {
		q += " WHERE scope=?"
		args = append(args, scope)
	}
	q += " ORDER BY scope ASC, created_at DESC, id ASC LIMIT ?"
	args = append(args, limit)

	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("reading memories: %w", err)
	}
	defer rows.Close()

	red := redact.Redactor{}
	out := []exportedMemory{}
	for rows.Next() {
		var m exportedMemory
		if err := rows.Scan(&m.ID, &m.Scope, &m.Content, &m.Source, &m.SessionID, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scanning memory: %w", err)
		}
		m.Scope, m.Content = readRedacted(m.Scope, m.Content)
		m.Source = red.Text(m.Source)
		m.SessionID = red.Text(m.SessionID)
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating memories: %w", err)
	}
	return out, nil
}

func loadExportedFacts(ctx context.Context, db *sql.DB, scope string, includeStale bool, now int64) ([]store.Fact, bool, error) {
	scopes := []string{}
	if scope != "" {
		scopes = append(scopes, scope)
	} else {
		rows, err := db.QueryContext(ctx, "SELECT DISTINCT scope FROM facts WHERE retracted_at IS NULL ORDER BY scope ASC")
		if err != nil {
			// Older DBs without facts table return error; fail gracefully only if table is absent.
			if strings.Contains(err.Error(), "no such table") {
				return []store.Fact{}, false, nil
			}
			return nil, false, fmt.Errorf("listing fact scopes: %w", err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				rows.Close()
				return nil, false, err
			}
			if strings.TrimSpace(s) != "" {
				scopes = append(scopes, s)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, false, err
		}
		rows.Close()
	}

	facts := []store.Fact{}
	truncated := false
	red := redact.Redactor{}
	for _, sc := range scopes {
		res, err := store.ExportFacts(ctx, db, sc, includeStale, now)
		if err != nil {
			if scope == "" && errors.Is(err, store.ErrInvalidFactField) {
				truncated = true
				continue
			}
			return nil, false, fmt.Errorf("querying facts for scope %q: %w", red.Text(sc), err)
		}
		truncated = truncated || res.Truncated
		for _, f := range res.Facts {
			facts = append(facts, readFact(f))
		}
	}
	return facts, truncated, nil
}

func formatExportTime(ms int64) string {
	if ms <= 0 {
		return "—"
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

func writeBrainExport(path, content string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("creating export directory: %w", err)
	}
	file, err := os.CreateTemp(dir, ".brain-export-*")
	if err != nil {
		return fmt.Errorf("staging export: %w", err)
	}
	defer os.Remove(file.Name())
	if _, err := io.WriteString(file, content); err != nil {
		file.Close()
		return fmt.Errorf("writing export: %w", err)
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return fmt.Errorf("syncing export: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("closing export: %w", err)
	}
	if err := platform.Rename(file.Name(), path); err != nil {
		return fmt.Errorf("publishing export: %w", err)
	}
	return nil
}

func renderBrainMarkdown(p brainExportPayload, wikilinks bool) string {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("title: Trace Brain Knowledge Export\n")
	fmt.Fprintf(&b, "exported_at: %s\n", p.ExportedAt)
	if p.Scope != "" {
		cleanScope := strings.NewReplacer("\r", " ", "\n", " ").Replace(p.Scope)
		fmt.Fprintf(&b, "scope: %q\n", cleanScope)
	} else {
		b.WriteString("scope: all\n")
	}
	fmt.Fprintf(&b, "memories: %d\n", len(p.Memories))
	fmt.Fprintf(&b, "facts: %d\n", len(p.Facts))
	fmt.Fprintf(&b, "facts_truncated: %t\n", p.FactsTruncated)
	b.WriteString("redacted: true\n")
	b.WriteString("---\n\n")

	b.WriteString("# Trace Brain Export\n\n")
	fmt.Fprintf(&b, "- **Exported:** %s\n", p.ExportedAt)
	if p.Scope != "" {
		fmt.Fprintf(&b, "- **Scope filter:** `%s`\n", strings.ReplaceAll(p.Scope, "`", "'"))
	}
	fmt.Fprintf(&b, "- **Memories:** %d · **Active facts:** %d\n\n", len(p.Memories), len(p.Facts))

	// Active temporal facts
	b.WriteString("## Active Facts\n\n")
	if p.FactsTruncated {
		b.WriteString("Some active facts were omitted because the export reached its scan limit.\n\n")
	}
	if len(p.Facts) == 0 {
		b.WriteString("_(no active facts)_\n\n")
	} else {
		b.WriteString("| Scope | Subject | Predicate | Object | Origin | Valid From | Evidence |\n")
		b.WriteString("| --- | --- | --- | --- | --- | --- | --- |\n")
		cleanCell := func(s string) string {
			s = strings.Join(strings.Fields(s), " ")
			return strings.ReplaceAll(s, "|", `\|`)
		}
		wiki := func(s string) string {
			c := cleanCell(s)
			if !wikilinks || c == "" {
				return c
			}
			safe := strings.NewReplacer("[", "", "]", "").Replace(c)
			return "[[" + safe + "]]"
		}
		for _, f := range p.Facts {
			fmt.Fprintf(&b, "| `%s` | %s | `%s` | %s | %s | %s | `%s` |\n",
				strings.ReplaceAll(cleanCell(f.Scope), "`", "'"),
				wiki(f.Subject),
				strings.ReplaceAll(cleanCell(f.Predicate), "`", "'"),
				wiki(f.Object),
				cleanCell(f.Origin),
				formatExportTime(f.ValidFrom),
				strings.ReplaceAll(cleanCell(f.EvidenceID), "`", "'"),
			)
		}
		b.WriteString("\n")
	}

	// Memories grouped by scope
	b.WriteString("## Memories\n\n")
	if len(p.Memories) == 0 {
		b.WriteString("_(no memories recorded)_\n")
		return b.String()
	}
	byScope := map[string][]exportedMemory{}
	scopes := []string{}
	for _, m := range p.Memories {
		if _, exists := byScope[m.Scope]; !exists {
			scopes = append(scopes, m.Scope)
		}
		byScope[m.Scope] = append(byScope[m.Scope], m)
	}
	sort.Strings(scopes)
	for _, sc := range scopes {
		fmt.Fprintf(&b, "### Scope: `%s`\n\n", strings.ReplaceAll(sc, "`", "'"))
		for _, m := range byScope[sc] {
			meta := []string{formatExportTime(m.CreatedAt)}
			if m.Source != "" {
				meta = append(meta, "source: "+m.Source)
			}
			if m.SessionID != "" {
				meta = append(meta, "session: "+m.SessionID)
			}
			fmt.Fprintf(&b, "#### `%s`\n\n", strings.ReplaceAll(m.ID, "`", "'"))
			fmt.Fprintf(&b, "_%s_\n\n", strings.Join(meta, " · "))
			b.WriteString(strings.TrimSpace(m.Content))
			b.WriteString("\n\n")
		}
	}
	return b.String()
}

func exportCmd() *cobra.Command {
	var format, scope, out string
	var includeStale, wikilinks bool
	var limit int
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export redacted local memories and active facts as Markdown or JSON",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format = strings.ToLower(strings.TrimSpace(format))
			if format != "md" && format != "markdown" && format != "json" {
				return fmt.Errorf("unsupported export format %q (want md or json)", format)
			}
			if format == "markdown" {
				format = "md"
			}
			if limit < 1 || limit > 5000 {
				return fmt.Errorf("limit must be between 1 and 5000")
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
			defer cancel()
			db, err := readMemoryDB()
			if err != nil {
				return err
			}
			defer db.Close()

			now := time.Now().UTC()
			memories, err := loadExportedMemories(ctx, db, scope, limit)
			if err != nil {
				return err
			}
			facts, factsTruncated, err := loadExportedFacts(ctx, db, scope, includeStale, now.UnixMilli())
			if err != nil {
				return err
			}
			payload := brainExportPayload{
				Protocol:       1,
				ExportedAt:     now.Format(time.RFC3339),
				Scope:          (redact.Redactor{}).Text(scope),
				Memories:       memories,
				Facts:          facts,
				FactsTruncated: factsTruncated,
				LocalOnly:      true,
			}

			var rendered string
			if format == "json" {
				var buf bytes.Buffer
				enc := json.NewEncoder(&buf)
				enc.SetEscapeHTML(false)
				enc.SetIndent("", "  ")
				if err := enc.Encode(payload); err != nil {
					return err
				}
				rendered = buf.String()
			} else {
				rendered = renderBrainMarkdown(payload, wikilinks)
			}

			if out == "" || out == "-" {
				_, err = io.WriteString(cmd.OutOrStdout(), rendered)
				return err
			}
			if err := writeBrainExport(out, rendered); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "exported %d memories and %d facts to %s\n", len(memories), len(facts), out)
			return err
		},
	}
	cmd.Flags().StringVar(&format, "format", "md", "export format: md or json")
	cmd.Flags().StringVar(&scope, "scope", "", "export only memories and facts in this scope (default: all scopes)")
	cmd.Flags().StringVarP(&out, "out", "o", "", "output file path (stdout when omitted or -)")
	cmd.Flags().BoolVar(&includeStale, "include-stale", false, "include facts whose source evidence content has changed")
	cmd.Flags().BoolVar(&wikilinks, "wikilinks", false, "format fact subjects and objects as Obsidian [[wikilinks]]")
	cmd.Flags().IntVar(&limit, "limit", 500, "maximum memories to export (1-5000)")
	return cmd
}
