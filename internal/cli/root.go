package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/ignore"
	"github.com/UseTrace-SI/trace-brain/internal/redact"
	"github.com/UseTrace-SI/trace-brain/internal/store"
	"github.com/UseTrace-SI/trace-brain/internal/version"
	"github.com/spf13/cobra"
)

// readRedacted re-applies redaction to stored scope/content on read. This
// mirrors store.Get and the MCP read paths so legacy or externally written
// rows cannot surface unredacted secrets through CLI output.
func readRedacted(scope, content string) (string, string) {
	r := redact.Redactor{}
	return r.Text(scope), r.Text(content)
}

// truncateRedactedRunes caps already-redacted text at maxRunes without cutting
// inside a redaction marker, reporting whether truncation occurred.
func truncateRedactedRunes(text string, maxRunes int) (string, bool) {
	if maxRunes <= 0 {
		return "", text != ""
	}
	count := 0
	cut := len(text)
	truncated := false
	for i := range text {
		if count == maxRunes {
			cut = i
			truncated = true
			break
		}
		count++
	}
	if !truncated {
		return text, false
	}
	window := max(0, cut-64)
	if open := strings.LastIndex(text[window:cut], "⟨redacted:"); open >= 0 && !strings.Contains(text[window+open:cut], "⟩") {
		cut = window + open
	}
	return text[:cut], true
}

func parseRecencyWeight(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("invalid recency weight %q", s)
	}
	if v < 0 {
		return 0, fmt.Errorf("recency weight must be non-negative")
	}
	return v, nil
}

func parseRecencyHalfLifeDays(s string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	if v, err := strconv.Atoi(s); err == nil {
		if v <= 0 {
			return 0, fmt.Errorf("recency half-life must be positive")
		}
		return v, nil
	}
	if strings.HasSuffix(s, "d") {
		if v, err := strconv.Atoi(strings.TrimSuffix(s, "d")); err == nil {
			if v <= 0 {
				return 0, fmt.Errorf("recency half-life must be positive")
			}
			return v, nil
		}
	}
	if dur, err := time.ParseDuration(s); err == nil {
		if dur <= 0 {
			return 0, fmt.Errorf("recency half-life must be positive")
		}
		days := int(dur.Hours() / 24)
		if days < 1 {
			days = 1
		}
		return days, nil
	}
	return 0, fmt.Errorf("invalid recency half-life %q", s)
}

var dbPath string

func newRoot() *cobra.Command {
	return newRootWithModelProvider(localModelProvider)
}

