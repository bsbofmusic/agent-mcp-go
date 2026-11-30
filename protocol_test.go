package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type bearerTransport struct {
	token      string
	underlying http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	q := r.Clone(r.Context())
	q.Header = r.Header.Clone()
	q.Header.Set("Authorization", "Bearer "+b.token)
	if os.Getenv("AGENT_MCP_GO_TRACE") == "1" {
		fmt.Printf("CLIENT_HTTP origin=%q host=%q method=%q\n", r.Header.Get("Origin"), r.Host, r.Method)
	}
	resp, err := b.underlying.RoundTrip(q)
	if os.Getenv("AGENT_MCP_GO_TRACE") == "1" && resp != nil && resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		fmt.Printf("CLIENT_HTTP_FAIL status=%d body_prefix=%q\n", resp.StatusCode, string(body))
		resp.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), resp.Body))
	}
	return resp, err
}

func TestLiveMCPProtocol(t *testing.T) {
	if os.Getenv("AGENT_MCP_GO_LIVE") != "1" {
		t.Skip("set AGENT_MCP_GO_LIVE=1 for production loopback smoke")
	}
	config, err := liveTestConfig(t)
	if err != nil {
		t.Fatal(err)
	}
	token, err := readBearerToken(config.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	transport := bearerTransport{token: string(token), underlying: http.DefaultTransport}
	httpClient := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "agent-mcp-go-live-smoke", Version: "1"}, nil)
	endpoint := "http://" + config.Listen + "/mcp"
	if external := os.Getenv("AGENT_MCP_GO_ENDPOINT"); external != "" {
		endpoint = external
	}
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: endpoint, HTTPClient: httpClient, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	listing, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The live surface is the same thirteen merged tools the in-process tests
	// assert; a live deployment that drifted from it would fail here.
	names := make([]string, 0, len(listing.Tools))
	for _, tool := range listing.Tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	if want := mergedToolNames(); strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("live tool set = %v, want %v", names, want)
	}
	out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "brief", Arguments: map[string]any{}})
	if err != nil || out.IsError {
		t.Fatalf("brief error %v", err)
	}
	if config.SkillsRoot != "" {
		skill, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "skills", Arguments: map[string]any{"action": "list"}})
		if err != nil || skill.IsError {
			t.Fatalf("skills action=list error %v", err)
		}
	}
	if config.SharedMCPBin != "" {
		routes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "mcp", Arguments: map[string]any{"action": "sources"}})
		if err != nil || routes.IsError {
			t.Fatalf("shared source discovery failure %v", err)
		}
	}
	cmd, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "shell", Arguments: map[string]any{"action": "exec", "cmd": "printf agentmcpgo-ok", "workdir": config.WorkRoot, "yield_time_ms": 10000}})
	if err != nil || cmd.IsError {
		t.Fatalf("command failure %v %s", err, toolText(cmd))
	}
	if !strings.Contains(toolText(cmd), "agentmcpgo-ok") {
		t.Errorf("command output missing: %s", toolText(cmd))
	}
}

