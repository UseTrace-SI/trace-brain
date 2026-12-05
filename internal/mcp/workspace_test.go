package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-brain/internal/store"
	"github.com/UseTrace-SI/trace-brain/internal/workspace"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestWorkspaceMCPUsesOnlyConfiguredLocalIndexes(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	local, err := store.Open(filepath.Join(root, "primary.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	index := filepath.Join(root, "private path with spaces.db")
	missing := filepath.Join(root, "missing.db")
	db, err := store.Open(index)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 24 {
		note := fmt.Sprintf("workspace-budget sample %d %s", i, strings.Repeat("界", 1800))
		if err := store.Remember(ctx, db, fmt.Sprintf("note-%d", i), "project", note, "manual", int64(i+1)); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	plain := connectTestClient(t, NewServer(local))
	tools, err := plain.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "brain_workspace_search" {
			t.Fatal("workspace search was enabled by default")
		}
	}
	sources, err := workspace.NamedSources([]string{"api=" + index, "fallback=" + missing})
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(local)
	RegisterWorkspace(server, sources)
	client := connectTestClient(t, server)
	tools, err = client.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range tools.Tools {
		if tool.Name != "brain_workspace_search" {
			continue
		}
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil || tool.Annotations == nil || !tool.Annotations.ReadOnlyHint ||
			strings.Contains(string(schema), `"databases"`) || strings.Contains(string(schema), `"path"`) {
			t.Fatalf("workspace tool exposed a path selector or omitted read-only status: %s", schema)
		}
		found = true
	}
	if !found {
		t.Fatal("configured workspace tool was missing")
	}
	override, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "brain_workspace_search",
		Arguments: map[string]any{"query": "workspace-budget", "databases": []string{missing}}})
	if err == nil && !override.IsError {
		t.Fatal("workspace call accepted a database override")
	}
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "brain_workspace_search",
		Arguments: map[string]any{"query": "workspace-budget", "scope": "project", "limit": 24}})
	if err != nil || result.IsError {
		t.Fatalf("workspace retrieval failed: %+v %v", result, err)
	}
	raw, err := json.Marshal(result.StructuredContent)
	var report workspace.Response
	if err != nil || len(raw) > maxWorkspaceResponseBytes || strings.Contains(string(raw), root) ||
		json.Unmarshal(raw, &report) != nil || !report.Partial || !report.ResultTruncated ||
		len(report.Sources) != 2 || report.Sources[0].Database != "api" || report.Sources[1].Status != "unavailable" ||
		len(report.Memories) < 1 || len(report.Memories) >= 24 || report.Memories[0].Database != "api" ||
		!report.Memories[0].MatchedAllTerms {
		t.Fatalf("workspace result did not preserve labels, limits, or partial status: %s", raw[:min(len(raw), 300)])
	}
	if after, err := os.ReadFile(index); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("workspace retrieval changed the source database: %v", err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("workspace retrieval created an index: %v", err)
	}
}