func newRootWithModelProvider(factory modelFactory) *cobra.Command {
	root := &cobra.Command{Use: "trace-brain", Short: "Continuous memory over Trace history", Version: buildVersion()}
	root.SetVersionTemplate("trace-brain {{.Version}}\n")
	root.PersistentFlags().StringVar(&dbPath, "db", "", "memory database path (default: $"+databaseEnv+", else the repository's .trace-brain/memory.db, or .trace/brain/memory.db when Trace manages the repository)")
	root.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error {
		if err := resolveDatabase(root.PersistentFlags().Changed("db")); err != nil {
			return err
		}
		// Default Trace history paths are relative to the repository root,
		// not to the subdirectory a command runs in.
		if flag := cmd.Flags().Lookup("trace-db"); flag != nil && !flag.Changed && flag.Value.String() != "" && !filepath.IsAbs(flag.Value.String()) {
			if err := flag.Value.Set(projectFile(flag.Value.String())); err != nil {
				return err
			}
		}
		return nil
	}
	root.AddCommand(versionCmd())
	root.AddCommand(&cobra.Command{Use: "capabilities", Short: "Report retrieval modes and network policy without probing services", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"protocol": version.CompanionProtocol, "retrieval": map[string]any{"default": "sqlite_bm25", "legacy_semantic_flag": "hashed_words", "learned": "explicit_local_ollama", "model_service": "not_probed", "mcp_learned": "owner_opt_in_pinned_local_model", "mcp_learned_default": false}, "context_network": false, "memory_lifecycle": []string{"get", "update", "history", "forget", "verify_references"}, "consolidation": map[string]any{"review_queue": true, "kinds": []string{"merge", "supersede", "synthesis", "distill"}, "undo": true, "deterministic_scan": "offline_rules", "synthesis": "explicit_local_ollama", "distillation": "offline_rules"}, "workspace_retrieval": "explicit_read_only_databases", "documents": map[string]any{"sources": "explicit_local_text_and_office_body", "formats": []string{"md", "markdown", "txt", "rst", "docx", "pdf", "xlsx", "pptx"}, "docx_input_bytes": 2097152, "docx_text_bytes": 131072, "docx_xml_bytes": 4194304, "remote_connectors": false, "hosted_publication": false}, "facts": map[string]any{"input": "explicit_and_extracted_evidence_linked_claims", "temporal": "validity_and_recorded_time", "evidence": "current_or_captured_hash", "captured_evidence_budget_bytes": 33554432, "automatic_extraction": "offline_rules_on_setup_and_refresh", "learned_extraction": "explicit_local_ollama", "invalidation": "derived_from_newer_contradicting_claims", "source_verified": false}})
	}})
	root.AddCommand(statusCmd())
	root.AddCommand(rememberCmd())
	root.AddCommand(getCmd())
	root.AddCommand(updateCmd())
	root.AddCommand(forgetCmd())
	root.AddCommand(historyCmd())
	root.AddCommand(verifyCmd())
	root.AddCommand(workspaceCmd())
	root.AddCommand(documentsCmd())
	root.AddCommand(docsCmd())
	root.AddCommand(factsCmd())
	root.AddCommand(consolidateCmd())
	root.AddCommand(embedCmd(factory))
	root.AddCommand(semanticCmd(factory))
	root.AddCommand(recallCmd())
	root.AddCommand(queryCmd())
	root.AddCommand(overviewCmd())
	root.AddCommand(briefCmd())
	root.AddCommand(doctorCmd())
	root.AddCommand(stopCmd())
	root.AddCommand(extractCmd())
	root.AddCommand(watchCmd())
	root.AddCommand(vizCmd())
	root.AddCommand(dashCmd())
	root.AddCommand(setupCmd())
	root.AddCommand(webhookCmd())
	root.AddCommand(patternsCmd())
	root.AddCommand(mcpCmd(factory))
	root.AddCommand(contextCmd(factory))
	root.AddCommand(refreshCmd())
	root.AddCommand(exportCmd())
	return root
}

func Execute() error {
	return newRoot().Execute()
}

func openDB() (*sql.DB, error) {
	return openDBAt(dbPath)
}

func openDBAt(targetPath string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(targetPath), 0700); err != nil {
		return nil, err
	}
	db, err := store.Open(targetPath)
	if err != nil {
		return nil, err
	}
	// Best effort: a repository without Git, or a read-only exclude file,
	// leaves the database usable; doctor reports a missing exclusion.
	if targetPath == dbPath {
		_ = excludeStandaloneDatabase(context.Background())
	}
	attachWebhooksAt(db, targetPath)
	return db, nil
}

func closeDB(db *sql.DB) {
	_ = store.Close(db)
}

func requireExistingDB() error {
	if _, err := os.Stat(dbPath); err != nil {
		return fmt.Errorf("memory index is unavailable")
	}
	return nil
}

// Version is set by the coordinated Trace bundle build
// (trace-platform scripts/build-stack.mjs links
// -X github.com/UseTrace-SI/trace-brain/internal/cli.Version). New release
// builds may set internal/version instead; this symbol keeps working.
var Version = "dev"

// buildVersion is Version when the bundle build set it, otherwise
// internal/version (linker values, then the module version recorded by
// `go install module@version`), otherwise "dev".
func buildVersion() string {
	return version.Get(Version).Version
}

func versionCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{Use: "version", Short: "Print the trace-brain release version", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(version.Get(Version))
		}
		_, err := fmt.Fprintln(cmd.OutOrStdout(), "trace-brain "+buildVersion())
		return err
	}}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print name, version, commit, build date, Go version and companion protocol as JSON")
	return cmd
}

