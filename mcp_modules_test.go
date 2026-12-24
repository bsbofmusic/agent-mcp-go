package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// moduleFixtureState is the live route registry the fixture advertises. It is
// shaped like the AgentGateway /config_dump binds it stands in for: each route
// names a published path, the upstream URL behind it, and an optional
// description that becomes an `# agw-desc:` comment in the fixture config.
type moduleFixtureState struct {
	Routes []map[string]any `json:"routes"`
}

// moduleFixture is an entirely in-process stand-in for AgentGateway. It serves
// /config_dump over httptest and wires an `# agw-desc:` YAML through
// agentgateway_config_path, so route discovery and listing exercise the real
// production transport with zero helper subprocesses or temp event files.
type moduleFixture struct {
	app       *App
	mu        sync.Mutex
	state     moduleFixtureState
	server    *httptest.Server
	yamlPath  string
	adminHits atomic.Int32
}

func newModuleFixture(t *testing.T, state moduleFixtureState) *moduleFixture {
	t.Helper()
	f := &moduleFixture{yamlPath: filepath.Join(t.TempDir(), "agw.yaml")}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.adminHits.Add(1)
		f.mu.Lock()
		body := f.dumpLocked()
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(f.server.Close)
	f.save(t, state)
	f.app = &App{config: &ConfigStore{cfg: Config{
		AgentGatewayAdminURL:   f.server.URL + "/config_dump",
		AgentGatewayConfigPath: f.yamlPath,
	}}}
	return f
}

// save replaces the advertised state and rewrites the `# agw-desc:` YAML so a
// subsequent listSources observes both the new routes and their descriptions.
func (f *moduleFixture) save(t *testing.T, state moduleFixtureState) {
	t.Helper()
	f.mu.Lock()
	f.state = state
	yaml := fixtureYAML(state)
	f.mu.Unlock()
	if err := os.WriteFile(f.yamlPath, []byte(yaml), 0600); err != nil {
		t.Fatal(err)
	}
}

// fixtureYAML renders each route's description as an inline `# agw-desc:`
// comment under an AgentGateway-style routes section.
func fixtureYAML(state moduleFixtureState) string {
	var b strings.Builder
	b.WriteString("routes:\n")
	for _, route := range state.Routes {
		name, _ := route["name"].(string)
		b.WriteString("  - name: " + name)
		if description, _ := route["description"].(string); description != "" {
			b.WriteString("  # agw-desc: " + description)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// dumpLocked builds a /config_dump body from the current routes, grouping them
// by upstream host into one bind per host and matching each route path exactly.
func (f *moduleFixture) dumpLocked() string {
	binds := map[string]*adminBind{}
	for _, route := range f.state.Routes {
		rawURL, _ := route["url"].(string)
		u, err := url.Parse(rawURL)
		if err != nil || u.Host == "" {
			continue
		}
		path, _ := route["path"].(string)
		name, _ := route["name"].(string)
		if name == "" {
			name = strings.TrimPrefix(path, gatewayRoutePrefix)
		}
		bind := binds[u.Host]
		if bind == nil {
			bind = &adminBind{Address: u.Host, Listeners: map[string]adminListener{}}
			binds[u.Host] = bind
		}
		listener, ok := bind.Listeners["default"]
		if !ok {
			listener = adminListener{Routes: map[string]adminRoute{}}
		}
		match := adminMatch{}
		match.Path.Exact = path
		listener.Routes[name] = adminRoute{Name: name, Matches: []adminMatch{match}}
		bind.Listeners["default"] = listener
	}
	dump := adminDump{Binds: []adminBind{}}
	for _, host := range slices.Sorted(maps.Keys(binds)) {
		dump.Binds = append(dump.Binds, *binds[host])
	}
	body, _ := json.Marshal(dump)
	return string(body)
}

// routeUpstream is a real in-process Streamable HTTP MCP server backing one
// route URL, so listing and schema reads exercise the production transport.
type routeUpstream struct {
	*httptest.Server
	server *mcp.Server
	mu     sync.Mutex
	names  []string
	strip  map[string]bool
	hits   atomic.Int32
	lists  atomic.Int32
}

func routeTool(name, description string) *mcp.Tool {
	return &mcp.Tool{Name: name, Description: description, InputSchema: map[string]any{"type": "object"}}
}

func newRouteUpstream(t *testing.T, tools ...*mcp.Tool) *routeUpstream {
	t.Helper()
	return newRouteUpstreamOptions(t, 0, nil, tools...)
}

// newRouteUpstreamOptions configures page size (0 = SDK default) and names whose
// inputSchema is nulled on tools/list, modelling an upstream that advertises a
// tool without an exact schema.
func newRouteUpstreamOptions(t *testing.T, pageSize int, strip []string, tools ...*mcp.Tool) *routeUpstream {
	t.Helper()
	u := &routeUpstream{server: mcp.NewServer(&mcp.Implementation{Name: "route-upstream", Version: "1"}, &mcp.ServerOptions{PageSize: pageSize}), strip: map[string]bool{}}
	for _, name := range strip {
		u.strip[name] = true
	}
	u.server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			if err == nil && method == "tools/list" {
				u.lists.Add(1)
				if list, ok := res.(*mcp.ListToolsResult); ok {
					for _, tool := range list.Tools {
						if tool != nil && u.strip[tool.Name] {
							tool.InputSchema = nil
						}
					}
				}
			}
			return res, err
		}
	})
	u.setTools(tools...)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return u.server }, &mcp.StreamableHTTPOptions{JSONResponse: true})
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.hits.Add(1)
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *routeUpstream) url() string { return u.URL }

