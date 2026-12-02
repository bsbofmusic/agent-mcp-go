package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type SearchMCPInput struct {
	Query  string `json:"query,omitempty" jsonschema:"Optional literal name/description filter when source is selected; required for unscoped fallback."`
	Source string `json:"source,omitempty" jsonschema:"Module identifier that scopes this call to one live MCP module; when set, the query is optional."`
	Limit  int    `json:"limit,omitempty"`
}

type UpstreamSource struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Description string `json:"description,omitempty"`
	ToolCount   *int   `json:"toolCount,omitempty"`
}

type SourcesOut struct {
	Sources []UpstreamSource `json:"sources"`
	Total   int              `json:"total"`
}

type SearchMatch struct {
	SourceId    string  `json:"sourceId"`
	ToolId      string  `json:"toolId"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Score       float64 `json:"score"`
}

type CatalogSourceFailure struct {
	Source     string `json:"source"`
	Stage      string `json:"stage"`
	Kind       string `json:"kind"`
	DurationMS int64  `json:"durationMs"`
}

type SearchMCPOut struct {
	Matches            []SearchMatch          `json:"matches"`
	Query              string                 `json:"query"`
	Source             string                 `json:"source,omitempty"`
	Total              int                    `json:"total"`
	Hint               string                 `json:"hint,omitempty"`
	Incomplete         bool                   `json:"incomplete,omitempty"`
	UnavailableSources []string               `json:"unavailableSources,omitempty"`
	SourceFailures     []CatalogSourceFailure `json:"sourceFailures,omitempty"`
	Stale              bool                   `json:"stale,omitempty"`
}

type GetMCPOut struct {
	Source UpstreamSource `json:"source"`
	Tool   map[string]any `json:"tool"`
}

// sharedCall runs one tool on the canonical shared MCP helper binary. The host's
// AgentGateway routes stay the only route registry: this process keeps no tool
// index of its own and asks the helper on every discovery.
func (a *App) sharedCall(ctx context.Context, tool string, args map[string]any) (TextOut, error) {
	cfg := a.config.Get()
	exe := cfg.SharedMCPBin
	if exe == "" {
		return TextOut{}, errors.New("shared_mcp_bin not configured")
	}
	if _, err := os.Stat(exe); err != nil {
		return TextOut{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.CommandTimeoutSec)*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "agent-mcp-go-shared-client", Version: version}, nil)
	command := exec.Command(exe)
	command.Env = executionEnvironment(cfg)
	logRequestPhase(ctx, "helper_connect")
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		return TextOut{}, fmt.Errorf("shared MCP client startup: %w", err)
	}
	defer func() {
		logRequestPhase(ctx, "helper_close")
		_ = session.Close()
	}()
	logRequestPhase(ctx, "helper_call")
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return TextOut{}, err
	}
	if result.IsError {
		for _, v := range result.Content {
			if t, ok := v.(*mcp.TextContent); ok {
				return TextOut{}, fmt.Errorf("upstream tool: %s", t.Text)
			}
		}
		return TextOut{}, errors.New("shared upstream tool failed")
	}
	if result.StructuredContent != nil {
		b, e := json.Marshal(result.StructuredContent)
		if e == nil {
			return TextOut{string(b)}, nil
		}
	}
	for _, v := range result.Content {
		if t, ok := v.(*mcp.TextContent); ok {
			return TextOut{t.Text}, nil
		}
	}
	return TextOut{"{}"}, nil
}

func unpackSharedOutput(out TextOut) ([]byte, error) {
	var outer struct {
		Output string `json:"output"`
	}
	if json.Unmarshal([]byte(out.Output), &outer) == nil && outer.Output != "" {
		return []byte(outer.Output), nil
	}
	if json.Valid([]byte(out.Output)) {
		return []byte(out.Output), nil
	}
	return nil, errors.New("unexpected shared MCP result envelope")
}

func (a *App) listSources(ctx context.Context) ([]UpstreamSource, error) {
	logRequestPhase(ctx, "route_discovery")
	v, err := a.sharedCall(ctx, "mcp_list_routes", map[string]any{})
	if err != nil {
		return nil, err
	}
	raw, err := unpackSharedOutput(v)
	if err != nil {
		return nil, err
	}
	var data struct {
		Routes []struct {
			Name        string `json:"name"`
			Path        string `json:"path"`
			URL         string `json:"url"`
			Description string `json:"description"`
			ToolCount   *int   `json:"toolCount"`
		} `json:"routes"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	sources := []UpstreamSource{}
	for _, route := range data.Routes {
		if route.URL != "" && route.Name != "" {
			sources = append(sources, UpstreamSource{ID: strings.TrimPrefix(route.Path, "/mcp/"), Name: route.Name, URL: route.URL, Description: route.Description, ToolCount: route.ToolCount})
		}
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].ID < sources[j].ID })
	return sources, nil
}

