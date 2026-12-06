package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// newAdminDumpApp points an App at a throwaway HTTP server that answers the
// AgentGateway /config_dump endpoint. Route discovery then runs the real
// production client with zero helper subprocesses.
func newAdminDumpApp(t *testing.T, handler http.HandlerFunc) *App {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &App{config: &ConfigStore{cfg: Config{AgentGatewayAdminURL: srv.URL + "/config_dump"}}}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestMCPDiscoveryRouteOnly proves route discovery is driven purely by the
// Admin API config dump: a route whose path maps onto a live in-process
// Streamable HTTP server is listed from that server, with no bridge.
func TestMCPDiscoveryRouteOnly(t *testing.T) {
	upstream := newRouteUpstream(t, routeTool("exact_tool", "route directory"))
	f := newModuleFixture(t, moduleFixtureState{Routes: []map[string]any{
		{"name": "fixture", "path": "/mcp/fixture", "url": upstream.url()},
	}})
	sources, err := f.app.listSources(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 1 || sources[0].ID != "fixture" || sources[0].URL != upstream.url()+"/mcp/fixture" {
		t.Fatalf("route discovery changed: %+v", sources)
	}
	if upstream.hits.Load() != 0 {
		t.Fatal("route discovery initialized a route target")
	}
	got, err := f.app.searchRouteTools(context.Background(), SearchMCPInput{Source: "fixture"})
	if err != nil || len(got.Matches) != 1 || got.Matches[0].Name != "exact_tool" {
		t.Fatalf("route listing did not use the route URL: %+v %v", got, err)
	}
	if upstream.hits.Load() == 0 {
		t.Fatal("route listing bypassed the route URL")
	}
	_, schema, err := f.app.mcpToolSchema(context.Background(), "fixture", "exact_tool")
	if err != nil || schema.Tool["name"] != "exact_tool" {
		t.Fatalf("exact schema did not use the route URL: %+v %v", schema, err)
	}
	if _, _, err := f.app.mcpToolSchema(context.Background(), "fixture", "missing_tool"); err == nil {
		t.Fatal("unknown tool schema accepted")
	}
}

// TestMCPDiscoveryWildcardBindNormalized proves a wildcard IPv6 bind is dialable:
// "[::]:19090" collapses to loopback so discovery yields 127.0.0.1:19090.
func TestMCPDiscoveryWildcardBindNormalized(t *testing.T) {
	var match adminMatch
	match.Path.Exact = "/mcp/alpha"
	dump := adminDump{Binds: []adminBind{{
		Address:   "[::]:19090",
		Listeners: map[string]adminListener{"default": {Routes: map[string]adminRoute{"alpha": {Name: "alpha", Matches: []adminMatch{match}}}}},
	}}}
	sources := sourcesFromAdminDump(dump)
	if len(sources) != 1 || sources[0].URL != "http://127.0.0.1:19090/mcp/alpha" {
		t.Fatalf("wildcard bind not normalized: %+v", sources)
	}
	// No `# agw-desc:` comment is configured, so the description stays
	// empty instead of being guessed.
	if sources[0].Description != "" {
		t.Fatalf("description fabricated without agw-desc: %+v", sources[0])
	}
}

// TestMCPDiscoveryDescriptions proves # agw-desc: is read from a preceding line
// and an inline comment, and that a blank line drops a stale pending comment.
func TestMCPDiscoveryDescriptions(t *testing.T) {
	preceding := "routes:\n  # agw-desc: preceding desc\n  - name: alpha\n"
	if got := parseAgwRouteDescriptions(preceding); got["alpha"] != "preceding desc" {
		t.Fatalf("preceding agw-desc lost: %+v", got)
	}
	inline := "routes:\n  - name: beta  # agw-desc: inline desc\n"
	if got := parseAgwRouteDescriptions(inline); got["beta"] != "inline desc" {
		t.Fatalf("inline agw-desc lost: %+v", got)
	}
	blank := "routes:\n  # agw-desc: lost\n\n  - name: gamma\n"
	if got := parseAgwRouteDescriptions(blank); len(got) != 0 {
		t.Fatalf("blank line did not clear pending agw-desc: %+v", got)
	}
	// A `# agw-desc:` comment outside the top-level routes: section is ignored.
	nonRoutes := "binds:\n  # agw-desc: ignored\n  - name: delta\n"
	if got := parseAgwRouteDescriptions(nonRoutes); len(got) != 0 {
		t.Fatalf("non-routes section produced a description: %+v", got)
	}
}

// TestMCPDiscoveryDescriptionFailOpen proves loadAgwRouteDescriptions stays
// fail-open for a missing file, a non-regular path, and an oversized file.
func TestMCPDiscoveryDescriptionFailOpen(t *testing.T) {
	if got := loadAgwRouteDescriptions(filepath.Join(t.TempDir(), "missing.yaml")); got != nil {
		t.Fatalf("missing config file did not fail open: %+v", got)
	}
	if got := loadAgwRouteDescriptions(t.TempDir()); got != nil {
		t.Fatalf("directory path did not fail open: %+v", got)
	}
	big := filepath.Join(t.TempDir(), "big.yaml")
	if err := os.WriteFile(big, []byte("routes:\n# agw-desc: x\n"+strings.Repeat("#", 1<<20)), 0600); err != nil {
		t.Fatal(err)
	}
	if got := loadAgwRouteDescriptions(big); got != nil {
		t.Fatalf("oversized config did not fail open: %+v", got)
	}
}

// TestMCPDiscoveryDescriptionFIFOFailsOpen proves a FIFO planted at the
// configured agentgateway_config_path fails open immediately instead of
// blocking listSources forever on an open() that waits for a writer.
func TestMCPDiscoveryDescriptionFIFOFailsOpen(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "agentgateway.yaml")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}
	done := make(chan map[string]string, 1)
	go func() { done <- loadAgwRouteDescriptions(fifo) }()
	select {
	case got := <-done:
		if got != nil {
			t.Fatalf("FIFO config did not fail open: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("loadAgwRouteDescriptions blocked on a FIFO instead of failing open")
	}
}

// TestMCPDiscoveryUnconfigured proves an empty admin URL is reported rather than
// guessed.
func TestMCPDiscoveryUnconfigured(t *testing.T) {
	app := &App{config: &ConfigStore{cfg: Config{}}}
	if _, err := app.listSources(context.Background()); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("unconfigured admin URL not reported: %v", err)
	}
}

// TestMCPDiscoveryHTTPErrorNoBodyLeak proves a non-200 status is summarized by
// status only, never echoing a response body that may hold credentials.
func TestMCPDiscoveryHTTPErrorNoBodyLeak(t *testing.T) {
	app := newAdminDumpApp(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "private token=SECRET dump", http.StatusInternalServerError)
	})
	_, err := app.listSources(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("HTTP 500 not surfaced: %v", err)
	}
	if strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("error body leaked credentials: %v", err)
	}
}