func (u *routeUpstream) setTools(tools ...*mcp.Tool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.server.RemoveTools(u.names...)
	u.names = []string{}
	for _, tool := range tools {
		u.server.AddTool(tool, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: tool.Name}}}, nil
		})
		u.names = append(u.names, tool.Name)
	}
}

// brokenRoute is an HTTP endpoint that never speaks MCP. Its hit counter proves
// that an isolated listing never touches an unrelated route.
type brokenRoute struct {
	*httptest.Server
	hits atomic.Int32
}

func newBrokenRoute(t *testing.T) *brokenRoute {
	t.Helper()
	b := &brokenRoute{}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.hits.Add(1)
		http.Error(w, "private token=SECRET route failure", 503)
	}))
	t.Cleanup(b.Close)
	return b
}

func mcpCall(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestMCPModuleSelectedSummaryIsolation(t *testing.T) {
	healthy := newRouteUpstream(t, routeTool("z_read", "Read notes"), routeTool("a_read", "Read files"))
	broken := newBrokenRoute(t)
	f := newModuleFixture(t, moduleFixtureState{Routes: []map[string]any{
		{"name": "healthy", "path": "/mcp/healthy", "url": healthy.url()},
		{"name": "broken", "path": "/mcp/broken", "url": broken.URL},
	}})
	sources, err := f.app.listSources(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if healthy.hits.Load() != 0 {
		t.Fatal("module discovery initialized a route target")
	}
	if strings.Contains(mustContractJSON(t, sources), "toolCount") {
		t.Errorf("unknown count fabricated: %s", mustContractJSON(t, sources))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got, err := f.app.searchRouteTools(ctx, SearchMCPInput{Source: "healthy", Limit: 50})
	if err != nil || len(got.Matches) != 2 {
		t.Errorf("selected empty query did not list route summaries: out=%+v err=%v", got, err)
	}
	if len(got.Matches) == 2 && got.Matches[0].Name != "a_read" {
		t.Errorf("module tools not ordered by name: %+v", got.Matches)
	}
	filtered, err := f.app.searchRouteTools(ctx, SearchMCPInput{Source: "healthy", Query: "notes"})
	if err != nil || len(filtered.Matches) != 1 || filtered.Matches[0].Name != "z_read" {
		t.Errorf("selected literal query not served by the route: out=%+v err=%v", filtered, err)
	}
	if healthy.hits.Load() == 0 {
		t.Error("selected listing never reached its own route")
	}
	// Listing an isolated module must not probe unrelated endpoints at all.
	if hits := broken.hits.Load(); hits != 0 {
		t.Errorf("unrelated module was contacted %d times", hits)
	}
}

func TestMCPModuleFreshRouteAndSchemaChanges(t *testing.T) {
	old := newRouteUpstream(t, &mcp.Tool{Name: "old_tool", Description: "old directory", InputSchema: map[string]any{"type": "object", "description": "SCHEMA_NOT_SUMMARY"}})
	fresh := newRouteUpstream(t, &mcp.Tool{Name: "new_tool", Description: "new directory", InputSchema: map[string]any{"type": "object", "description": "NEW_SCHEMA"}})
	state := moduleFixtureState{Routes: []map[string]any{
		{"name": "kept", "path": "/mcp/kept", "url": old.url()},
		{"name": "removed", "path": "/mcp/removed", "url": "http://removed.invalid:19091"},
	}}
	f := newModuleFixture(t, state)
	server := mcp.NewServer(&mcp.Implementation{Name: "fresh-modules", Version: "1"}, nil)
	f.app.registerMCP(server)
	cs := contractClient(t, server)
	call := func(name string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		return mcpCall(t, cs, name, args)
	}
	first := call("mcp", map[string]any{"action": "tools", "source": "kept"})
	if first.IsError || !strings.Contains(toolText(first), "old_tool") || strings.Contains(toolText(first), "SCHEMA_NOT_SUMMARY") {
		t.Fatalf("source without query must expose only summaries: %s", toolText(first))
	}
	oldHits := old.hits.Load()
	state.Routes = []map[string]any{
		{"name": "kept", "path": "/mcp/kept", "url": fresh.url()},
		{"name": "added", "path": "/mcp/added", "url": "http://added.invalid:19091", "description": "upstream purpose"},
	}
	f.save(t, state)
	sources := call("mcp", map[string]any{"action": "sources"})
	text := toolText(sources)
	if sources.IsError || !strings.Contains(text, "added") || strings.Contains(text, "removed") || !strings.Contains(text, "upstream purpose") {
		t.Fatalf("same process did not observe canonical metadata: %s", text)
	}
	// Every listing re-reads the route URL, so one call already proves freshness.
	listed := call("mcp", map[string]any{"action": "tools", "source": "kept"})
	if listed.IsError || !strings.Contains(toolText(listed), "new_tool") || strings.Contains(toolText(listed), "old_tool") {
		t.Fatalf("old URL inventory survived: %s", toolText(listed))
	}
	if old.hits.Load() != oldHits {
		t.Fatalf("retired URL was still contacted: %d -> %d", oldHits, old.hits.Load())
	}
	exact := call("mcp", map[string]any{"action": "schema", "source": "kept", "tool": "new_tool"})
	if exact.IsError || !strings.Contains(toolText(exact), "NEW_SCHEMA") {
		t.Fatalf("fresh exact schema missing: %s", toolText(exact))
	}
	fresh.setTools(&mcp.Tool{Name: "new_tool", Description: "new directory", InputSchema: map[string]any{"type": "object", "description": "CHANGED_SCHEMA"}})
	exact = call("mcp", map[string]any{"action": "schema", "source": "kept", "tool": "new_tool"})
	if exact.IsError || !strings.Contains(toolText(exact), "CHANGED_SCHEMA") {
		t.Fatalf("schema edit retained old exact: %s", toolText(exact))
	}
	if result := call("mcp", map[string]any{"action": "tools", "source": "removed"}); !result.IsError {
		t.Fatal("removed module returned retained tools")
	}
	fresh.setTools()
	if result := call("mcp", map[string]any{"action": "tools", "source": "kept"}); result.IsError || strings.Contains(toolText(result), "new_tool") {
		t.Fatal("successful empty directory retained deleted tools")
	}
}

func TestMCPModuleFallbackLiteralPartialAndLimits(t *testing.T) {
	a := newRouteUpstream(t,
		routeTool("z_tool", "PATENT lookup"),
		&mcp.Tool{Name: "a_tool", Description: "patent legal status", InputSchema: map[string]any{"type": "object", "description": "PRIVATE_SCHEMA_ONLY"}},
	)
	z := newRouteUpstream(t, routeTool("lookup", "Patent documents"))
	broken := newBrokenRoute(t)
	state := moduleFixtureState{Routes: []map[string]any{
		{"name": "z", "path": "/mcp/z", "url": z.url()},
		{"name": "b", "path": "/mcp/b", "url": broken.URL},
		{"name": "a", "path": "/mcp/a", "url": a.url()},
	}}
	f := newModuleFixture(t, state)
	got, err := f.app.searchRouteTools(context.Background(), SearchMCPInput{Query: "pAtEnT", Limit: 2})
	if err != nil || got.Total != 3 || len(got.Matches) != 2 || got.Matches[0].Name != "a_tool" || got.Matches[1].Name != "z_tool" || !got.Incomplete || got.Stale || !reflect.DeepEqual(got.UnavailableSources, []string{"b"}) {
		t.Fatalf("literal fallback contract failed: %+v %v", got, err)
	}
	if len(got.SourceFailures) != 1 || got.SourceFailures[0].Stage != "tools_list" || got.SourceFailures[0].Kind != "upstream_error" || strings.Contains(mustContractJSON(t, got), "SECRET") || strings.Contains(mustContractJSON(t, got), broken.URL) {
		t.Fatalf("unsafe/missing partial diagnostic: %+v", got)
	}
	for _, match := range got.Matches {
		if match.Score != 1 {
			t.Fatal("compatibility score suggests ranking")
		}
	}
	for _, query := range []string{"专利", "PRIVATE_SCHEMA_ONLY"} {
		out, err := f.app.searchRouteTools(context.Background(), SearchMCPInput{Source: "a", Query: query})
		if err != nil || len(out.Matches) != 0 {
			t.Fatalf("query %q unexpectedly used synonyms/schema: %+v %v", query, out, err)
		}
	}
	for _, input := range []SearchMCPInput{{}, {Source: "a", Limit: -1}} {
		if _, err := f.app.searchRouteTools(context.Background(), input); err == nil {
			t.Errorf("invalid empty/unbounded input accepted: %+v", input)
		}
	}
	state.Routes = []map[string]any{
		{"name": "z", "path": "/mcp/z", "url": broken.URL},
		{"name": "b", "path": "/mcp/b", "url": broken.URL + "/b"},
		{"name": "a", "path": "/mcp/a", "url": broken.URL + "/a"},
	}
	f.save(t, state)
	failed, err := f.app.searchRouteTools(context.Background(), SearchMCPInput{Query: "patent"})
	if err != nil || len(failed.Matches) != 0 || !failed.Incomplete || failed.Stale || len(failed.UnavailableSources) != 3 {
		t.Fatalf("all failures returned retained tools: %+v %v", failed, err)
	}
}

func TestMCPModuleFallbackBoundedCancellation(t *testing.T) {
	sources := make([]UpstreamSource, 24)
	for i := range sources {
		sources[i] = UpstreamSource{ID: fmt.Sprintf("%02d", i)}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var active, peak atomic.Int32
	started := make(chan struct{}, len(sources))
	fetch := func(ctx context.Context, source UpstreamSource) (routeToolList, error) {
		if source.ID == "00" {
			return routeToolList{tools: []*mcp.Tool{{Name: "ready"}}}, nil
		}
		n := active.Add(1)
		defer active.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		started <- struct{}{}
		<-ctx.Done()
		return routeToolList{}, ctx.Err()
	}
	type response struct {
		out SearchMCPOut
		err error
	}
	done := make(chan response, 1)
	go func() {
		out, err := scanModuleTools(ctx, (Config{}).withTuningDefaults(), sources, fetch)
		done <- response{out, err}
	}()
	for range 8 {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("bounded fallback did not start workers")
		}
	}
	cancel()
	select {
	case got := <-done:
		if got.err != nil || len(got.out.Matches) != 1 || len(got.out.UnavailableSources) != 23 || len(got.out.SourceFailures) != 23 || !got.out.Incomplete || got.out.Stale || peak.Load() != 8 || active.Load() != 0 {
			t.Fatalf("cancellation silently omitted routes/workers: %+v peak=%d active=%d err=%v", got.out, peak.Load(), active.Load(), got.err)
		}
		for _, failure := range got.out.SourceFailures {
			if failure.Kind != "cancelled" {
				t.Fatalf("wrong cancel kind: %+v", failure)
			}
		}
	case <-time.After(time.Second):
		t.Fatal("fallback ignored cancellation")
	}
	if _, err := scanModuleTools(ctx, (Config{}).withTuningDefaults(), sources, fetch); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancel lost: %v", err)
	}
}

func TestMCPModuleKnownCallNoListAndNativeResult(t *testing.T) {
	upstream := mcp.NewServer(&mcp.Implementation{Name: "known-call", Version: "1"}, nil)
	var listCalls atomic.Int32
	upstream.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" {
				listCalls.Add(1)
			}
			return next(ctx, method, req)
		}
	})
	want := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "native text"}, &mcp.ImageContent{Data: []byte{1, 2}, MIMEType: "image/png"}, &mcp.ResourceLink{URI: "fixture://artifact", Name: "artifact"}}, StructuredContent: map[string]any{"native": true}, Meta: mcp.Meta{"fixture": "keep"}, IsError: true}
	upstream.AddTool(&mcp.Tool{Name: "known", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) { return want, nil })
	web := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, &mcp.StreamableHTTPOptions{JSONResponse: true}))
	defer web.Close()
	f := newModuleFixture(t, moduleFixtureState{Routes: []map[string]any{{"name": "fixture", "path": "/mcp/fixture", "url": web.URL}}})
	outer := mcp.NewServer(&mcp.Implementation{Name: "known-outer", Version: "1"}, nil)
	f.app.registerMCP(outer)
	outer.AddReceivingMiddleware(toolContractsMiddleware)
	got, err := contractClient(t, outer).CallTool(context.Background(), &mcp.CallToolParams{Name: "mcp", Arguments: map[string]any{"action": "call", "source": "fixture", "tool": "known"}})
	if err != nil || got == nil {
		t.Fatalf("known call: %v", err)
	}
	if mustContractJSON(t, got.Content) != mustContractJSON(t, want.Content) || mustContractJSON(t, got.StructuredContent) != mustContractJSON(t, want.StructuredContent) || got.Meta["fixture"] != "keep" || got.IsError != want.IsError {
		t.Fatalf("native result altered: %s", mustContractJSON(t, got))
	}
	if listCalls.Load() != 0 {
		t.Fatal("SDK call performed tools/list preflight")
	}
}