func selectSource(sources []UpstreamSource, id string) (UpstreamSource, error) {
	for _, source := range sources {
		if source.ID == id || source.Name == id {
			return source, nil
		}
	}
	return UpstreamSource{}, errors.New("unknown MCP route source; call mcp(action=sources) to list the live modules")
}

func moduleErrorKind(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	default:
		return "upstream_error"
	}
}

type moduleDirectoryError struct{ err error }

func (e *moduleDirectoryError) Error() string {
	return "module directory failed (" + moduleErrorKind(e.err) + ")"
}
func (e *moduleDirectoryError) Unwrap() error { return e.err }

func (a *App) listRouteTools(parent context.Context, source UpstreamSource) ([]json.RawMessage, error) {
	cfg := a.config.Get()
	ctx, cancel := context.WithTimeout(parent, time.Duration(cfg.MCPDiscoveryTimeoutSec)*time.Second)
	defer cancel()
	out, err := a.sharedCall(ctx, "mcp_list_tools", map[string]any{"server": source.URL, "timeout_seconds": cfg.MCPDiscoveryTimeoutSec})
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, &moduleDirectoryError{err}
	}
	raw, err := unpackSharedOutput(out)
	if err != nil {
		return nil, &moduleDirectoryError{err}
	}
	var data struct {
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, &moduleDirectoryError{err}
	}
	return data.Tools, nil
}

// The fallback inventory belongs only to this request; selected modules skip it.
func scanModuleTools(parent context.Context, cfg Config, sources []UpstreamSource, list func(context.Context, UpstreamSource) ([]json.RawMessage, error)) (SearchMCPOut, error) {
	if err := parent.Err(); err != nil {
		return SearchMCPOut{}, err
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(cfg.MCPDiscoveryTimeoutSec)*time.Second)
	defer cancel()
	type result struct {
		source  string
		tools   []json.RawMessage
		err     error
		elapsed time.Duration
	}
	jobs := make(chan UpstreamSource)
	results := make(chan result, len(sources))
	workers := min(cfg.MCPScanWorkers, len(sources))
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for source := range jobs {
				step, stop := context.WithTimeout(ctx, time.Duration(cfg.MCPDiscoveryTimeoutSec)*time.Second)
				start := time.Now()
				tools, err := list(step, source)
				if step.Err() != nil {
					err = step.Err()
				}
				stop()
				results <- result{source.ID, tools, err, time.Since(start)}
			}
		}()
	}
	go func() {
		defer close(results)
		defer wg.Wait()
		defer close(jobs)
		for _, source := range sources {
			if ctx.Err() != nil {
				return
			}
			select {
			case jobs <- source:
			case <-ctx.Done():
				return
			}
		}
	}()
	out := SearchMCPOut{Matches: []SearchMatch{}}
	seen := map[string]bool{}
	started := time.Now()
	for found := range results {
		seen[found.source] = true
		if found.err != nil {
			out.UnavailableSources = append(out.UnavailableSources, found.source)
			out.SourceFailures = append(out.SourceFailures, CatalogSourceFailure{found.source, "tools_list", moduleErrorKind(found.err), found.elapsed.Milliseconds()})
			continue
		}
		out.Matches = append(out.Matches, moduleSummaries(found.source, found.tools)...)
	}
	for _, source := range sources {
		if !seen[source.ID] {
			out.UnavailableSources = append(out.UnavailableSources, source.ID)
			out.SourceFailures = append(out.SourceFailures, CatalogSourceFailure{source.ID, "scan_queue", moduleErrorKind(ctx.Err()), time.Since(started).Milliseconds()})
		}
	}
	sort.Strings(out.UnavailableSources)
	sort.Slice(out.SourceFailures, func(i, j int) bool { return out.SourceFailures[i].Source < out.SourceFailures[j].Source })
	out.Incomplete = len(out.UnavailableSources) > 0
	return out, nil
}

func moduleSummaries(source string, tools []json.RawMessage) []SearchMatch {
	matches := []SearchMatch{}
	for _, raw := range tools {
		var tool struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		}
		if json.Unmarshal(raw, &tool) == nil && tool.Name != "" {
			matches = append(matches, SearchMatch{SourceId: source, ToolId: tool.Name, Name: tool.Name, Description: tool.Description, Score: 1})
		}
	}
	return matches
}