func statusCmd() *cobra.Command {
	return &cobra.Command{Use: "status", Short: "Print the number of stored memories", RunE: func(cmd *cobra.Command, args []string) error {
		db, err := readMemoryDB()
		if err != nil {
			return err
		}
		defer db.Close()
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM memories").Scan(&n); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "memories: %d\n", n)
		return nil
	}}
}

func rememberCmd() *cobra.Command {
	var scope string
	var global bool
	cmd := &cobra.Command{Use: "remember <content>", Short: "Save a local manual memory (redacted, up to 64 KiB) and print its ID", Args: cobra.MinimumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		content := strings.Join(args, " ")
		db, err := openDB()
		if err != nil {
			return err
		}
		defer closeDB(db)
		id, err := store.NewMemoryID(cmd.Context(), db)
		if err != nil {
			return err
		}
		if global {
			scope = "global"
		}
		if scope == "" {
			scope = "project"
		}
		if err := store.Remember(cmd.Context(), db, id, scope, content, "manual", time.Now().UnixMilli()); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "remembered %s\n", id)
		return nil
	}}
	cmd.Example = `  trace-brain remember "We decided to keep migrations in Go code"
  trace-brain remember --scope internal/store "Open applies numbered schema migrations"
  trace-brain remember --global "Shared across repositories"`
	cmd.Flags().StringVar(&scope, "scope", "", "memory scope path")
	cmd.Flags().BoolVar(&global, "global", false, "store the memory with global scope, not tied to the current repository")
	return cmd
}

func recallCmd() *cobra.Command {
	var recencyWeight string
	var recencyHalfLife string
	cmd := &cobra.Command{Use: "recall <query>", Short: "Search memories by keyword and print up to 20 ranked results", Args: cobra.MinimumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		query := strings.Join(args, " ")
		if _, err := store.QueryTerms(query); err != nil {
			return err
		}
		db, err := readMemoryDB()
		if err != nil {
			return err
		}
		defer db.Close()
		rw, err := parseRecencyWeight(recencyWeight)
		if err != nil {
			return err
		}
		hlDays, err := parseRecencyHalfLifeDays(recencyHalfLife)
		if err != nil {
			return err
		}
		results, err := store.Search(cmd.Context(), db, store.SearchOpts{Query: query, Limit: 20, RecencyWeight: rw, RecencyHalfLifeDays: hlDays})
		if err != nil {
			return err
		}
		for _, m := range results {
			fmt.Fprintf(cmd.OutOrStdout(), "[%s] %s: %s\n", m.ID, m.Scope, m.Content)
		}
		return nil
	}}
	cmd.Long = `Search memories by keyword. Words are matched literally with English
stemming ("test" finds "tests"). Common stopwords are ignored. Code identifiers
can match camel case or underscores. Memories containing every word rank first,
then by relevance, including word proximity, recency and a manual note boost.
Prints "[id] scope: content" with redacted excerpts of up to 2,048 characters.`
	cmd.Example = `  trace-brain recall flaky tests
  trace-brain recall "database migration"`
	cmd.Flags().StringVar(&recencyWeight, "recency-weight", "", "recency term weight (default 0.15)")
	cmd.Flags().StringVar(&recencyWeight, "recency", "", "recency term weight (default 0.15)")
	cmd.Flags().StringVar(&recencyWeight, "recency-factor", "", "recency term weight (default 0.15)")
	cmd.Flags().StringVar(&recencyWeight, "recency-boost", "", "recency term weight (default 0.15)")
	cmd.Flags().StringVar(&recencyHalfLife, "recency-half-life", "", "recency half-life in days (default 30)")
	cmd.Flags().StringVar(&recencyHalfLife, "recency-days", "", "recency half-life in days (default 30)")
	cmd.Flags().StringVar(&recencyHalfLife, "half-life-days", "", "recency half-life in days (default 30)")
	return cmd
}

