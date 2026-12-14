package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/platform"
	"github.com/UseTrace-SI/trace-brain/internal/redact"
	"github.com/UseTrace-SI/trace-brain/internal/store"
	"github.com/UseTrace-SI/trace-brain/internal/workspace"
	"github.com/spf13/cobra"
)

const maxWorkspaceMembers = 16

type workspaceMemory struct {
	Database string `json:"database"`
	Rank     int    `json:"rank"`
	memoryItem
}
type workspaceSource struct {
	Database string `json:"database"`
	Status   string `json:"status"`
}

func memberBrainDB(member string) string {
	return databaseFor(member)
}

func workspaceCmd() *cobra.Command {
	root := &cobra.Command{Use: "workspace", Short: "Read explicitly selected project memories without copying them"}
	var paths []string
	var limit int
	var scope string
	query := &cobra.Command{Use: "query <words>", Short: "Federate bounded keyword retrieval across local databases", Args: cobra.MinimumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		sources, err := workspace.LocalSources(paths)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
		defer cancel()
		report, err := workspace.Search(ctx, sources, strings.Join(args, " "), scope, limit)
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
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
	manifestPath := func(name string, createDir bool) (string, error) {
		if name == "" || strings.ContainsAny(name, "/\\") || name == "." || name == ".." {
			return "", fmt.Errorf("invalid workspace name")
		}
		dir := projectFile(filepath.Join(".trace-brain", "workspaces"))
		if createDir {
			if err := os.MkdirAll(dir, 0700); err != nil {
				return "", err
			}
		}
		return filepath.Join(dir, name+".json"), nil
	}
	loadManifest := func(name string) (workspaceManifest, string, error) {
		path, err := manifestPath(name, false)
		if err != nil {
			return workspaceManifest{}, "", err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return workspaceManifest{}, path, err
		}
		if !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return workspaceManifest{}, path, fmt.Errorf("workspace manifest must be a regular file of at most 1 MiB")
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
		path, err := manifestPath(m.Name, true)
		if err != nil {
			return "", err
		}
		if m.Members == nil {
			m.Members = []string{}
		}
		if len(m.Members) > maxWorkspaceMembers {
			return "", fmt.Errorf("workspace exceeds %d member limit", maxWorkspaceMembers)
		}
		data, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return "", err
		}
		tmp, err := os.CreateTemp(filepath.Dir(path), ".workspace-*.json")
		if err != nil {
			return "", err
		}
		defer os.Remove(tmp.Name())
		if err := tmp.Chmod(0o600); err != nil {
			tmp.Close()
			return "", err
		}
		if _, err := tmp.Write(append(data, '\n')); err != nil {
			tmp.Close()
			return "", err
		}
		if err := tmp.Sync(); err != nil {
			tmp.Close()
			return "", err
		}
		if err := tmp.Close(); err != nil {
			return "", err
		}
		if err := platform.Rename(tmp.Name(), path); err != nil {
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
			if !os.IsNotExist(err) {
				return err
			}
			// auto-create
			m = workspaceManifest{Name: name, Members: []string{}, CreatedAt: time.Now().UnixMilli()}
		}
		for _, existing := range m.Members {
			if existing == member {
				path, err := saveManifest(m)
				if err != nil {
					return err
				}
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"name": name, "member": member, "added": false, "manifest": path})
			}
		}
		if len(m.Members) >= maxWorkspaceMembers {
			return fmt.Errorf("workspace exceeds %d member limit", maxWorkspaceMembers)
		}
		m.Members = append(m.Members, member)
		path, err := saveManifest(m)
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"name": name, "member": member, "added": true, "manifest": path})
	}}
	root.AddCommand(add)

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
		if len(m.Members) > maxWorkspaceMembers {
			return fmt.Errorf("workspace exceeds %d member limit", maxWorkspaceMembers)
		}
		results := []map[string]any{}
		for _, member := range m.Members {
			started := time.Now()
			targetDB := memberBrainDB(member)
			traceDB := memberTraceDB(member)
			status := "ready"
			var refreshErr error
			if _, err := os.Stat(traceDB); err == nil {
				if err := importTraceTo(cmd.Context(), io.Discard, targetDB, traceDB, "", false); err != nil {
					status = "import_failed"
					refreshErr = err
				} else {
					_ = extractAfterImportAt(cmd.Context(), targetDB, started)
				}
			} else {
				db, err := openDBAt(targetDB)
				if err != nil {
					status = "unavailable"
					refreshErr = err
				} else {
					closeDB(db)
				}
			}
			entry := map[string]any{"member": member, "database": targetDB, "status": status}
			if refreshErr != nil {
				entry["error"] = refreshErr.Error()
			}
			results = append(results, entry)
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"workspace": m.Name, "members": results})
	}}
	root.AddCommand(refresh)

	// inspect subcommands delegate federated memory search to internal/workspace.Search.
	runMemberSearch := func(parentCtx context.Context, name, query string) (map[string]any, error) {
		m, _, err := loadManifest(name)
		if err != nil {
			return nil, err
		}
		if len(m.Members) > maxWorkspaceMembers {
			return nil, fmt.Errorf("workspace exceeds %d member limit", maxWorkspaceMembers)
		}
		if _, err := store.QueryTerms(query); err != nil {
			return nil, err
		}
		red := redact.Redactor{}
		if len(m.Members) == 0 {
			return map[string]any{
				"workspace": m.Name,
				"query":     red.Text(query),
				"partial":   false,
				"sources":   []workspace.SourceStatus{},
				"memories":  []workspace.Memory{},
			}, nil
		}
		memberDBs := make([]string, 0, len(m.Members))
		for _, member := range m.Members {
			memberDBs = append(memberDBs, memberBrainDB(member))
		}
		sources, err := workspace.LocalSources(memberDBs)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
		defer cancel()
		res, err := workspace.Search(ctx, sources, query, "", 20)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"workspace": m.Name,
			"query":     red.Text(query),
			"ranking":   res.Ranking,
			"partial":   res.Partial,
			"sources":   res.Sources,
			"memories":  res.Memories,
		}, nil
	}

	inspect := &cobra.Command{Use: "inspect", Short: "Inspect a workspace"}
	for _, kind := range []string{"context", "impact", "graph", "query", "review"} {
		k := kind
		sub := &cobra.Command{Use: k + " <name> <query>", Args: cobra.MinimumNArgs(2), Short: "Inspect workspace " + k, RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			query := strings.Join(args[1:], " ")
			if k == "query" || k == "context" {
				report, err := runMemberSearch(cmd.Context(), name, query)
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
			if len(m.Members) > maxWorkspaceMembers {
				return fmt.Errorf("workspace exceeds %d member limit", maxWorkspaceMembers)
			}
			report, err := runMemberSearch(cmd.Context(), name, query)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
			defer cancel()
			facts := []store.Fact{}
			sources := []workspaceSource{}
			seen := map[string]bool{}
			partial, _ := report["partial"].(bool)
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
					partial = true
					sources = append(sources, source)
					continue
				}
				var opts store.FactQuery
				opts.Scope = "project"
				opts.At = time.Now().UnixMilli()
				opts.KnownAt = opts.At
				opts.Limit = 50
				opts.Entity = query
				res, err := store.QueryFacts(ctx, db, opts)
				db.Close()
				if err != nil {
					source.Status = "unavailable"
					partial = true
				} else {
					for i := range res.Facts {
						if len(facts) >= 50 {
							break
						}
						facts = append(facts, readFact(res.Facts[i]))
					}
				}
				sources = append(sources, source)
			}
			report["kind"] = k
			report["facts"] = facts
			report["sources"] = sources
			report["partial"] = partial
			return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
		}}
		inspect.AddCommand(sub)
	}
	root.AddCommand(inspect)

	return root
}
