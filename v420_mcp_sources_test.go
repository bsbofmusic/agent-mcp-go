package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func v420ConfigFile(t *testing.T, fields map[string]any) string {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal(mustMarshal(t, validAgentGatewayConfig(t)), &obj); err != nil {
		t.Fatal(err)
	}
	for key, value := range fields {
		obj[key] = value
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, mustMarshal(t, obj), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTier2V420MCPServerConfig(t *testing.T) {
	t.Run("valid endpoints and environment reference survive settings", func(t *testing.T) {
		const secret = "sample-upstream-token"
		t.Setenv("AMG_FIXTURE_TOKEN", secret)
		servers := []map[string]string{
			{"name": "Alpha_1", "url": "https://mcp.example.test:8443/path", "bearer_token_env": "AMG_FIXTURE_TOKEN"},
			{"name": "two", "url": "http://127.0.0.2/mcp"},
			{"name": "three", "url": "http://[::1]:8123/mcp"},
		}
		assertServers := func(cfg Config) {
			t.Helper()
			encoded := mustMarshal(t, cfg)
			var stored struct {
				Servers []map[string]string `json:"mcp_servers"`
			}
			if err := json.Unmarshal(encoded, &stored); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(stored.Servers, servers) || strings.Contains(string(encoded), secret) {
				t.Fatalf("mcp_servers did not round trip as references: %v", stored.Servers)
			}
		}
		path := v420ConfigFile(t, map[string]any{"mcp_servers": servers})
		store, err := newConfigStore(path)
		if err != nil {
			t.Fatal(err)
		}
		snapshot := store.Get()
		assertServers(snapshot)
		snapshot.MCPServers[0].URL = "https://changed.example.test"
		assertServers(store.Get())
		seconds := 12
		if _, changed, err := store.UpdateWithChange(SettingsInput{CommandTimeoutSeconds: &seconds}); err != nil || !changed {
			t.Fatalf("settings update: changed=%v err=%v", changed, err)
		}
		reset := true
		if got, changed, err := store.UpdateWithChange(SettingsInput{Reset: &reset}); err != nil || !changed {
			t.Fatalf("settings reset: changed=%v err=%v", changed, err)
		} else {
			assertServers(got)
		}
		persisted, err := readConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		assertServers(persisted)
	})

	t.Run("empty list may use AgentGateway", func(t *testing.T) {
		path := v420ConfigFile(t, map[string]any{
			"agentgateway_admin_url": "http://127.0.0.1:9/config_dump",
			"mcp_servers":            []any{},
		})
		if _, err := readConfig(path); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("invalid endpoint", func(t *testing.T) {
		for _, endpoint := range []string{
			"", "/mcp", "https://:443/mcp", "https:opaque", "stdio://example.test/mcp", "http://example.test/mcp",
			"http://localhost/mcp", "http://localhost./mcp", "http://0.0.0.0/mcp", "http://127.1/mcp",
			"https://user:sample-secret@example.test/mcp", "https://example.test/%sample-secret",
			"https://example.test/mcp?token=sample-secret", "https://example.test/mcp?",
			"https://example.test/mcp#sample-secret", "https://example.test/mcp#", "https://example.test:65536/mcp",
		} {
			path := v420ConfigFile(t, map[string]any{"mcp_servers": []map[string]string{{"name": "a", "url": endpoint}}})
			if _, err := readConfig(path); err == nil || strings.Contains(err.Error(), "sample-secret") {
				t.Errorf("invalid endpoint %q not safely rejected: %v", endpoint, err)
			}
		}
	})

	t.Run("invalid and colliding names", func(t *testing.T) {
		for _, name := range []string{"", " a", "a ", "a/b", "a b", ".", "a.b", "-a", "全角", "alpha", "ALPHA"} {
			path := v420ConfigFile(t, map[string]any{"mcp_servers": []map[string]string{
				{"name": "alpha", "url": "https://example.test/first"},
				{"name": name, "url": "https://example.test/second"},
			}})
			if _, err := readConfig(path); err == nil {
				t.Errorf("invalid or colliding name %q accepted", name)
			}
		}
	})

	t.Run("invalid environment name", func(t *testing.T) {
		for _, env := range []string{"1TOKEN", "TOKEN=literal", " TOKEN", "TOKEN\n", "$TOKEN"} {
			path := v420ConfigFile(t, map[string]any{"mcp_servers": []map[string]string{
				{"name": "a", "url": "https://example.test/mcp", "bearer_token_env": env},
			}})
			if _, err := readConfig(path); err == nil {
				t.Errorf("invalid bearer_token_env %q accepted", env)
			}
		}
	})

	t.Run("conflicting discovery modes", func(t *testing.T) {
		path := v420ConfigFile(t, map[string]any{
			"agentgateway_admin_url": "http://127.0.0.1:9/config_dump",
			"mcp_servers":            []map[string]string{{"name": "a", "url": "https://example.test/mcp"}},
		})
		if _, err := readConfig(path); err == nil {
			t.Fatal("both discovery modes accepted")
		}
	})
}

func TestTier2V420MinimalStructuralConfig(t *testing.T) {
	dir := t.TempDir()
	minimal := Config{Listen: "127.0.0.1:3100", WorkRoot: dir, StateDir: filepath.Join(dir, "state"), TokenFile: filepath.Join(dir, "token")}
	var obj map[string]any
	if err := json.Unmarshal(mustMarshal(t, minimal), &obj); err != nil {
		t.Fatal(err)
	}
	if len(obj) != 4 {
		t.Errorf("minimal config has %d keys, want 4: %v", len(obj), obj)
	}
	root := filepath.Join(dir, "optional-skills")
	path := v420ConfigFile(t, map[string]any{"skills_roots": []string{root}})
	cfg, err := readConfig(path)
	if err != nil || !strings.Contains(string(mustMarshal(t, cfg)), `"skills_roots"`) {
		t.Fatalf("skills_roots must survive config loading: %v", err)
	}
	for _, bad := range []string{"", "relative", root + "\x00"} {
		path := v420ConfigFile(t, map[string]any{"skills_roots": []string{bad}})
		if _, err := readConfig(path); err == nil {
			t.Errorf("invalid skills root %q accepted", bad)
		}
	}
}

func TestTier2V420ConfiguredMCPWirePath(t *testing.T) {
	const firstToken = "fixture-first/+/token="
	const secondToken = "fixture-second-token"
	t.Setenv("AMG_FIXTURE_FIRST", firstToken)
	t.Setenv("AMG_FIXTURE_SECOND", secondToken)
	t.Setenv("AMG_FIXTURE_EMPTY", "")
	t.Setenv("AMG_FIXTURE_INVALID", "fixture-invalid\nheader")

	upstream := mcp.NewServer(&mcp.Implementation{Name: "configured-fixture", Version: "1"}, nil)
	var listCalls atomic.Int32
	upstream.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" {
				listCalls.Add(1)
			}
			return next(ctx, method, req)
		}
	})
	want := &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: "native diagnostic"},
			&mcp.ImageContent{Data: []byte{1, 2}, MIMEType: "image/png"},
			&mcp.ResourceLink{URI: "fixture://artifact", Name: "artifact"},
		},
		StructuredContent: map[string]any{"native": true}, Meta: mcp.Meta{"fixture": "keep"}, IsError: true,
	}
	upstream.AddTool(&mcp.Tool{
		Name: "exact_tool", Description: "fixture summary",
		InputSchema: map[string]any{"type": "object", "description": "FULL_FIXTURE_SCHEMA"},
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if string(req.Params.Arguments) != `{"value":42}` {
			t.Errorf("upstream tool arguments changed: %s", req.Params.Arguments)
		}
		return want, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, &mcp.StreamableHTTPOptions{JSONResponse: true})
	type sourceFixture struct {
		bearer string
		hits   atomic.Int32
	}
	fixtures := map[string]*sourceFixture{
		"/first": {bearer: "Bearer " + firstToken}, "/second": {bearer: "Bearer " + secondToken}, "/public": {},
		"/empty": {bearer: "must fail before HTTP"}, "/invalid": {bearer: "must fail before HTTP"},
	}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture := fixtures[r.URL.Path]
		if fixture == nil {
			t.Errorf("unexpected upstream path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fixture.hits.Add(1)
		if r.Header.Get("Authorization") != fixture.bearer || r.Header.Get("Cookie") != "" || r.Header.Get("Origin") != "" {
			t.Errorf("upstream %s received the wrong request credentials", r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer remote.Close()
	cfg := baseTestConfig(t, t.TempDir(), "")
	cfg.AllowedOrigins = []string{"https://fixture-client.example.test"}
	cfg.MCPServers = []MCPServerConfig{
		{Name: "z-public", URL: remote.URL + "/public"},
		{Name: "bad-token", URL: remote.URL + "/invalid", BearerTokenEnv: "AMG_FIXTURE_INVALID"},
		{Name: "b-private", URL: remote.URL + "/second", BearerTokenEnv: "AMG_FIXTURE_SECOND"},
		{Name: "empty-token", URL: remote.URL + "/empty", BearerTokenEnv: "AMG_FIXTURE_EMPTY"},
		{Name: "a-private", URL: remote.URL + "/first", BearerTokenEnv: "AMG_FIXTURE_FIRST"},
	}
	app := newTestAppWithConfig(t, cfg)
	t.Cleanup(app.transfers.close)
	outer := httptest.NewServer(app.handler())
	defer outer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	invoke := func(arguments map[string]any) *mcp.CallToolResult {
		t.Helper()
		body := mustMarshal(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "mcp", "arguments": arguments}})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, outer.URL+"/mcp/stateless", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = cfg.Listen
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+string(app.token))
		req.Header.Set("Cookie", "session=inbound-only")
		req.Header.Set("Origin", cfg.AllowedOrigins[0])
		resp, err := outer.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var reply struct {
			Result *mcp.CallToolResult `json:"result"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil || resp.StatusCode != http.StatusOK || reply.Result == nil {
			t.Fatalf("AMG MCP call %v returned HTTP %d: %v", arguments, resp.StatusCode, err)
		}
		return reply.Result
	}
	decode := func(result *mcp.CallToolResult, into any) {
		t.Helper()
		if result.IsError {
			t.Fatalf("AMG MCP action failed: %s", toolText(result))
		}
		if err := json.Unmarshal([]byte(toolText(result)), into); err != nil {
			t.Fatal(err)
		}
	}
	sourceResult := invoke(map[string]any{"action": "sources"})
	var sources SourcesOut
	decode(sourceResult, &sources)
	var ids []string
	for _, source := range sources.Sources {
		ids = append(ids, source.ID)
		if source.ID != source.Name || !strings.HasPrefix(source.URL, remote.URL+"/") {
			t.Fatalf("configured source identity changed: %+v", source)
		}
	}
	if sources.Total != 5 || !reflect.DeepEqual(ids, []string{"a-private", "b-private", "bad-token", "empty-token", "z-public"}) {
		t.Fatalf("configured sources are missing or out of order: %+v", sources)
	}
	for path, fixture := range fixtures {
		if fixture.hits.Load() != 0 {
			t.Fatalf("startup or sources listing contacted %s", path)
		}
	}
	if wire := string(mustMarshal(t, sourceResult)); strings.Contains(wire, firstToken) || strings.Contains(wire, secondToken) || strings.Contains(wire, "AMG_FIXTURE_") {
		t.Fatal("configured credentials or environment references appeared in sources listing")
	}
	result := invoke(map[string]any{"action": "call", "source": "a-private", "tool": "exact_tool", "arguments": map[string]any{"value": 42}})
	if !bytes.Equal(mustMarshal(t, result), mustMarshal(t, want)) || listCalls.Load() != 0 {
		t.Fatalf("known call changed native result or performed tools/list: %s", toolText(result))
	}
	if fixtures["/second"].hits.Load() != 0 || fixtures["/public"].hits.Load() != 0 {
		t.Fatal("known call contacted an unselected source")
	}
	for _, action := range []string{"tools", "schema"} {
		got := invoke(map[string]any{"action": action, "source": "b-private", "tool": "exact_tool"})
		if got.IsError || !strings.Contains(toolText(got), "exact_tool") || strings.Contains(toolText(got), "FULL_FIXTURE_SCHEMA") != (action == "schema") {
			t.Fatalf("unexpected %s result: %s", action, toolText(got))
		}
	}
	var scan SearchMCPOut
	decode(invoke(map[string]any{"action": "tools", "query": "fixture"}), &scan)
	if scan.Total != 3 || !scan.Incomplete || !reflect.DeepEqual(scan.UnavailableSources, []string{"bad-token", "empty-token"}) {
		t.Fatalf("unhealthy configured credentials did not isolate from healthy sources: %+v", scan)
	}
	if fixtures["/empty"].hits.Load() != 0 || fixtures["/invalid"].hits.Load() != 0 || fixtures["/public"].hits.Load() == 0 {
		t.Fatal("missing/invalid bearer failed open or peer source was skipped")
	}
}

func TestTier2V420MCPAuthFailuresFailClosed(t *testing.T) {
	const secret = "configured-fixture-bearer"
	t.Setenv("AMG_FIXTURE_TOKEN", secret)
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var hits atomic.Int32
			var redirected atomic.Int32
			upstream := mcp.NewServer(&mcp.Implementation{Name: "fallback-fixture", Version: "1"}, nil)
			upstream.AddTool(routeTool("known", "fixture"), func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "fallback was attempted"}}}, nil
			})
			handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, &mcp.StreamableHTTPOptions{JSONResponse: true})
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				redirected.Add(1)
				handler.ServeHTTP(w, r)
			}))
			defer target.Close()
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if hits.Add(1) != 1 {
					handler.ServeHTTP(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer error_description="%s"`, secret))
				w.Header().Set("Location", target.URL+"/mcp?credential="+secret)
				w.WriteHeader(status)
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"%s"}}`, secret)
			}))
			defer remote.Close()
			app := &App{config: &ConfigStore{cfg: Config{MCPServers: []MCPServerConfig{{Name: "guarded", URL: remote.URL, BearerTokenEnv: "AMG_FIXTURE_TOKEN"}}}}}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			result, _, err := app.mcpCallTool(ctx, "guarded", "known", nil)
			if result != nil || err == nil || !strings.Contains(err.Error(), fmt.Sprintf("HTTP %d", status)) || strings.Contains(err.Error(), secret) {
				t.Fatalf("auth/redirect failure did not produce a safe status: result=%v error=%v", result, err)
			}
			if hits.Load() != 1 || redirected.Load() != 0 {
				t.Fatalf("auth/redirect did not stop requests: source=%d redirected=%d", hits.Load(), redirected.Load())
			}
		})
	}
}

func TestTier2V420MCPClosesEstablishedSessionAfterRejection(t *testing.T) {
	const token = "configured-fixture-bearer"
	t.Setenv("AMG_FIXTURE_TOKEN", token)
	upstream := mcp.NewServer(&mcp.Implementation{Name: "session-fixture", Version: "1"}, nil)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, &mcp.StreamableHTTPOptions{JSONResponse: true})
	var deletes, calls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Mcp-Session-Id") != "" {
			if r.Method == http.MethodDelete {
				deletes.Add(1)
			}
			if r.Method == http.MethodPost {
				var msg struct{ Method string }
				body, err := io.ReadAll(r.Body)
				if err != nil || json.Unmarshal(body, &msg) != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
				if msg.Method == "tools/call" {
					calls.Add(1)
					w.WriteHeader(http.StatusForbidden)
					return
				}
			}
		}
		handler.ServeHTTP(w, r)
	}))
	defer remote.Close()
	app := &App{config: &ConfigStore{cfg: Config{MCPServers: []MCPServerConfig{{Name: "guarded", URL: remote.URL, BearerTokenEnv: "AMG_FIXTURE_TOKEN"}}}}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if result, _, err := app.mcpCallTool(ctx, "guarded", "known", nil); result != nil || err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected session-scoped call rejection: %v %v", result, err)
	}
	if calls.Load() != 1 || deletes.Load() != 1 {
		t.Fatalf("expected a rejected call and cleanup of its established session, got %d calls and %d deletes", calls.Load(), deletes.Load())
	}
}
