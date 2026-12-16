package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/UseTrace-SI/trace-brain/internal/platform"
	"github.com/UseTrace-SI/trace-brain/internal/redact"
	"github.com/UseTrace-SI/trace-brain/internal/store"
	"github.com/spf13/cobra"
	_ "modernc.org/sqlite"
)

// maxSupportedGraphSchemaVersion matches trace-graph's store.SchemaVersion.
// Older schemas (including 0) stay readable; newer schemas fail clearly.
const maxSupportedGraphSchemaVersion = 6

type staleFactItem struct {
	FactID         string   `json:"fact_id"`
	Subject        string   `json:"subject"`
	Predicate      string   `json:"predicate"`
	Object         string   `json:"object"`
	Status         string   `json:"status"` // verified | stale_missing | skipped
	MatchedFiles   []string `json:"matched_files,omitempty"`
	PoisonWarnings []string `json:"poison_warnings,omitempty"`
}

type staleCheckReport struct {
	GraphDB      string          `json:"graph_db"`
	Checked      int             `json:"checked"`
	Verified     int             `json:"verified"`
	StaleMissing int             `json:"stale_missing"`
	Poisoned     int             `json:"poisoned"`
	Truncated    bool            `json:"truncated,omitempty"`
	Items        []staleFactItem `json:"items"`
}