func TestMCPModuleUpstreamContextIsolation(t *testing.T) {
	type outerKey struct{}
	parent, cancel := context.WithCancel(context.WithValue(context.Background(), outerKey{}, "outer-protocol"))
	defer cancel()
	ctx, stop := upstreamContext(parent, time.Second)
	defer stop()
	if ctx.Value(outerKey{}) != nil {
		t.Fatal("inbound protocol value leaked")
	}
	cancel()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("parent cancellation lost")
	}
}

func TestMCPModuleCompactExactIdentity(t *testing.T) {
	upstream := newRouteUpstreamOptions(t, 0, []string{"summary"},
		&mcp.Tool{
			Name:        "exact_tool",
			Description: "summary",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":   map[string]any{"type": "string"},
					"limit":   map[string]any{"type": "integer"},
					"domains": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
				"required": []any{"query"},
			},
			OutputSchema: map[string]any{"type": "object", "description": "OUTPUT_SCHEMA_KEPT"},
			Title:        "Exact Tool Title",
			Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true},
			Meta:         mcp.Meta{"fixture": "keep"},
		},
		routeTool("summary", "no schema"),
	)
	f := newModuleFixture(t, moduleFixtureState{Routes: []map[string]any{{"name": "fixture", "path": "/mcp/fixture", "url": upstream.url()}}})
	server := mcp.NewServer(&mcp.Implementation{Name: "module-contract", Version: "1"}, nil)
	f.app.registerMCP(server)
	cs := contractClient(t, server)
	summary := mcpCall(t, cs, "mcp", map[string]any{"action": "tools", "source": "fixture"})
	// Only the compact params signature may travel: no schema object, and no
	// schema description (the hint's prose mention of action=schema is fine).
	if summary.IsError || !strings.Contains(toolText(summary), "exact_tool") || strings.Contains(toolText(summary), "\"inputSchema\"") || strings.Contains(toolText(summary), "description\":\"object\"") {
		t.Fatalf("compact summary before exact: %+v", summary)
	}
	if !strings.Contains(toolText(summary), "query: string*, domains?: string[], limit?: int") {
		t.Fatalf("compact params signature missing: %s", toolText(summary))
	}
	for _, name := range []string{"exact_tool", "wrong", "summary"} {
		result := mcpCall(t, cs, "mcp", map[string]any{"action": "schema", "source": "fixture", "tool": name})
		if name != "exact_tool" {
			if !result.IsError {
				t.Errorf("wrong name/missing schema accepted: %s", name)
			}
			continue
		}
		text := toolText(result)
		for _, marker := range []string{"readOnlyHint", "keep", "OUTPUT_SCHEMA_KEPT", "Exact Tool Title", "query"} {
			if !strings.Contains(text, marker) {
				t.Errorf("exact metadata %q lost: %s", marker, text)
			}
		}
	}
}