func (a *App) searchRouteTools(ctx context.Context, in SearchMCPInput) (SearchMCPOut, error) {
	cfg := a.config.Get()
	query := strings.ToLower(strings.TrimSpace(in.Query))
	if in.Source == "" && query == "" {
		return SearchMCPOut{}, errors.New("query is required without source; select a module with mcp(action=sources)")
	}
	if in.Limit < 0 {
		return SearchMCPOut{}, errors.New("limit must be nonnegative")
	}
	sources, err := a.listSources(ctx)
	if err != nil {
		return SearchMCPOut{}, err
	}
	out := SearchMCPOut{Matches: []SearchMatch{}}
	if in.Source != "" {
		source, err := selectSource(sources, in.Source)
		if err != nil {
			return SearchMCPOut{}, err
		}
		tools, err := a.listRouteTools(ctx, source)
		if err != nil {
			return SearchMCPOut{}, err
		}
		out.Matches = moduleSummaries(source.ID, tools)
	} else {
		logRequestPhase(ctx, "module_scan")
		out, err = scanModuleTools(withoutRequestTrace(ctx), cfg, sources, a.listRouteTools)
		if err != nil {
			return SearchMCPOut{}, err
		}
	}
	matches := []SearchMatch{}
	for _, match := range out.Matches {
		if query == "" || strings.Contains(strings.ToLower(match.Name+" "+match.Description), query) {
			matches = append(matches, match)
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].SourceId == matches[j].SourceId {
			return matches[i].ToolId < matches[j].ToolId
		}
		return matches[i].SourceId < matches[j].SourceId
	})
	out.Total = len(matches)
	if in.Limit > 0 && len(matches) > in.Limit {
		matches = matches[:in.Limit]
	}
	out.Matches, out.Query, out.Source = matches, in.Query, in.Source
	out.Hint = "Fresh canonical helper summaries, ordered by source/name; score=1 is compatibility only. Query is a literal name/description filter. Select a module before listing tools; use mcp(action=schema) for an exact upstream schema. Every listing is read fresh; no directory cache is retained."
	return out, nil
}

func hasExactToolSchema(raw json.RawMessage) bool {
	var tool struct {
		InputSchema map[string]json.RawMessage `json:"inputSchema"`
	}
	return json.Unmarshal(raw, &tool) == nil && tool.InputSchema != nil
}

func decodedTool(raw json.RawMessage) (map[string]any, error) {
	var tool map[string]any
	if err := json.Unmarshal(raw, &tool); err != nil {
		return nil, err
	}
	if tool == nil {
		return nil, errors.New("upstream schema is not a JSON object")
	}
	return tool, nil
}

func exactModuleTool(raw json.RawMessage, name string) (map[string]any, error) {
	var data struct {
		Tools []json.RawMessage `json:"tools"`
		Tool  json.RawMessage   `json:"tool"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	for _, candidate := range append(append(data.Tools, data.Tool), raw) {
		var identity struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(candidate, &identity) == nil && identity.Name == name && hasExactToolSchema(candidate) {
			return decodedTool(candidate)
		}
	}
	return nil, errors.New("tool schema not found in selected source")
}

// An upstream call negotiates its own version, without inbound MCP values.
func upstreamContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(timeout)
	if earlier, ok := parent.Deadline(); ok && earlier.Before(deadline) {
		deadline = earlier
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	stop := context.AfterFunc(parent, cancel)
	return ctx, func() { stop(); cancel() }
}

// mcpToolSchema returns one upstream tool's exact current schema. The helper
// answers with the raw tools list for one module; the caller selects the single
// matching entry instead of trusting a cached directory.
func (a *App) mcpToolSchema(ctx context.Context, sourceID, tool string) (*mcp.CallToolResult, GetMCPOut, error) {
	if tool == "" {
		return nil, GetMCPOut{}, errors.New("tool is required")
	}
	cfg := a.config.Get()
	sources, err := a.listSources(ctx)
	if err != nil {
		return nil, GetMCPOut{}, err
	}
	source, err := selectSource(sources, sourceID)
	if err != nil {
		return nil, GetMCPOut{}, err
	}
	step, cancel := context.WithTimeout(ctx, time.Duration(cfg.MCPDiscoveryTimeoutSec)*time.Second)
	defer cancel()
	out, err := a.sharedCall(step, "mcp_list_tools", map[string]any{"server": source.URL, "tool_name": tool, "timeout_seconds": cfg.MCPDiscoveryTimeoutSec})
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
	cfg := a.config.Get()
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
	callCtx, cancel := upstreamContext(ctx, time.Duration(cfg.CommandTimeoutSec)*time.Second)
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
