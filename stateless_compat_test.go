package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"testing"
)

func TestStatelessMCPCompatibilityAndAuth(t *testing.T) {
	_, srv, token := testApp(t)
	request := func(path, method, value string, auth bool) (int, map[string]any, http.Header) {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(value))
		if err != nil {
			t.Fatal(err)
		}
		// Same explicitly allowlisted reverse-proxy Host as the live service.
		req.Host = "127.0.0.1:3100"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if auth {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			t.Fatal(err)
		}
		var parsed map[string]any
		if strings.Contains(resp.Header.Get("Content-Type"), "application/json") {
			if err := json.Unmarshal(body, &parsed); err != nil {
				t.Fatalf("decode %s %d: %v", path, resp.StatusCode, err)
			}
		}
		return resp.StatusCode, parsed, resp.Header
	}
	listBody := `{"jsonrpc":"2.0","id":7,"method":"tools/list","params":{}}`
	if status, _, _ := request("/mcp/stateless", "POST", listBody, false); status != http.StatusUnauthorized {
		t.Fatalf("stateless endpoint must reject anonymous requests, got %d", status)
	}
	if status, _, _ := request("/mcp/stateless", "GET", "", true); status != http.StatusMethodNotAllowed {
		t.Fatalf("stateless endpoint should not open a hanging SSE stream, got %d", status)
	}
	status, parsed, headers := request("/mcp/stateless", "POST", listBody, true)
	if status != http.StatusOK {
		t.Fatalf("stateless list status %d: %v", status, parsed)
	}
	if headers.Get("Mcp-Session-Id") != "" {
		t.Fatalf("stateless endpoint unexpectedly returned a session ID")
	}
	toolsResult, ok := parsed["result"].(map[string]any)
	if !ok {
		t.Fatalf("stateless list result missing: %v", parsed)
	}
	list, ok := toolsResult["tools"].([]any)
	if !ok {
		t.Fatalf("stateless tools/list carried no tools array: %v", toolsResult)
	}
	// The v2 surface is a fixed name set, so the assertion is a set comparison
	// rather than a count that silently tolerates a renamed tool.
	names := make([]string, 0, len(list))
	for _, item := range list {
		if tool, ok := item.(map[string]any); ok {
			if name, ok := tool["name"].(string); ok {
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	if want := mergedToolNames(); strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("advertised tool set = %v, want %v", names, want)
	}
	catalog := make(map[string]map[string]any)
	for _, item := range list {
		if tool, ok := item.(map[string]any); ok {
			if name, ok := tool["name"].(string); ok {
				catalog[name] = tool
			}
		}
	}
	assertToolMetaKeys(t, catalog)
	// A second request without an initialization handshake or session header
	// must remain functional, unlike the original stateful endpoint.
	second, _, _ := request("/mcp/stateless", "POST", listBody, true)
	if second != http.StatusOK {
		t.Fatalf("stateless follow-up without session failed: %d", second)
	}
	status, parsed, _ = request("/mcp", "POST", listBody, true)
	if status != http.StatusOK {
		t.Fatalf("existing stateful protocol returned unexpected HTTP status %d", status)
	}
	if parsed["error"] == nil {
		t.Fatalf("stateful endpoint unexpectedly accepted tools/list before initialization")
	}
	call := func(tool, args string) map[string]any {
		t.Helper()
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool, args)
		status, parsed, _ := request("/mcp/stateless", "POST", body, true)
		result, ok := parsed["result"].(map[string]any)
		if status != 200 || !ok || result["isError"] == true {
			t.Fatalf("%s failed: %d %v", tool, status, parsed)
		}
		return result
	}
	written, _ := json.Marshal(call("edit_file", `{"mode":"write","path":"stateless.txt","content":"stateless-ok\n"}`))
	if !strings.Contains(string(written), "written") {
		t.Fatalf("stateless edit_file did not confirm write: %s", written)
	}
	readBack, _ := json.Marshal(call("read_file", `{"path":"stateless.txt"}`))
	if !strings.Contains(string(readBack), "stateless-ok") {
		t.Fatalf("stateless read_file did not return written file: %s", readBack)
	}
	identity, _ := json.Marshal(call("brief", `{"sections":"identity"}`))
	if !strings.Contains(string(identity), "Agent Operating Guide") && !strings.Contains(string(identity), "Work method") {
		t.Fatalf("stateless brief(sections=identity) missing identity text: %s", identity)
	}
}
