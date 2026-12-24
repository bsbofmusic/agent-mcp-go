package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestV442RouteTransportErrorsDropURL(t *testing.T) {
	for _, stage := range []string{"connect", "tools/list"} {
		t.Run(stage, func(t *testing.T) {
			upstream := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
			handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, &mcp.StreamableHTTPOptions{JSONResponse: true})
			var aborted atomic.Bool
			web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				if stage == "connect" || bytes.Contains(body, []byte(`"tools/list"`)) {
					aborted.Store(true)
					panic(http.ErrAbortHandler)
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
				handler.ServeHTTP(w, r)
			}))
			defer web.Close()
			app := &App{config: &ConfigStore{cfg: Config{MCPDiscoveryTimeoutSec: 5}}}
			source := UpstreamSource{ID: "fixture", URL: web.URL + "/mcp/fixture"}
			_, err := app.fetchRouteTools(t.Context(), source)
			var directory *moduleDirectoryError
			if !aborted.Load() || !errors.As(err, &directory) {
				t.Fatalf("expected a directory failure during %s, got %v", stage, err)
			}
			var urlErr *url.Error
			if errors.As(err, &urlErr) || strings.Contains(directory.err.Error(), web.URL) {
				t.Fatalf("upstream URL in transport error: %v", directory.err)
			}
		})
	}
}

func TestV442RouteToolsDeduplicateWithinSource(t *testing.T) {
	u := newRouteUpstream(t, routeTool("echo", "first"))
	u.server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "tools/list" {
				return next(ctx, method, req)
			}
			if req.(*mcp.ListToolsRequest).Params.Cursor == "" {
				return &mcp.ListToolsResult{Tools: []*mcp.Tool{routeTool("echo", "first")}, NextCursor: "next"}, nil
			}
			return &mcp.ListToolsResult{Tools: []*mcp.Tool{routeTool("echo", "duplicate")}}, nil
		}
	})
	other := newRouteUpstream(t, routeTool("echo", "other source"))
	f := newModuleFixture(t, moduleFixtureState{Routes: []map[string]any{
		{"path": "/mcp/a", "url": u.url()}, {"path": "/mcp/b", "url": other.url()},
	}})
	for source, want := range map[string]int{"a": 1, "": 2} {
		out, err := f.app.searchRouteTools(t.Context(), SearchMCPInput{Source: source, Query: "echo"})
		if err != nil || out.Incomplete || out.Total != want || len(out.Matches) != want || out.Matches[0].Description != "first" {
			t.Errorf("source %q: %+v, err=%v", source, out, err)
		} else if source == "" && out.Matches[1].SourceId != "b" {
			t.Errorf("same name from another source was lost: %+v", out.Matches)
		}
	}
}

func TestV442RouteDuplicatePathUsesSortedBindAddress(t *testing.T) {
	var match adminMatch
	match.Path.Exact = "/mcp/same"
	listeners := map[string]adminListener{"default": {Routes: map[string]adminRoute{"r": {Matches: []adminMatch{match}}}}}
	a := adminBind{Address: "127.0.0.1:19001", Listeners: listeners}
	b := adminBind{Address: "127.0.0.1:19002", Listeners: listeners}
	for _, binds := range [][]adminBind{{b, a}, {a, b}} {
		sources := sourcesFromAdminDump(adminDump{Binds: binds})
		if len(sources) != 1 || sources[0].URL != "http://127.0.0.1:19001/mcp/same" {
			t.Errorf("duplicate route resolved to %+v", sources)
		}
	}
}

func TestV442RouteSchemaMissingInputSchema(t *testing.T) {
	u := newRouteUpstreamOptions(t, 1, []string{"summary"}, routeTool("summary", "no schema"), routeTool("zzz", "later page"))
	f := newModuleFixture(t, moduleFixtureState{Routes: []map[string]any{{"path": "/mcp/fixture", "url": u.url()}}})
	if _, _, err := f.app.mcpToolSchema(t.Context(), "fixture", "absent"); err == nil || !strings.Contains(err.Error(), "tool schema not found") {
		t.Errorf("unlisted tool: %v", err)
	}
	// Once the name matches, a broken next page must not mask the missing schema.
	u.server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" && req.(*mcp.ListToolsRequest).Params.Cursor != "" {
				t.Error("schema lookup continued after matching the tool name")
				return nil, errors.New("later page unavailable")
			}
			return next(ctx, method, req)
		}
	})
	if _, _, err := f.app.mcpToolSchema(t.Context(), "fixture", "summary"); err == nil || !strings.Contains(err.Error(), "inputSchema") || strings.Contains(err.Error(), "not found") {
		t.Errorf("listed tool without inputSchema: %v", err)
	}
}