func queryCmd() *cobra.Command {
	cmd := recallCmd()
	cmd.Use = "query <query>"
	cmd.Short = "Alias of recall: search memories by keyword"
	cmd.Example = `  trace-brain query retry policy`
	return cmd
}

func overviewCmd() *cobra.Command {
	return &cobra.Command{Use: "overview", Short: "Print a short summary of the memory database", RunE: func(cmd *cobra.Command, args []string) error {
		db, err := readMemoryDB()
		if err != nil {
			return err
		}
		defer db.Close()
		fmt.Fprintln(cmd.OutOrStdout(), "Trace Brain overview")
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM memories").Scan(&n); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "  memories: %d\n", n)
		return nil
	}}
}

func briefCmd() *cobra.Command {
	var recencyWeight string
	var recencyHalfLife string
	cmd := &cobra.Command{Use: "brief <task>", Short: "List up to 10 memories relevant to a task description", Args: cobra.MinimumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		task := strings.Join(args, " ")
		if _, err := store.QueryTerms(task); err != nil {
			return err
		}
		// The header echoes words from the task redacted as a whole, so a
		// split secret never appears; the search itself uses the raw words.
		terms := store.DisplayTerms(task)
		db, err := readMemoryDB()
		if err != nil {
			return err
		}
		defer db.Close()
		rw, err := parseRecencyWeight(recencyWeight)
		if err != nil {
			return err
		}
		hlDays, err := parseRecencyHalfLifeDays(recencyHalfLife)
		if err != nil {
			return err
		}
		results, err := store.Search(cmd.Context(), db, store.SearchOpts{Query: task, Limit: 10, RecencyWeight: rw, RecencyHalfLifeDays: hlDays})
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Brief for: %s\n", strings.Join(terms, " "))
		for _, m := range results {
			fmt.Fprintf(cmd.OutOrStdout(), "- %s\n", m.Content)
		}
		return nil
	}}
	cmd.Example = `  trace-brain brief "fix the flaky integration tests"`
	cmd.Flags().StringVar(&recencyWeight, "recency-weight", "", "recency term weight (default 0.15)")
	cmd.Flags().StringVar(&recencyWeight, "recency", "", "recency term weight (default 0.15)")
	cmd.Flags().StringVar(&recencyWeight, "recency-factor", "", "recency term weight (default 0.15)")
	cmd.Flags().StringVar(&recencyWeight, "recency-boost", "", "recency term weight (default 0.15)")
	cmd.Flags().StringVar(&recencyHalfLife, "recency-half-life", "", "recency half-life in days (default 30)")
	cmd.Flags().StringVar(&recencyHalfLife, "recency-days", "", "recency half-life in days (default 30)")
	cmd.Flags().StringVar(&recencyHalfLife, "half-life-days", "", "recency half-life in days (default 30)")
	return cmd
}

func setupCmd() *cobra.Command {
	return &cobra.Command{Use: "setup [trace.db]", Args: cobra.MaximumNArgs(1), Short: "Import memories from a Trace repository", RunE: func(cmd *cobra.Command, args []string) error {
		traceDB := projectFile(traceDatabase)
		if len(args) > 0 {
			traceDB = args[0]
		}
		started := time.Now()
		if err := importTrace(cmd.Context(), cmd.OutOrStdout(), traceDB, "", false); err != nil {
			return err
		}
		return writeExtractionText(cmd.OutOrStdout(), extractAfterImport(cmd.Context(), started))
	}}
}

func dashCmd() *cobra.Command {
	return &cobra.Command{Use: "dash", Short: "Print the memory count and the 10 most recent memories", RunE: func(cmd *cobra.Command, args []string) error {
		db, err := readMemoryDB()
		if err != nil {
			return err
		}
		defer db.Close()
		fmt.Fprintln(cmd.OutOrStdout(), "=== trace-brain dashboard ===")
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM memories").Scan(&n); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "memories: %d\n", n)
		rows, err := db.Query("SELECT id, scope, substr(content, 1, 65537) FROM memories ORDER BY created_at DESC LIMIT 10")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, scope, content string
			if err := rows.Scan(&id, &scope, &content); err != nil {
				return err
			}
			scope, content = readRedacted(scope, content)
			content, _ = truncateRedactedRunes(content, 2048)
			fmt.Fprintf(cmd.OutOrStdout(), "  [%s] %s: %s\n", id, scope, content)
		}
		return rows.Err()
	}}
}