// TestMCPDiscoveryRedirectRefused proves the client never follows a redirect,
// so discovery cannot be bounced to an unintended endpoint.
func TestMCPDiscoveryRedirectRefused(t *testing.T) {
	var targetHits int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits++
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)
	app := newAdminDumpApp(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	})
	_, err := app.listSources(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("redirect not refused: %v", err)
	}
	if targetHits != 0 {
		t.Fatalf("redirect was followed: %d hits", targetHits)
	}
}

// TestMCPDiscoveryInvalidJSON proves an undecodable dump is reported.
func TestMCPDiscoveryInvalidJSON(t *testing.T) {
	app := newAdminDumpApp(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not json"))
	})
	if _, err := app.listSources(context.Background()); err == nil || !strings.Contains(err.Error(), "decode") {
		t.Fatalf("invalid JSON not reported: %v", err)
	}
}

// TestMCPDiscoveryOversizeRejected proves a dump past the 4 MiB bound is rejected
// instead of streamed into memory.
func TestMCPDiscoveryOversizeRejected(t *testing.T) {
	app := newAdminDumpApp(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("a", (4<<20)+64)))
	})
	if _, err := app.listSources(context.Background()); err == nil || !strings.Contains(err.Error(), "4 MiB") {
		t.Fatalf("oversized dump not rejected: %v", err)
	}
}

// TestMCPDiscoveryZeroRoutes proves a dump with no /mcp routes yields an empty,
// non-nil slice and no error.
func TestMCPDiscoveryZeroRoutes(t *testing.T) {
	var match adminMatch
	match.Path.Exact = "/other"
	dump := adminDump{Binds: []adminBind{{
		Address:   "127.0.0.1:19090",
		Listeners: map[string]adminListener{"default": {Routes: map[string]adminRoute{"other": {Name: "other", Matches: []adminMatch{match}}}}},
	}}}
	body := mustMarshal(t, dump)
	app := newAdminDumpApp(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	})
	sources, err := app.listSources(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if sources == nil || len(sources) != 0 {
		t.Fatalf("zero routes did not yield an empty slice: %#v", sources)
	}
}