func TestMCPModuleSchemaReadsOnlyNeededPages(t *testing.T) {
	upstream := newRouteUpstreamOptions(t, 1, nil,
		routeTool("alpha", "first"), routeTool("beta", "second"), routeTool("gamma", "third"),
	)
	f := newModuleFixture(t, moduleFixtureState{Routes: []map[string]any{
		{"name": "fixture", "path": "/mcp/fixture", "url": upstream.url(), "description": "fixture purpose"},
	}})
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		pages int32
	}{{"alpha", 1}, {"beta", 2}, {"gamma", 3}} {
		t.Run(tc.name, func(t *testing.T) {
			before := upstream.lists.Load()
			_, schema, err := f.app.mcpToolSchema(ctx, "fixture", tc.name)
			if err != nil || schema.Tool["name"] != tc.name || schema.Source.Description != "fixture purpose" {
				t.Fatalf("unexpected schema: %+v, %v", schema, err)
			}
			if pages := upstream.lists.Load() - before; pages != tc.pages {
				t.Fatalf("tools/list pages = %d, want %d", pages, tc.pages)
			}
		})
	}
	listed, err := f.app.searchRouteTools(ctx, SearchMCPInput{Source: "fixture"})
	if err != nil || listed.Total != 3 {
		t.Fatalf("full listing lost tools: %+v, %v", listed, err)
	}
}

