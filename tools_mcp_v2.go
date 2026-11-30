package main

import (
	"context"
	"errors"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpToolSchema returns one upstream tool's exact current schema. The helper
// answers with the raw tools list for one module; the caller selects the single
// matching entry instead of trusting a cached directory.
func (a *App) mcpToolSchema(ctx context.Context, sourceID, tool string) (*mcp.CallToolResult, GetMCPOut, error) {
	if tool == "" {
		return nil, GetMCPOut{}, errors.New("tool is required")
	}
	sources, err := a.listSources(ctx)
	if err != nil {
		return nil, GetMCPOut{}, err
	}
	source, err := selectSource(sources, sourceID)
	if err != nil {
		return nil, GetMCPOut{}, err
	}
	step, cancel := context.WithTimeout(ctx, time.Duration(a.config.Get().MCPDiscoveryTimeoutSec)*time.Second)
	defer cancel()
	out, err := a.sharedCall(step, "mcp_list_tools", map[string]any{"server": source.URL, "tool_name": tool, "timeout_seconds": a.config.Get().MCPDiscoveryTimeoutSec})
	if err != nil {
		return nil, GetMCPOut{}, err
	}
	raw, err := unpackSharedOutput(out)
	if err != nil {
		return nil, GetMCPOut{}, err
	}
	found, err := exactModuleTool(raw, tool)
	if err != nil {
		return nil, GetMCPOut{}, err
	}
	return nil, GetMCPOut{Source: source, Tool: found}, nil
}

// mcpCallTool invokes one upstream tool directly with the official Go SDK, so
// native MCP content blocks (images, resources) and structured results survive
// the hop instead of being flattened to text.
func (a *App) mcpCallTool(ctx context.Context, sourceID, tool string, args map[string]any) (*mcp.CallToolResult, any, error) {
	sources, err := a.listSources(ctx)
	if err != nil {
		return nil, nil, err
	}
	src, err := selectSource(sources, sourceID)
	if err != nil {
		return nil, nil, err
	}
	if tool == "" {
		return nil, nil, errors.New("tool is required")
	}
	// Inbound values would reuse the outer protocol header during a fallback.
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	callCtx, cancel := upstreamContext(ctx, time.Duration(a.config.Get().CommandTimeoutSec)*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "agent-mcp-go-route-client", Version: version}, nil)
	logRequestPhase(ctx, "upstream_connect")
	conn, err := client.Connect(callCtx, &mcp.StreamableClientTransport{Endpoint: src.URL, DisableStandaloneSSE: true}, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		logRequestPhase(ctx, "upstream_close")
		_ = conn.Close()
	}()
	logRequestPhase(ctx, "upstream_call")
	v, err := conn.CallTool(callCtx, &mcp.CallToolParams{Name: tool, Arguments: args})
	return v, nil, err
}
