package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The running build reports its own version from the single `version`
// constant, so an operator never has to trust a document or a Skill for it.

// contractToolsClient connects to the full tool surface behind the same
// contract middleware the binary installs, so toolText sees the host's text.
func contractToolsClient(t *testing.T, app *App) *mcp.ClientSession {
	t.Helper()
	server := newTestToolsServer(t, app)
	server.AddReceivingMiddleware(app.toolContractsMiddleware)
	return contractClient(t, server)
}

func TestBriefConfigLeadsWithVersion(t *testing.T) {
	app, _, _ := testApp(t)
	cs := contractToolsClient(t, app)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "brief", Arguments: map[string]any{"sections": "config"}})
	if err != nil || res.IsError {
		t.Fatalf("brief config failed: %v %s", err, toolText(res))
	}
	first, rest, _ := strings.Cut(toolText(res), "\n")
	if first != "version="+version {
		t.Fatalf("first line = %q, want %q", first, "version="+version)
	}
	if !strings.Contains(rest, "debug_request_phases=") {
		t.Fatalf("tuning report missing after the version line: %q", rest)
	}
}

func TestHealthzCarriesVersionHeader(t *testing.T) {
	_, srv, _ := testApp(t)
	resp, err := srv.Client().Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "ok\n" {
		t.Fatalf("healthz changed: %d %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get("X-AMG-Version"); got != version {
		t.Fatalf("X-AMG-Version = %q, want %q", got, version)
	}
}