func vizCmd() *cobra.Command {
	return &cobra.Command{Use: "viz", Short: "Write viz.html beside the database showing up to 1,000 recent memories", RunE: func(cmd *cobra.Command, args []string) error {
		db, err := readMemoryDB()
		if err != nil {
			return err
		}
		defer db.Close()
		path := filepath.Join(filepath.Dir(dbPath), "viz.html")
		ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
		defer cancel()
		truncated, err := renderVisualization(ctx, db, path)
		if err != nil {
			return err
		}
		if truncated {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "wrote %s (truncated to %d most recent memories)\n", path, vizLimit)
		} else {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "wrote %s\n", path)
		}
		return err
	}}
}

func extractCmd() *cobra.Command {
	var agentCmd, traceDB string
	cmd := &cobra.Command{Use: "extract", Short: "Extract memories from Trace sessions using an agent", RunE: func(cmd *cobra.Command, args []string) error {
		return importTrace(cmd.Context(), cmd.OutOrStdout(), traceDB, agentCmd, true)
	}}
	cmd.Flags().StringVar(&agentCmd, "agent", "", "agent command to run (reads prompt on stdin, writes memory on stdout)")
	cmd.Flags().StringVar(&traceDB, "trace-db", ".trace/trace.db", "path to Trace database")
	return cmd
}

func doctorCmd() *cobra.Command {
	return &cobra.Command{Use: "doctor", Short: "Open the memory database (creating it or applying pending schema migrations) and report ok", RunE: func(cmd *cobra.Command, args []string) error {
		db, err := openDB()
		if err != nil {
			return fmt.Errorf("database: %w", err)
		}
		defer closeDB(db)
		fmt.Fprintln(cmd.OutOrStdout(), "trace-brain doctor: ok")
		absolute, _ := filepath.Abs(dbPath)
		fmt.Fprintf(cmd.OutOrStdout(), "database: %s\n", absolute)
		if legacy, err := store.ListLegacyWebhooks(cmd.Context(), db); err == nil && len(legacy) > 0 {
			fmt.Fprintf(cmd.OutOrStdout(), "warning: %d webhook(s) stored in the database by an older release are not used; see trace-brain webhook --help\n", len(legacy))
		}
		if databaseResolved && filepath.Base(filepath.Dir(dbPath)) == ".trace-brain" && projectRoot != "" && ignore.IsGitRepository(projectRoot) {
			if excluded, err := standaloneExcluded(cmd.Context(), projectRoot); err == nil && !excluded {
				fmt.Fprintln(cmd.OutOrStdout(), "git exclude: .trace-brain/ is not excluded; add it to .git/info/exclude")
			}
		}
		if projectRoot != "" {
			strays, truncated := strayDatabases(projectRoot, dbPath)
			for _, stray := range strays {
				fmt.Fprintf(cmd.OutOrStdout(), "warning: another Brain database at %s is not used from here\n", stray)
			}
			if len(strays) > 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "  read it with: trace-brain --db <path> export --format md\n  search both with: trace-brain workspace query --databases %s,<path> <words>\n", absolute)
			}
			if truncated {
				fmt.Fprintln(cmd.OutOrStdout(), "note: the search for other Brain databases stopped early in a large tree")
			}
		}
		if redact.PersistentMarkerKey() {
			path, _ := redact.CheckMarkerKey()
			fmt.Fprintf(cmd.OutOrStdout(), "redaction markers: shared key %s\n", path)
		} else {
			_, err := redact.CheckMarkerKey()
			fmt.Fprintf(cmd.OutOrStdout(), "redaction markers: per-process key (shared key unavailable: %v)\n", err)
		}
		return nil
	}}
}
