package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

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
	Protocol   int              `json:"protocol"`
	ExportedAt string           `json:"exported_at"`
	Scope      string           `json:"scope,omitempty"`
	Memories   []exportedMemory `json:"memories"`
	Facts      []store.Fact     `json:"facts"`
	LocalOnly  bool             `json:"local_only"`
}

func loadExportedMemories(ctx context.Context, db *sql.DB, scope string, limit int) ([]exportedMemory, error) {
	q := "SELECT id, scope, substr(content,1,65536), COALESCE(source,''), COALESCE(session_id,''), created_at, COALESCE(updated_at,0) FROM memories"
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

func loadExportedFacts(ctx context.Context, db *sql.DB, scope string, includeStale bool, now int64) ([]store.Fact, error) {
	scopes := []string{}
	if scope != "" {
		scopes = append(scopes, scope)
	} else {
		rows, err := db.QueryContext(ctx, "SELECT DISTINCT scope FROM facts WHERE retracted_at IS NULL ORDER BY scope ASC")
		if err != nil {
			// Older DBs without facts table return error; fail gracefully only if table is absent.
			if strings.Contains(err.Error(), "no such table") {
				return []store.Fact{}, nil
			}
			return nil, fmt.Errorf("listing fact scopes: %w", err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				rows.Close()
				return nil, err
			}
			if strings.TrimSpace(s) != "" {
				scopes = append(scopes, s)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}

	facts := []store.Fact{}
	for _, sc := range scopes {
		res, err := store.QueryFacts(ctx, db, store.FactQuery{
			Scope:        sc,
			At:           now,
			KnownAt:      now,
			Limit:        100,
			IncludeStale: includeStale,
			EvidenceMode: "current",
		})
		if err != nil {
			return nil, fmt.Errorf("querying facts for scope %q: %w", sc, err)
		}
		for _, f := range res.Facts {
			facts = append(facts, readFact(f))
		}
	}
	return facts, nil
}

func formatExportTime(ms int64) string {
	if ms <= 0 {
		return "—"
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

func renderBrainMarkdown(p brainExportPayload, wikilinks bool) string {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("title: Trace Brain Knowledge Export\n")
	fmt.Fprintf(&b, "exported_at: %s\n", p.ExportedAt)
	if p.Scope != "" {
		fmt.Fprintf(&b, "scope: %s\n", strings.ReplaceAll(p.Scope, "\n", " "))
	} else {
		b.WriteString("scope: all\n")
	}
	fmt.Fprintf(&b, "memories: %d\n", len(p.Memories))
	fmt.Fprintf(&b, "facts: %d\n", len(p.Facts))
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
			facts, err := loadExportedFacts(ctx, db, scope, includeStale, now.UnixMilli())
			if err != nil {
				return err
			}
			payload := brainExportPayload{
				Protocol:   1,
				ExportedAt: now.Format(time.RFC3339),
				Scope:      (redact.Redactor{}).Text(scope),
				Memories:   memories,
				Facts:      facts,
				LocalOnly:  true,
			}

			var rendered string
			if format == "json" {
				raw, err := json.MarshalIndent(payload, "", "  ")
				if err != nil {
					return err
				}
				rendered = string(raw) + "\n"
			} else {
				rendered = renderBrainMarkdown(payload, wikilinks)
			}

			if out == "" || out == "-" {
				_, err = io.WriteString(cmd.OutOrStdout(), rendered)
				return err
			}
			if err := os.MkdirAll(filepath.Dir(out), 0700); err != nil {
				return err
			}
			if err := os.WriteFile(out, []byte(rendered), 0600); err != nil {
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
