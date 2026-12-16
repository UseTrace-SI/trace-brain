package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/UseTrace-SI/trace-brain/internal/redact"
	"github.com/UseTrace-SI/trace-brain/internal/store"
	"github.com/UseTrace-SI/trace-brain/internal/workspace"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxWorkspaceResponseBytes = 64 << 10

type workspaceInput struct {
	Query string `json:"query" jsonschema:"words to search among the configured local databases; matched literally with English stemming"`
	Scope string `json:"scope,omitempty" jsonschema:"exact memory scope filter, for example project"`
	Limit int    `json:"limit,omitempty" jsonschema:"combined maximum memories (1–50, default 20)"`
}

// RegisterWorkspace adds read-only federation over the sources selected at
// server startup. The client cannot add sources or override their paths.
func RegisterWorkspace(server *mcp.Server, sources []workspace.Source) {
	gate := make(chan struct{}, 1)
	mcp.AddTool(server, &mcp.Tool{
		Name: "brain_workspace_search", Title: "Search a local memory workspace",
		Description: "Search all local workspace indexes selected by the server owner. Sources are identified by their configured labels. Complete query matches rank before partial matches. Returns source availability and up to 50 memories within 64 KiB. No model or network call is made." + untrustedContent,
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in workspaceInput) (result *mcp.CallToolResult, out workspace.Response, err error) {
		ctx, finish := withToolDeadline(ctx, "brain_workspace_search")
		defer func() { err = finish(err) }()
		select {
		case gate <- struct{}{}:
			defer func() { <-gate }()
		default:
			return nil, out, fmt.Errorf("a workspace search is already running; retry after it completes")
		}
		if in.Limit == 0 {
			in.Limit = store.DefaultSearchLimit
		}
		out, err = workspace.Search(ctx, sources, in.Query, in.Scope, in.Limit)
		if err != nil {
			return nil, out, err
		}
		for i := range out.Memories {
			memory := &out.Memories[i]
			memory.PoisonWarnings = redact.DetectInjection(memory.Content)
		}
		for {
			encoded, err := json.Marshal(out)
			if err != nil {
				return nil, out, err
			}
			if len(encoded) <= maxWorkspaceResponseBytes || len(out.Memories) == 0 {
				if errors.Is(ctx.Err(), context.Canceled) {
					return nil, out, ctx.Err()
				}
				return nil, out, nil
			}
			out.ResultTruncated = true
			out.Memories = out.Memories[:len(out.Memories)-1]
		}
	})
}