func TestRouteToolsRepeatedCursor(t *testing.T) {
	u := newRouteUpstream(t, routeTool("first", ""))
	u.server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "tools/list" {
				return next(ctx, method, req)
			}
			cursor := req.(*mcp.ListToolsRequest).Params.Cursor
			name, nextCursor := "first", "private-a"
			switch cursor {
			case "private-a":
				name, nextCursor = "second", "private-b"
			case "private-b":
				name = "third"
			}
			return &mcp.ListToolsResult{Tools: []*mcp.Tool{routeTool(name, "")}, NextCursor: nextCursor}, nil
		}
	})
	f := newModuleFixture(t, moduleFixtureState{Routes: []map[string]any{{"path": "/mcp/fixture", "url": u.url()}}})
	if _, _, err := f.app.mcpToolSchema(t.Context(), "fixture", "third"); err != nil {
		t.Fatalf("matching schema should stop before following the cursor: %v", err)
	}
	for _, in := range []SearchMCPInput{{Source: "fixture"}, {Query: "first"}} {
		out, err := f.app.searchRouteTools(t.Context(), in)
		want := 3
		if in.Query != "" {
			want = 1
		}
		if err != nil || !out.Incomplete || out.Total != want || len(out.Matches) != want || out.Matches[0].Name != "first" || len(out.UnavailableSources) != 0 || len(out.SourceFailures) != 0 {
			t.Errorf("repeated cursor lost tools: %+v err=%v", out, err)
		}
	}
	_, _, err := f.app.mcpToolSchema(t.Context(), "fixture", "missing")
	if err == nil || !strings.Contains(err.Error(), "repeated nextCursor") || strings.Contains(err.Error(), "private-") {
		t.Fatalf("expected a safe, explicit repeated cursor error, got %v", err)
	}
}

