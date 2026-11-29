package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/store"
	"github.com/spf13/cobra"
)

type workspaceMemory struct {
	Database string `json:"database"`
	Rank     int    `json:"rank"`
	memoryItem
}
type workspaceSource struct {
	Database string `json:"database"`
	Status   string `json:"status"`
}

func workspaceCmd() *cobra.Command {
	root := &cobra.Command{Use: "workspace", Short: "Read explicitly selected project memories without copying them"}
	var paths []string
	var limit int
	var scope string
	query := &cobra.Command{Use: "query <words>", Short: "Federate bounded keyword retrieval across local databases", Args: cobra.MinimumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if len(paths) == 0 || len(paths) > 16 {
			return fmt.Errorf("select 1–16 --databases paths")
		}
		if limit < 1 || limit > 50 {
			return fmt.Errorf("limit must be 1–50")
		}
		text := strings.Join(args, " ")
		if _, err := store.QueryTerms(text); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
		defer cancel()
		items := []workspaceMemory{}
		sources := []workspaceSource{}
		seen := map[string]bool{}
		for _, path := range paths {
			if len(path) > 4096 {
				return fmt.Errorf("database path exceeds 4096 bytes")
			}
			path, err := filepath.Abs(path)
			if err != nil {
				return err
			}
			if canonical, e := filepath.EvalSymlinks(path); e == nil {
				path = canonical
			}
			if seen[path] {
				continue
			}
			seen[path] = true
			source := workspaceSource{Database: path, Status: "ready"}
			db, err := openReadOnlyMemory(path)
			if err != nil {
				source.Status = "unavailable"
				sources = append(sources, source)
				continue
			}
			results, err := store.Search(ctx, db, store.SearchOpts{Query: text, Scope: scope, Limit: limit})
			db.Close()
			ranked := []workspaceMemory{}
			for _, m := range results {
				item := memoryItem{ID: m.ID, Scope: m.Scope, Content: m.Content, Source: m.Source, SessionID: m.SessionID, TurnID: m.TurnID, CreatedAt: m.CreatedAt}
				ranked = append(ranked, workspaceMemory{Database: path, Rank: len(ranked) + 1, memoryItem: item})
			}
			if err != nil {
				source.Status = "unavailable"
			} else {
				items = append(items, ranked...)
			}
			sources = append(sources, source)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		// BM25 magnitudes from different corpora are not comparable. Use each
		// source's rank, with deterministic recency/database/ID ties.
		sort.Slice(items, func(i, j int) bool {
			a, b := items[i], items[j]
			if a.Rank != b.Rank {
				return a.Rank < b.Rank
			}
			if a.CreatedAt != b.CreatedAt {
				return a.CreatedAt > b.CreatedAt
			}
			if a.Database != b.Database {
				return a.Database < b.Database
			}
			return a.ID < b.ID
		})
		if len(items) > limit {
			items = items[:limit]
		}
		partial := false
		for _, source := range sources {
			partial = partial || source.Status != "ready"
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"protocol": 1, "ranking": "source_rank_then_recency", "partial": partial, "sources": sources, "memories": items})
	}}
	query.Flags().StringSliceVar(&paths, "databases", nil, "explicit memory database paths (repeatable or comma-separated)")
	query.Flags().IntVar(&limit, "limit", 20, "maximum combined memories (1–50)")
	query.Flags().StringVar(&scope, "scope", "", "exact memory scope filter")
	root.AddCommand(query)

	// Workspace manifests.
	type workspaceManifest struct {
		Name      string   `json:"name"`
		Members   []string `json:"members"`
		CreatedAt int64    `json:"created_at"`
	}
	manifestPath := func(name string) (string, error) {
		if name == "" || strings.ContainsAny(name, "/\\") || name == "." || name == ".." {
			return "", fmt.Errorf("invalid workspace name")
		}
		dir := filepath.Join(".trace-brain", "workspaces")
		if err := os.MkdirAll(dir, 0700); err != nil {
			return "", err
		}
		return filepath.Join(dir, name+".json"), nil
	}
	loadManifest := func(name string) (workspaceManifest, string, error) {
		path, err := manifestPath(name)
		if err != nil {
			return workspaceManifest{}, "", err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return workspaceManifest{}, path, err
		}
		var m workspaceManifest
		if err := json.Unmarshal(data, &m); err != nil {
			return workspaceManifest{}, path, err
		}
		if m.Name == "" {
			m.Name = name
		}
		return m, path, nil
	}
	saveManifest := func(m workspaceManifest) (string, error) {
		path, err := manifestPath(m.Name)
		if err != nil {
			return "", err
		}
		if m.Members == nil {
			m.Members = []string{}
		}
		data, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			return "", err
		}
		return path, nil
	}

	create := &cobra.Command{Use: "create <name>", Args: cobra.ExactArgs(1), Short: "Create a named workspace manifest", RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		if existing, path, err := loadManifest(name); err == nil {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"name": name, "created": false, "manifest": path, "members": existing.Members})
		}
		m := workspaceManifest{Name: name, Members: []string{}, CreatedAt: time.Now().UnixMilli()}
		path, err := saveManifest(m)
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"name": name, "created": true, "manifest": path})
	}}
	root.AddCommand(create)

	add := &cobra.Command{Use: "add <name> <path>", Args: cobra.ExactArgs(2), Short: "Add a member repository to a workspace", RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		member, err := filepath.Abs(args[1])
		if err != nil {
			return err
		}
		m, _, err := loadManifest(name)
		if err != nil {
			// auto-create
			m = workspaceManifest{Name: name, Members: []string{}, CreatedAt: time.Now().UnixMilli()}
		}
		for _, existing := range m.Members {
			if existing == member {
				path, _ := saveManifest(m)
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"name": name, "member": member, "added": false, "manifest": path})
			}
		}
		m.Members = append(m.Members, member)
		path, err := saveManifest(m)
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"name": name, "member": member, "added": true, "manifest": path})
	}}
	root.AddCommand(add)

	memberBrainDB := func(member string) string {
		candidates := []string{
			filepath.Join(member, ".trace", "brain", "memory.db"),
			filepath.Join(member, ".trace-brain", "memory.db"),
		}
		for _, c := range candidates {
			if _, err := os.Stat(c); err == nil {
				return c
			}
		}
		return filepath.Join(member, ".trace", "brain", "memory.db")
	}
	memberTraceDB := func(member string) string {
		candidates := []string{
			filepath.Join(member, ".trace", "trace.db"),
			filepath.Join(member, "trace.db"),
		}
		for _, c := range candidates {
			if _, err := os.Stat(c); err == nil {
				return c
			}
		}
		return filepath.Join(member, ".trace", "trace.db")
	}

	refresh := &cobra.Command{Use: "refresh <name>", Args: cobra.ExactArgs(1), Short: "Refresh each member brain store", RunE: func(cmd *cobra.Command, args []string) error {
		m, _, err := loadManifest(args[0])
		if err != nil {
			return err
		}
		results := []map[string]any{}
		for _, member := range m.Members {
			started := time.Now()
			oldDB := dbPath
			dbPath = memberBrainDB(member)
			traceDB := memberTraceDB(member)
			status := "ready"
			var refreshErr error
			if _, err := os.Stat(traceDB); err == nil {
				if err := importTrace(cmd.Context(), io.Discard, traceDB, "", false); err != nil {
					status = "import_failed"
					refreshErr = err
				} else {
					_ = extractAfterImport(cmd.Context(), started)
				}
			} else {
				db, err := openDB()
				if err != nil {
					status = "unavailable"
					refreshErr = err
				} else {
					db.Close()
				}
			}
			dbPath = oldDB
			entry := map[string]any{"member": member, "database": memberBrainDB(member), "status": status}
			if refreshErr != nil {
				entry["error"] = refreshErr.Error()
			}
			results = append(results, entry)
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"workspace": m.Name, "members": results})
	}}
	root.AddCommand(refresh)

	// inspect subcommands
	runMemberSearch := func(name, query string) (map[string]any, error) {
		m, _, err := loadManifest(name)
		if err != nil {
			return nil, err
		}
		terms := []string{}
		if strings.TrimSpace(query) != "" {
			t, err := store.QueryTerms(query)
			if err != nil {
				return nil, err
			}
			terms = t
		}
		items := []workspaceMemory{}
		sources := []workspaceSource{}
		seen := map[string]bool{}
		for _, member := range m.Members {
			dbPathMember := memberBrainDB(member)
			if seen[dbPathMember] {
				continue
			}
			seen[dbPathMember] = true
			source := workspaceSource{Database: dbPathMember, Status: "ready"}
			db, err := openReadOnlyMemory(dbPathMember)
			if err != nil {
				source.Status = "unavailable"
				sources = append(sources, source)
				continue
			}
			results, err := store.Search(context.Background(), db, store.SearchOpts{Query: query, Limit: 20})
			db.Close()
			if err != nil {
				source.Status = "unavailable"
			} else {
				for _, r := range results {
					item := memoryItem{ID: r.ID, Scope: r.Scope, Content: r.Content, Source: r.Source, SessionID: r.SessionID, TurnID: r.TurnID, CreatedAt: r.CreatedAt}
					items = append(items, workspaceMemory{Database: dbPathMember, Rank: len(items) + 1, memoryItem: item})
				}
			}
			sources = append(sources, source)
		}
		_ = terms
		partial := false
		for _, s := range sources {
			if s.Status != "ready" {
				partial = true
			}
		}
		return map[string]any{
			"workspace": m.Name,
			"query":     query,
			"partial":   partial,
			"sources":   sources,
			"memories":  items,
		}, nil
	}

	inspect := &cobra.Command{Use: "inspect", Short: "Inspect a workspace"}
	for _, kind := range []string{"context", "impact", "graph", "query", "review"} {
		k := kind
		sub := &cobra.Command{Use: k + " <name> <query>", Args: cobra.MinimumNArgs(2), Short: "Inspect workspace " + k, RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			query := strings.Join(args[1:], " ")
			if k == "query" || k == "context" {
				report, err := runMemberSearch(name, query)
				if err != nil {
					return err
				}
				report["kind"] = k
				return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
			}
			// graph/impact/review: include facts
			m, _, err := loadManifest(name)
			if err != nil {
				return err
			}
			report, err := runMemberSearch(name, query)
			if err != nil {
				return err
			}
			facts := []store.Fact{}
			sources := []workspaceSource{}
			seen := map[string]bool{}
			for _, member := range m.Members {
				dbPathMember := memberBrainDB(member)
				if seen[dbPathMember] {
					continue
				}
				seen[dbPathMember] = true
				source := workspaceSource{Database: dbPathMember, Status: "ready"}
				db, err := openReadOnlyMemory(dbPathMember)
				if err != nil {
					source.Status = "unavailable"
					sources = append(sources, source)
					continue
				}
				var opts store.FactQuery
				opts.Scope = "project"
				opts.At = time.Now().UnixMilli()
				opts.KnownAt = opts.At
				opts.Limit = 50
				opts.Entity = query
				res, err := store.QueryFacts(context.Background(), db, opts)
				db.Close()
				if err != nil {
					source.Status = "unavailable"
				} else {
					for i := range res.Facts {
						res.Facts[i] = readFact(res.Facts[i])
					}
					facts = append(facts, res.Facts...)
				}
				sources = append(sources, source)
			}
			report["kind"] = k
			report["facts"] = facts
			report["sources"] = sources
			return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
		}}
		inspect.AddCommand(sub)
	}
	root.AddCommand(inspect)

	return root
}