func factsCheckStaleCmd(scope *string) *cobra.Command {
	var graphDB, repo string
	var asJSON bool
	var limit int
	cmd := &cobra.Command{
		Use:   "check-stale",
		Short: "Cross-check symbol-linked facts against trace-graph to detect stale decisions and memory poisoning",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			db, err := readMemoryDB()
			if err != nil {
				return err
			}
			defer db.Close()
			gpath := resolveGraphDBPath(graphDB)
			repoRoot := repo
			if repoRoot == "" {
				repoRoot = projectRoot
			}
			if repoRoot == "" {
				repoRoot, _ = os.Getwd()
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
			defer cancel()
			report, err := checkFactsAgainstGraphForRepo(ctx, db, gpath, repoRoot, *scope, limit)
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "checked=%d verified=%d stale_missing=%d poisoned=%d\n", report.Checked, report.Verified, report.StaleMissing, report.Poisoned)
			for _, item := range report.Items {
				if item.Status == "stale_missing" || len(item.PoisonWarnings) > 0 {
					if len(item.PoisonWarnings) > 0 {
						fmt.Fprintf(cmd.OutOrStdout(), "  [%s] %s %s %s (fact=%s warnings=%s)\n", item.Status, item.Subject, item.Predicate, item.Object, item.FactID, strings.Join(item.PoisonWarnings, ","))
					} else {
						fmt.Fprintf(cmd.OutOrStdout(), "  [%s] %s %s %s (fact=%s)\n", item.Status, item.Subject, item.Predicate, item.Object, item.FactID)
					}
				}
			}
			if report.Truncated {
				fmt.Fprintln(cmd.OutOrStdout(), "(truncated; raise --limit or narrow --scope)")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&graphDB, "graph-db", "", "path to trace-graph SQLite database (default auto-detected beside memory.db)")
	cmd.Flags().StringVar(&repo, "repo", "", "canonical repository root to filter symbols in graph.db (default current project root)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output structured JSON report")
	cmd.Flags().IntVar(&limit, "limit", 100, "maximum active facts to check (1–100)")
	return cmd
}

func resolveGraphDBPath(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if dbPath != "" {
		sibling := filepath.Join(filepath.Dir(filepath.Dir(dbPath)), "graph", "graph.db")
		if _, err := os.Stat(sibling); err == nil {
			return sibling
		}
	}
	for _, candidate := range []string{projectFile(filepath.Join(".trace", "graph", "graph.db")), projectFile(filepath.Join(".trace-graph", "graph.db"))} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return projectFile(filepath.Join(".trace", "graph", "graph.db"))
}

func canonicalGraphRepo(repoPath string) string {
	repoPath = strings.TrimSpace(repoPath)
	if repoPath == "" {
		return ""
	}
	abs, err := filepath.Abs(repoPath)
	if err != nil {
		return repoPath
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

func inferGraphRepo(graphDBPath string) string {
	abs, err := filepath.Abs(graphDBPath)
	if err != nil {
		return ""
	}
	if filepath.Base(abs) != "graph.db" {
		return ""
	}
	parent := filepath.Dir(abs)
	if filepath.Base(parent) == ".trace-graph" {
		return canonicalGraphRepo(filepath.Dir(parent))
	}
	if filepath.Base(parent) == "graph" && filepath.Base(filepath.Dir(parent)) == ".trace" {
		return canonicalGraphRepo(filepath.Dir(filepath.Dir(parent)))
	}
	return ""
}

type graphLookup struct {
	repo         string
	hasReceivers bool
	hasScopes    bool
}

func checkFactsAgainstGraph(ctx context.Context, memDB *sql.DB, graphDBPath, scope string, limit int) (staleCheckReport, error) {
	return checkFactsAgainstGraphForRepo(ctx, memDB, graphDBPath, inferGraphRepo(graphDBPath), scope, limit)
}

func checkFactsAgainstGraphForRepo(ctx context.Context, memDB *sql.DB, graphDBPath, repoRoot, scope string, limit int) (staleCheckReport, error) {
	if limit < 1 || limit > 100 {
		return staleCheckReport{}, fmt.Errorf("limit must be 1–100")
	}
	absGraph, err := filepath.Abs(graphDBPath)
	if err != nil {
		return staleCheckReport{}, err
	}
	if _, err := os.Stat(absGraph); err != nil {
		return staleCheckReport{}, fmt.Errorf("graph database not found at %s: %w", absGraph, err)
	}
	gdb, err := sql.Open("sqlite", platform.FileURI(absGraph, "mode=ro&_pragma=busy_timeout(5000)"))
	if err != nil {
		return staleCheckReport{}, fmt.Errorf("opening graph database: %w", err)
	}
	defer gdb.Close()

	var graphVersion int
	if err := gdb.QueryRowContext(ctx, "PRAGMA user_version").Scan(&graphVersion); err != nil {
		return staleCheckReport{}, fmt.Errorf("reading graph schema version: %w", err)
	}
	if graphVersion > maxSupportedGraphSchemaVersion {
		return staleCheckReport{}, fmt.Errorf("graph database was written by a newer trace-graph (schema %d, supported %d); upgrade trace-brain", graphVersion, maxSupportedGraphSchemaVersion)
	}
	var hasSymbols, hasReceivers, hasScopes int
	if err := gdb.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE name='symbols'),
		count(*) FILTER (WHERE name='symbol_receivers'),
		count(*) FILTER (WHERE name='symbol_scopes')
		FROM sqlite_master WHERE type='table'`).Scan(&hasSymbols, &hasReceivers, &hasScopes); err != nil {
		return staleCheckReport{}, fmt.Errorf("inspecting graph schema: %w", err)
	}
	if hasSymbols == 0 {
		return staleCheckReport{}, fmt.Errorf("graph database does not contain a symbols table")
	}

	lookup := graphLookup{
		repo:         canonicalGraphRepo(repoRoot),
		hasReceivers: hasReceivers == 1,
		hasScopes:    hasScopes == 1,
	}

	now := time.Now().UnixMilli()
	// Query code-linked predicates explicitly so non-code facts cannot crowd
	// them out of the limit window, while still filling any remaining budget up
	// to limit with general facts for prompt-injection warnings.
	facts := make([]store.Fact, 0, limit)
	seenIDs := map[string]bool{}
	truncated := false
	for _, pred := range []string{"defined_in", "referenced_in"} {
		remaining := limit - len(facts)
		if remaining <= 0 {
			break
		}
		res, err := store.QueryFacts(ctx, memDB, store.FactQuery{
			Scope:        scope,
			Predicate:    pred,
			At:           now,
			KnownAt:      now,
			Limit:        remaining,
			IncludeStale: true,
		})
		if err != nil {
			return staleCheckReport{}, err
		}
		if res.Truncated {
			truncated = true
		}
		for _, f := range res.Facts {
			if !seenIDs[f.ID] && len(facts) < limit {
				seenIDs[f.ID] = true
				facts = append(facts, f)
			}
		}
	}
	if len(facts) < limit || !truncated {
		foundAll, err := store.QueryFacts(ctx, memDB, store.FactQuery{
			Scope:        scope,
			At:           now,
			KnownAt:      now,
			Limit:        limit,
			IncludeStale: true,
		})
		if err != nil {
			return staleCheckReport{}, err
		}
		if foundAll.Truncated {
			truncated = true
		}
		for _, f := range foundAll.Facts {
			if seenIDs[f.ID] {
				continue
			}
			if len(facts) < limit {
				seenIDs[f.ID] = true
				facts = append(facts, f)
			} else {
				truncated = true
			}
		}
	}

	report := staleCheckReport{GraphDB: absGraph, Truncated: truncated, Items: []staleFactItem{}}
	for _, f := range facts {
		f = readFact(f)
		item := staleFactItem{
			FactID:    f.ID,
			Subject:   f.Subject,
			Predicate: f.Predicate,
			Object:    f.Object,
			Status:    "skipped",
		}
		if warnings := redact.DetectInjection(f.Subject + " " + f.Predicate + " " + f.Object + " " + f.Quote); len(warnings) > 0 {
			item.PoisonWarnings = warnings
			report.Poisoned++
		}
		isCodeClaim := f.Predicate == "defined_in" || f.Predicate == "referenced_in"
		if isCodeClaim {
			report.Checked++
			expectedFile := ""
			if f.Predicate == "defined_in" {
				expectedFile = strings.TrimSpace(f.Object)
			}
			files, err := lookupGraphSymbolFiles(ctx, gdb, lookup, f.Subject, expectedFile)
			if err != nil {
				return staleCheckReport{}, err
			}
			if len(files) > 0 {
				item.Status = "verified"
				item.MatchedFiles = files
				report.Verified++
			} else {
				item.Status = "stale_missing"
				report.StaleMissing++
			}
		}
		report.Items = append(report.Items, item)
	}
	return report, nil
}

func normalizeExpectedFile(expected string) string {
	return strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(expected)), "./")
}

func escapeLikePattern(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

func fileMatchesExpected(file, expected string) bool {
	if expected == "" {
		return true
	}
	obj := normalizeExpectedFile(expected)
	norm := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(file)), "./")
	return norm == obj || strings.HasSuffix(norm, "/"+obj)
}

func splitQualifiedSymbol(symbol string) (qualifier, leaf string, ok bool) {
	if strings.Contains(symbol, "/") {
		return "", "", false
	}
	if idx := strings.LastIndex(symbol, "::"); idx > 0 && idx+2 < len(symbol) {
		return symbol[:idx], symbol[idx+2:], true
	}
	if idx := strings.LastIndex(symbol, "."); idx > 0 && idx+1 < len(symbol) {
		return symbol[:idx], symbol[idx+1:], true
	}
	return "", "", false
}

func lastQualifierSegment(qualifier string) string {
	if idx := strings.LastIndex(qualifier, "::"); idx >= 0 {
		qualifier = qualifier[idx+2:]
	}
	if idx := strings.LastIndex(qualifier, "."); idx >= 0 {
		qualifier = qualifier[idx+1:]
	}
	return qualifier
}

func containsIdentifier(text, ident string) bool {
	if ident == "" || text == "" {
		return false
	}
	isIdent := func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	for offset := 0; offset < len(text); {
		idx := strings.Index(text[offset:], ident)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(ident)
		leftOK := start == 0
		if !leftOK {
			r, _ := utf8.DecodeLastRuneInString(text[:start])
			leftOK = !isIdent(r)
		}
		rightOK := end == len(text)
		if !rightOK {
			r, _ := utf8.DecodeRuneInString(text[end:])
			rightOK = !isIdent(r)
		}
		if leftOK && rightOK {
			return true
		}
		_, size := utf8.DecodeRuneInString(text[start:])
		offset = start + max(1, size)
	}
	return false
}

func qualifierMatches(qualifier, leaf, file, signature, receiver, namespace string) bool {
	last := lastQualifierSegment(qualifier)
	if receiver != "" && (receiver == qualifier || receiver == last) {
		return true
	}
	if namespace != "" {
		normNS := strings.TrimPrefix(filepath.ToSlash(namespace), "./")
		if normNS == qualifier || normNS == last ||
			strings.HasSuffix(normNS, "/"+qualifier) || strings.HasSuffix(normNS, "."+qualifier) ||
			strings.HasSuffix(normNS, "/"+last) || strings.HasSuffix(normNS, "."+last) {
			return true
		}
	}
	normFile := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(file)), "./")
	if dir := path.Dir(normFile); dir != "." && dir != "/" {
		if dir == qualifier || path.Base(dir) == last || strings.HasSuffix(dir, "/"+qualifier) {
			return true
		}
	}
	base := path.Base(normFile)
	if stem := strings.TrimSuffix(base, path.Ext(base)); stem != "" && (stem == qualifier || stem == last) {
		return true
	}
	if before, _, ok := strings.Cut(signature, leaf); ok && containsIdentifier(before, last) {
		return true
	}
	return false
}

func lookupGraphSymbolFiles(ctx context.Context, gdb *sql.DB, opts graphLookup, symbol, expectedFile string) ([]string, error) {
	symbol = strings.TrimSpace(symbol)
	if symbol == "" {
		return nil, nil
	}
	const maxReturnedFiles = 10
	const maxScannedSymbolRows = 500
	expectedNorm := normalizeExpectedFile(expectedFile)
	expectedEscaped := ""
	if expectedNorm != "" {
		expectedEscaped = escapeLikePattern(expectedNorm)
	}
	query := "SELECT DISTINCT s.file FROM symbols s WHERE (s.name=? OR s.file=?)"
	args := []any{symbol, symbol}
	if opts.repo != "" {
		query += " AND s.repo=?"
		args = append(args, opts.repo)
	}
	if expectedNorm != "" {
		query += ` AND (s.file=? OR s.file LIKE '%/' || ? ESCAPE '\')`
		args = append(args, expectedNorm, expectedEscaped)
	}
	query += " ORDER BY s.file"
	if expectedFile == "" {
		query += " LIMIT 10"
	} else {
		query += fmt.Sprintf(" LIMIT %d", maxScannedSymbolRows)
	}
	rows, err := gdb.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying graph symbols: %w", err)
	}
	var files []string
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			rows.Close()
			return nil, err
		}
		if fileMatchesExpected(f, expectedFile) {
			files = append(files, f)
			if len(files) >= maxReturnedFiles {
				break
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(files) > 0 {
		return files, nil
	}

	qualifier, leaf, ok := splitQualifiedSymbol(symbol)
	if !ok {
		return nil, nil
	}
	receiverExpr, receiverJoin := "''", ""
	if opts.hasReceivers {
		receiverExpr = "COALESCE(r.receiver,'')"
		receiverJoin = " LEFT JOIN symbol_receivers r ON r.symbol_id=s.id"
	}
	scopeExpr, scopeJoin := "''", ""
	if opts.hasScopes {
		scopeExpr = "COALESCE(sc.namespace,'')"
		scopeJoin = " LEFT JOIN symbol_scopes sc ON sc.symbol_id=s.id"
	}
	qQuery := "SELECT s.file, COALESCE(s.signature,''), " + receiverExpr + ", " + scopeExpr +
		" FROM symbols s" + receiverJoin + scopeJoin + " WHERE s.name=?"
	qArgs := []any{leaf}
	if opts.repo != "" {
		qQuery += " AND s.repo=?"
		qArgs = append(qArgs, opts.repo)
	}
	if expectedNorm != "" {
		qQuery += ` AND (s.file=? OR s.file LIKE '%/' || ? ESCAPE '\')`
		qArgs = append(qArgs, expectedNorm, expectedEscaped)
	}
	qQuery += fmt.Sprintf(" ORDER BY s.file, s.id LIMIT %d", maxScannedSymbolRows)
	qRows, err := gdb.QueryContext(ctx, qQuery, qArgs...)
	if err != nil {
		return nil, fmt.Errorf("querying qualified graph symbols: %w", err)
	}
	seen := map[string]bool{}
	for qRows.Next() {
		var file, sig, recv, ns string
		if err := qRows.Scan(&file, &sig, &recv, &ns); err != nil {
			qRows.Close()
			return nil, err
		}
		if seen[file] || !fileMatchesExpected(file, expectedFile) {
			continue
		}
		if qualifierMatches(qualifier, leaf, file, sig, recv, ns) {
			seen[file] = true
			files = append(files, file)
			if len(files) >= maxReturnedFiles {
				break
			}
		}
	}
	err = qRows.Err()
	qRows.Close()
	if err != nil {
		return nil, err
	}
	return files, nil
}