func TestRouteToolsPageLimit(t *testing.T) {
	var tools []*mcp.Tool
	for i := 1; i <= 51; i++ {
		tools = append(tools, routeTool(fmt.Sprintf("tool%02d", i), ""))
	}
	u := newRouteUpstreamOptions(t, 1, nil, tools...)
	other := newRouteUpstream(t, routeTool("tool99", ""))
	f := newModuleFixture(t, moduleFixtureState{Routes: []map[string]any{
		{"path": "/mcp/fixture", "url": u.url()},
		{"path": "/mcp/other", "url": other.url()},
	}})
	out, err := f.app.searchRouteTools(t.Context(), SearchMCPInput{Source: "fixture", Limit: 1})
	if err != nil || u.lists.Load() != 50 || !out.Incomplete || out.Total != 50 || len(out.Matches) != 1 || out.Matches[0].Name != "tool01" {
		t.Errorf("limited listing: pages=%d out=%+v err=%v", u.lists.Load(), out, err)
	}
	out, err = f.app.searchRouteTools(t.Context(), SearchMCPInput{Query: "tool"})
	if err != nil || !out.Incomplete || out.Total != 51 || len(out.Matches) != 51 || out.Matches[49].Name != "tool50" || out.Matches[50].Name != "tool99" || len(out.UnavailableSources) != 0 || len(out.SourceFailures) != 0 {
		t.Errorf("cross-source listing: total=%d incomplete=%v unavailable=%v err=%v", out.Total, out.Incomplete, out.UnavailableSources, err)
	}
	if _, _, err := f.app.mcpToolSchema(t.Context(), "fixture", "tool50"); err != nil {
		t.Fatalf("schema found on page 50: %v", err)
	}
	if _, _, err := f.app.mcpToolSchema(t.Context(), "fixture", "tool51"); err == nil || !strings.Contains(err.Error(), "50 pages") {
		t.Fatalf("missing schema at page limit must report truncation: %v", err)
	}
	u.setTools(tools[:50]...)
	if out, err := f.app.searchRouteTools(t.Context(), SearchMCPInput{Source: "fixture"}); err != nil || out.Total != 50 || out.Incomplete {
		t.Fatalf("complete listing: total=%d err=%v", out.Total, err)
	}
}