func TestLiveFullCatalogAndSharedMemory(t *testing.T) {
	source := os.Getenv("AGENT_MCP_GO_SHARED_TEST_SOURCE")
	tool := os.Getenv("AGENT_MCP_GO_SHARED_TEST_TOOL")
	if os.Getenv("AGENT_MCP_GO_LIVE") != "1" || source == "" || tool == "" {
		t.Skip("set AGENT_MCP_GO_LIVE=1, AGENT_MCP_GO_SHARED_TEST_SOURCE, and AGENT_MCP_GO_SHARED_TEST_TOOL for live shared-route verification")
	}
	cfg, e := liveTestConfig(t)
	if e != nil {
		t.Fatal(e)
	}
	token, e := readBearerToken(cfg.TokenFile)
	if e != nil {
		t.Fatal(e)
	}
	endpoint := "http://" + cfg.Listen + "/mcp"
	if ext := os.Getenv("AGENT_MCP_GO_ENDPOINT"); ext != "" {
		endpoint = ext
	}
	cl := &http.Client{Transport: bearerTransport{token: string(token), underlying: http.DefaultTransport}, Timeout: 60 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	session, e := mcp.NewClient(&mcp.Implementation{Name: "parity-audit", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: endpoint, HTTPClient: cl, DisableStandaloneSSE: true,
	}, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer session.Close()
	listed, e := session.ListTools(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	found := map[string]bool{}
	for _, v := range listed.Tools {
		found[v.Name] = true
	}
	// The catalogue is a name set, not a count: a live deployment must serve
	// exactly the thirteen merged tools and nothing else.
	for _, name := range mergedToolNames() {
		if !found[name] {
			t.Errorf("missing merged tool: %s", name)
		}
	}
	for name := range found {
		if v2ToolAnnotations(name) == nil {
			t.Errorf("live catalogue advertises an unmapped tool: %s", name)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	invoke := func(name string, args map[string]any, out any) {
		t.Helper()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("%s failed: %v %s", name, err, toolText(res))
		}
		if err := json.Unmarshal([]byte(toolText(res)), out); err != nil {
			t.Fatalf("decode %s result: %v", name, err)
		}
	}
	var sources SourcesOut
	invoke("mcp", map[string]any{"action": "sources"}, &sources)
	var sourceID string
	for _, candidate := range sources.Sources {
		if candidate.ID == source || candidate.Name == source {
			sourceID = candidate.ID
			break
		}
	}
	if sourceID == "" {
		t.Fatalf("shared source %q not discovered", source)
	}

	var search SearchMCPOut
	invoke("mcp", map[string]any{"action": "tools", "source": sourceID, "query": tool}, &search)
	matched := false
	for _, match := range search.Matches {
		if match.SourceId == sourceID && match.Name == tool {
			matched = true
			break
		}
	}
	if !matched {
		t.Fatalf("tool %q not found in shared source %q", tool, sourceID)
	}

	var schema GetMCPOut
	invoke("mcp", map[string]any{"action": "schema", "source": sourceID, "tool": tool}, &schema)
	if _, ok := schema.Tool["inputSchema"].(map[string]any); !ok || schema.Source.ID != sourceID || schema.Tool["name"] != tool {
		t.Fatalf("missing exact input schema for tool %q in shared source %q", tool, sourceID)
	}
}

func TestLiveUnscopedToolSearch(t *testing.T) {
	query := os.Getenv("AGENT_MCP_GO_SEARCH_TEST_TOOL")
	if query == "" {
		t.Skip("set AGENT_MCP_GO_SEARCH_TEST_TOOL to a tool in your shared catalog")
	}
	if os.Getenv("AGENT_MCP_GO_LIVE") != "1" {
		t.Skip("live only")
	}
	cfg, e := liveTestConfig(t)
	if e != nil {
		t.Fatal(e)
	}
	token, e := readBearerToken(cfg.TokenFile)
	if e != nil {
		t.Fatal(e)
	}
	endpoint := "http://" + cfg.Listen + "/mcp"
	if v := os.Getenv("AGENT_MCP_GO_ENDPOINT"); v != "" {
		endpoint = v
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	hc := &http.Client{Transport: bearerTransport{token: string(token), underlying: http.DefaultTransport}, Timeout: 80 * time.Second}
	session, e := mcp.NewClient(&mcp.Implementation{Name: "search-audit", Version: "1"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: hc, DisableStandaloneSSE: true}, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer session.Close()
	result, e := session.CallTool(ctx, &mcp.CallToolParams{Name: "mcp", Arguments: map[string]any{
		"action": "tools", "query": query, "limit": 8,
	}})
	if e != nil || result.IsError {
		t.Fatalf("unscoped search failed: %v", e)
	}
	if !strings.Contains(toolText(result), query) {
		t.Fatal("search did not discover tool in an unrelated route name")
	}
}
func toolText(res *mcp.CallToolResult) string {
	if res == nil {
		return ""
	}
	var b strings.Builder
	for _, v := range res.Content {
		if x, ok := v.(*mcp.TextContent); ok {
			b.WriteString(x.Text)
		}
	}
	return b.String()
}