func TestMCPModuleParameterSignatureFormatting(t *testing.T) {
	properties := func(values map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": values}
	}
	cases := []struct {
		name   string
		schema any
		want   string
	}{
		{"no schema", nil, ""},
		{"no properties", map[string]any{"type": "object"}, ""},
		{"empty properties", properties(map[string]any{}), ""},
		{"types", properties(map[string]any{"n": map[string]any{"type": "number"}, "b": map[string]any{"type": "boolean"}, "o": map[string]any{"type": "object"}, "i": map[string]any{"type": "integer"}}), "b?: bool, i?: int, n?: num, o?: object"},
		{"array element", properties(map[string]any{"tags": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}, "rows": map[string]any{"type": "array", "items": map[string]any{"type": "object"}}, "raw": map[string]any{"type": "array"}}), "raw?: array, rows?: object[], tags?: string[]"},
		{"nullable union", properties(map[string]any{"name": map[string]any{"type": []any{"null", "string"}}}), "name?: string"},
		{"unknown union", properties(map[string]any{"either": map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "integer"}}}}), "either?: any"},
		{"small enum", properties(map[string]any{"mode": map[string]any{"type": "string", "enum": []any{"fast", "safe"}}}), "mode?: string(fast|safe)"},
		{"large enum", properties(map[string]any{"mode": map[string]any{"type": "string", "enum": []any{"a", "b", "c", "d", "e"}}}), "mode?: string"},
		{
			"multi type union",
			properties(map[string]any{"mixed": map[string]any{"type": []any{"string", "integer"}}}),
			"mixed?: string|int",
		},
		{
			"nullable multi type union keeps every concrete member",
			properties(map[string]any{"mixed": map[string]any{"type": []any{"null", "string", "integer"}}}),
			"mixed?: string|int",
		},
		{
			"three member union",
			properties(map[string]any{"mixed": map[string]any{"type": []any{"boolean", "number", "string"}}}),
			"mixed?: bool|num|string",
		},
		{
			"four member union falls back to any",
			properties(map[string]any{"mixed": map[string]any{"type": []any{"string", "integer", "number", "boolean"}}}),
			"mixed?: any",
		},
		{
			"unrecognized union member falls back to any",
			properties(map[string]any{"mixed": map[string]any{"type": []any{"string", "custom"}}}),
			"mixed?: any",
		},
		{
			"enum without type",
			properties(map[string]any{"mode": map[string]any{"enum": []any{"fast", "safe"}}}),
			"mode?: string(fast|safe)",
		},
		{
			"enum without type stays any when the set is too large",
			properties(map[string]any{"mode": map[string]any{"enum": []any{"a", "b", "c", "d", "e"}}}),
			"mode?: any",
		},
		{
			"enum with a non-string member stays any",
			properties(map[string]any{"mode": map[string]any{"enum": []any{"fast", 7}}}),
			"mode?: any",
		},
		{
			"enum with an empty string member stays any",
			properties(map[string]any{"mode": map[string]any{"enum": []any{"fast", ""}}}),
			"mode?: any",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parameterSignature(tc.schema); got != tc.want {
				t.Fatalf("signature = %q, want %q", got, tc.want)
			}
		})
	}
	t.Run("required before optional", func(t *testing.T) {
		schema := map[string]any{"type": "object", "properties": map[string]any{"zeta": map[string]any{"type": "string"}, "alpha": map[string]any{"type": "string"}}, "required": []any{"zeta"}}
		if got := parameterSignature(schema); got != "zeta: string*, alpha?: string" {
			t.Fatalf("required ordering lost: %q", got)
		}
	})
	t.Run("parameter count cap", func(t *testing.T) {
		values := map[string]any{}
		for i := 0; i < 15; i++ {
			values[fmt.Sprintf("p%02d", i)] = map[string]any{"type": "string"}
		}
		got := parameterSignature(properties(values))
		if !strings.HasSuffix(got, ", ... (+3 more; use action=schema)") || strings.Count(got, "?:") != maxSignatureParams {
			t.Fatalf("parameter cap missing: %q", got)
		}
	})
	t.Run("length cap", func(t *testing.T) {
		values := map[string]any{}
		for i := 0; i < maxSignatureParams; i++ {
			values[fmt.Sprintf("%s_%02d", strings.Repeat("x", 40), i)] = map[string]any{"type": "string"}
		}
		got := parameterSignature(properties(values))
		if got == "" || len(got) > maxSignatureChars || !strings.Contains(got, "more; use action=schema") {
			t.Fatalf("length cap ineffective: len=%d %q", len(got), got)
		}
	})
}
