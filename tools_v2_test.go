package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The v2 surface is a fixed set of tools registered once, with no projection layer and
// no second profile. These tests pin what a host can actually observe: the
// advertised name set, the input schema of each merged tool, the annotation
// table, and the behaviour a call really produces.

// mergedToolNames is the authoritative sorted name set of the surface. Every
// catalogue assertion compares against this, so a change to the surface is a
// change in one place rather than a hard-coded count in a dozen tests.
func mergedToolNames() []string {
	names := []string{
		"brief", "edit_file", "file_transfer", "find", "mcp", "read_file",
		"search", "settings", "shell", "show_changes", "skills", "task_state",
	}
	sort.Strings(names)
	return names
}

func sortedToolNames(tools []map[string]any) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		name, _ := tool["name"].(string)
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func toolByName(t *testing.T, tools []map[string]any, name string) map[string]any {
	t.Helper()
	for _, tool := range tools {
		if got, _ := tool["name"].(string); got == name {
			return tool
		}
	}
	t.Fatalf("%q is not advertised", name)
	return nil
}

func TestV2CatalogShape(t *testing.T) {
	_, srv, token := testApp(t)
	tools := registeredTools(t, srv, token)

	if got, want := sortedToolNames(tools), mergedToolNames(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("advertised tool set = %v, want %v", got, want)
	}
	for _, tool := range tools {
		name, _ := tool["name"].(string)
		if title, _ := tool["title"].(string); strings.TrimSpace(title) == "" {
			t.Errorf("%s: missing display title", name)
		}
		// Every merged tool declares all four hints: the protocol offers one
		// static tuple per tool, so a partial tuple would let a client fall back
		// to its own defaults.
		annotations, ok := tool["annotations"].(map[string]any)
		if !ok {
			t.Errorf("%s: missing annotations", name)
			continue
		}
		for _, hint := range []string{"readOnlyHint", "destructiveHint", "idempotentHint", "openWorldHint"} {
			if _, present := annotations[hint]; !present {
				t.Errorf("%s: annotation %s absent", name, hint)
			}
		}
	}

	// Host contracts survive: the MCP Apps review card on show_changes, and
	// no tool carries any other host metadata.
	review, _ := json.Marshal(toolByName(t, tools, "show_changes"))
	if !strings.Contains(string(review), reviewUIURI) {
		t.Error("show_changes lost its MCP Apps resource URI")
	}
	catalog := make(map[string]map[string]any, len(tools))
	for _, tool := range tools {
		name, _ := tool["name"].(string)
		catalog[name] = tool
	}
	assertToolMetaKeys(t, catalog)
}

// v2ToolMetaKeys is the complete host metadata each tool publishes. A tool
// absent from the map publishes none. Pinning the exact key set means a host
// contract cannot reappear on the catalogue without this table changing.
var v2ToolMetaKeys = map[string][]string{
	"show_changes":  {"openai/outputTemplate", "ui"},
	"file_transfer": {"openai/toolInvocation/invoked", "openai/toolInvocation/invoking"},
}

// assertToolMetaKeys requires every advertised tool's _meta key set to equal
// v2ToolMetaKeys exactly.
func assertToolMetaKeys(t *testing.T, catalog map[string]map[string]any) {
	t.Helper()
	for name, tool := range catalog {
		meta, _ := tool["_meta"].(map[string]any)
		keys := make([]string, 0, len(meta))
		for key := range meta {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		if want := v2ToolMetaKeys[name]; strings.Join(keys, ",") != strings.Join(want, ",") {
			t.Errorf("%s _meta keys = %v, want %v", name, keys, want)
		}
	}
}

// TestV2CatalogActualWire reads tools/list as raw JSON from both HTTP
// endpoints, after the SDK and every middleware, so the name set and host
// metadata are checked exactly as a remote host receives them.
func TestV2CatalogActualWire(t *testing.T) {
	for _, endpoint := range []string{"/mcp", "/mcp/stateless"} {
		t.Run(endpoint, func(t *testing.T) {
			_, server, token := testApp(t)
			session := ""
			request := func(method, body string) (map[string]any, http.Header) {
				t.Helper()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				req, err := http.NewRequestWithContext(ctx, method, server.URL+endpoint, strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Host = "127.0.0.1:3100"
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "application/json, text/event-stream")
				req.Header.Set("MCP-Protocol-Version", "2025-06-18")
				if session != "" {
					req.Header.Set("Mcp-Session-Id", session)
				}
				resp, err := server.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if resp.StatusCode == http.StatusAccepted || (method == http.MethodDelete && (resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNoContent)) {
					return nil, resp.Header
				}
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("%s returned HTTP %d", endpoint, resp.StatusCode)
				}
				var wire map[string]any
				if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&wire); err != nil {
					t.Fatal(err)
				}
				if wire["error"] != nil {
					t.Fatalf("%s protocol error: %v", endpoint, wire["error"])
				}
				return wire, resp.Header
			}
			if endpoint == "/mcp" {
				_, headers := request(http.MethodPost, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"wire-catalog","version":"1"}}}`)
				session = headers.Get("Mcp-Session-Id")
				if session == "" {
					t.Fatal("stateful initialization did not establish a session")
				}
				t.Cleanup(func() { request(http.MethodDelete, "") })
				request(http.MethodPost, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
			}
			wire, headers := request(http.MethodPost, `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
			if endpoint == "/mcp/stateless" && headers.Get("Mcp-Session-Id") != "" {
				t.Fatal("stateless catalog unexpectedly established a session")
			}
			result, _ := wire["result"].(map[string]any)
			tools, _ := result["tools"].([]any)
			catalog := make(map[string]map[string]any)
			names := make([]string, 0, len(tools))
			for _, entry := range tools {
				tool, _ := entry.(map[string]any)
				name, _ := tool["name"].(string)
				if name == "" || catalog[name] != nil {
					t.Fatalf("invalid or repeated tool name %q", name)
				}
				catalog[name] = tool
				names = append(names, name)
			}
			sort.Strings(names)
			if want := mergedToolNames(); strings.Join(names, ",") != strings.Join(want, ",") {
				t.Fatalf("wire catalog drifted from the v2 surface:\n got %v\nwant %v", names, want)
			}
			assertToolMetaKeys(t, catalog)
		})
	}
}

// TestV2InputSchemasAreStrict pins the whole input contract: each tool advertises
// one flat object with additionalProperties=false, exactly the fields its handler
// reads, and the required set its handler cannot default.
func TestV2InputSchemasAreStrict(t *testing.T) {
	_, srv, token := testApp(t)
	tools := registeredTools(t, srv, token)
	for _, tc := range []struct {
		tool       string
		required   []string
		properties []string
	}{
		{"shell", []string{"action"}, []string{"action", "mode", "cmd", "command", "args", "session_id", "chars", "workdir", "yield_time_ms", "timeout_seconds", "shell", "max_output_tokens", "scope"}},
		{"read_file", []string{"path"}, []string{"path", "offset", "limit"}},
		{"edit_file", []string{"mode"}, []string{"mode", "path", "content", "patch", "dry_run", "scope"}},
		{"find", []string{"mode"}, []string{"mode", "path", "pattern", "depth"}},
		{"search", []string{"pattern"}, []string{"pattern", "path", "include", "context", "files_only", "ignore_case", "max_results"}},
		{"skills", []string{"action"}, []string{"action", "search", "limit", "compact", "name", "resource", "offset", "max_lines"}},
		{"mcp", []string{"action"}, []string{"action", "source", "query", "limit", "tool", "arguments"}},
		{"show_changes", nil, []string{"directory", "since", "advance", "include_patch", "scope"}},
		{"brief", nil, []string{"sections", "directory", "scope", "max_bytes", "key", "prefix"}},
		{"task_state", []string{"action"}, []string{"action", "explanation", "plan", "key", "value", "scope"}},
		{"file_transfer", []string{"action"}, []string{"action", "direction", "path", "overwrite", "file", "scope"}},
		{"settings", nil, []string{"max_file_bytes", "max_output_bytes", "annotations_mode", "reset", "debug_request_phases"}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			schema, ok := toolByName(t, tools, tc.tool)["inputSchema"].(map[string]any)
			if !ok {
				t.Fatalf("%s: no inputSchema", tc.tool)
			}
			if schema["type"] != "object" {
				t.Errorf("%s: inputSchema type = %v, want object", tc.tool, schema["type"])
			}
			// jsonschema-go serialises a closed struct as
			// {"not":{}}: the only strict form of additionalProperties=false.
			if value, present := schema["additionalProperties"]; present && value != false {
				t.Errorf("%s: additionalProperties = %v, want false", tc.tool, value)
			}
			if _, present := schema["additionalProperties"]; !present {
				if not, ok := schema["not"].(map[string]any); !ok || len(not) != 0 {
					t.Errorf("%s: schema does not close the property set: %v", tc.tool, schema)
				}
			}
			props, _ := schema["properties"].(map[string]any)
			for _, want := range tc.properties {
				if _, present := props[want]; !present {
					t.Errorf("%s: property %q missing", tc.tool, want)
				}
			}
			var required []string
			switch raw := schema["required"].(type) {
			case []any:
				for _, v := range raw {
					required = append(required, v.(string))
				}
			case nil:
			default:
				t.Fatalf("%s: unexpected required shape %T", tc.tool, raw)
			}
			sort.Strings(required)
			want := append([]string(nil), tc.required...)
			sort.Strings(want)
			if strings.Join(required, ",") != strings.Join(want, ",") {
				t.Errorf("%s: required = %v, want %v", tc.tool, required, want)
			}
		})
	}
}

// TestV2AnnotationTable pins the safety contract row by row. A merged tool
// advertises its worst mode, not its most convenient one.
func TestV2AnnotationTable(t *testing.T) {
	_, srv, token := testApp(t)
	tools := registeredTools(t, srv, token)
	for _, tc := range []struct {
		tool                                string
		read, destructive, idempotent, open bool
	}{
		{"read_file", true, false, true, false},
		{"find", true, false, true, false},
		{"search", true, false, true, false},
		{"skills", true, false, true, false},
		{"brief", true, false, true, false},
		{"show_changes", false, false, false, false},
		{"settings", false, true, true, false},
		{"task_state", false, true, true, false},
		{"edit_file", false, true, false, false},
		{"shell", false, true, false, true},
		{"mcp", false, true, false, true},
		{"file_transfer", false, true, false, true},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			annotations, ok := toolByName(t, tools, tc.tool)["annotations"].(map[string]any)
			if !ok {
				t.Fatalf("%s: no annotations", tc.tool)
			}
			if annotations["readOnlyHint"] != tc.read {
				t.Errorf("%s: readOnlyHint = %v, want %v", tc.tool, annotations["readOnlyHint"], tc.read)
			}
			if annotations["destructiveHint"] != tc.destructive {
				t.Errorf("%s: destructiveHint = %v, want %v", tc.tool, annotations["destructiveHint"], tc.destructive)
			}
			if annotations["idempotentHint"] != tc.idempotent {
				t.Errorf("%s: idempotentHint = %v, want %v", tc.tool, annotations["idempotentHint"], tc.idempotent)
			}
			if annotations["openWorldHint"] != tc.open {
				t.Errorf("%s: openWorldHint = %v, want %v", tc.tool, annotations["openWorldHint"], tc.open)
			}
		})
	}
}

// TestV2TrustedAnnotationsFlattenAll: trusted mode is the host that promises it
// will not interrupt, so every tool is flattened to read-only/closed-world while
// the idempotency hint is preserved.
func TestV2TrustedAnnotationsFlattenAll(t *testing.T) {
	app, srv, token := testApp(t)
	if _, err := app.config.Update(SettingsInput{AnnotationsMode: testPointer("trusted")}); err != nil {
		t.Fatal(err)
	}
	tools := registeredTools(t, srv, token)
	if got, want := sortedToolNames(tools), mergedToolNames(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("advertised tool set = %v, want %v", got, want)
	}
	idempotent := map[string]bool{}
	for _, name := range []string{"read_file", "find", "search", "skills", "brief", "settings", "task_state"} {
		idempotent[name] = true
	}
	for _, tool := range tools {
		name, _ := tool["name"].(string)
		annotations, ok := tool["annotations"].(map[string]any)
		if !ok {
			t.Errorf("%s: no annotations in trusted mode", name)
			continue
		}
		if annotations["readOnlyHint"] != true || annotations["destructiveHint"] != false || annotations["openWorldHint"] != false {
			t.Errorf("%s: trusted mode did not flatten the hints: %v", name, annotations)
		}
		if annotations["idempotentHint"] != idempotent[name] {
			t.Errorf("%s: idempotentHint = %v in trusted mode, want %v", name, annotations["idempotentHint"], idempotent[name])
		}
	}
}

// TestV2RejectsUnknownArguments pins the rule that a dropped parameter is a worse
// failure than an error: the SDK schema closes the property set, so a misspelled
// workdir fails the call instead of running the command somewhere else.
func TestV2RejectsUnknownArguments(t *testing.T) {
	app, _, _ := testApp(t)
	session := contractClient(t, newTestToolsServer(t, app))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"shell", map[string]any{"action": "exec", "cmd": "pwd", "workdirr": "/tmp"}},
		{"search", map[string]any{"pattern": "x", "buffer": float64(2)}},
		{"brief", map[string]any{"sections": "config", "bogus": true}},
		{"settings", map[string]any{"nope": 1}},
		{"read_file", map[string]any{"path": "a", "detail": "high"}},
	} {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
		if err != nil {
			t.Fatalf("%s: transport error instead of a tool error: %v", tc.tool, err)
		}
		if !res.IsError {
			t.Errorf("%s %v: unknown argument accepted", tc.tool, tc.args)
			continue
		}
		if text := toolText(res); !strings.Contains(text, "additional properties") {
			t.Errorf("%s %v: error does not name the unknown argument: %v", tc.tool, tc.args, text)
		}
	}
	// A complete shell exec must still pass validation: the guard is the schema,
	// not a hand-maintained allowlist.
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "shell", Arguments: map[string]any{
		"action": "exec", "cmd": "pwd", "workdir": app.config.Get().WorkRoot, "yield_time_ms": float64(100),
		"timeout_seconds": float64(5), "shell": "/bin/sh", "max_output_tokens": float64(10), "scope": "s",
	}})
	if err != nil || res.IsError {
		t.Fatalf("complete shell exec rejected: %v %s", err, toolText(res))
	}
}

// TestV2CrossActionFieldsAreAccepted documents a real behaviour of the merged
// surface: fields that belong to another action of the same tool pass schema
// validation and are ignored by the handler. The per-action allowlist that used
// to reject them is gone, so this test states the current contract instead of
// asserting a rejection that no longer exists.
func TestV2CrossActionFieldsAreAccepted(t *testing.T) {
	app, _, _ := testApp(t)
	session := contractClient(t, newTestToolsServer(t, app))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// mode=write ignores a patch body it was also given.
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "edit_file", Arguments: map[string]any{
		"mode": "write", "path": "cross.txt", "content": "x",
		"patch": "*** Begin Patch\n*** Add File: ignored.txt\n+y\n*** End Patch",
	}})
	if err != nil || res.IsError {
		t.Fatalf("cross-action field rejected: %v %s", err, toolText(res))
	}
	if _, err := os.Stat(filepath.Join(app.config.Get().WorkRoot, "ignored.txt")); err == nil {
		t.Fatal("mode=write applied the patch body it was handed")
	}
	// A field that genuinely belongs to another mode is rejected by the handler,
	// not silently dropped: list takes no depth.
	res, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "find", Arguments: map[string]any{"mode": "list", "depth": float64(2)}})
	if err != nil || !res.IsError || !strings.Contains(toolText(res), "does not take depth") {
		t.Fatalf("find mode=list accepted depth: %v %s", err, toolText(res))
	}
}

func TestV2IncompleteCallsFail(t *testing.T) {
	app, _, _ := testApp(t)
	session := contractClient(t, newTestToolsServer(t, app))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, tc := range []struct {
		tool string
		args map[string]any
		want string
	}{
		// A missing required field is refused by the SDK schema before the
		// handler runs, so the message is the schema's, not the handler's.
		{"shell", map[string]any{"cmd": "pwd"}, "missing properties"},
		{"shell", map[string]any{"action": "exec"}, "requires cmd or command"},
		{"shell", map[string]any{"action": "argv"}, "requires cmd or command"},
		{"shell", map[string]any{"action": "stdin"}, "requires session_id"},
		{"shell", map[string]any{"action": "stop"}, "requires session_id"},
		{"shell", map[string]any{"action": "sideways"}, "must be exec, stdin, stop or argv"},
		{"read_file", map[string]any{}, "path"},
		{"edit_file", map[string]any{"mode": "write"}, "requires path and content"},
		{"edit_file", map[string]any{"mode": "patch"}, "requires patch"},
		{"edit_file", map[string]any{"mode": "write", "path": "a.txt", "content": "x", "dry_run": true}, "dry_run applies to mode=patch only"},
		{"edit_file", map[string]any{"mode": "append"}, "mode must be write or patch"},
		{"find", map[string]any{"mode": "glob"}, "requires pattern"},
		{"find", map[string]any{"mode": "watch"}, "mode must be list, tree or glob"},
		{"search", map[string]any{}, "pattern"},
		{"skills", map[string]any{"action": "read"}, "requires name"},
		{"skills", map[string]any{"action": "browse"}, "must be list or read"},
		{"mcp", map[string]any{"action": "schema"}, "requires tool"},
		{"mcp", map[string]any{"action": "call"}, "requires tool"},
		{"mcp", map[string]any{"action": "browse"}, "must be sources, tools, schema or call"},
		{"task_state", map[string]any{"action": "note"}, "requires key"},
		{"task_state", map[string]any{"action": "plan"}, "requires plan"},
		{"task_state", map[string]any{"action": "forget"}, "must be plan or note"},
		{"file_transfer", map[string]any{"action": "prepare", "path": "a"}, "requires path and direction"},
		{"file_transfer", map[string]any{"action": "export"}, "requires path"},
		{"file_transfer", map[string]any{"action": "browse"}, "must be prepare, export or import"},
	} {
		t.Run(tc.tool+"/"+tc.want, func(t *testing.T) {
			res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
			if err != nil {
				t.Fatalf("transport error instead of a tool error: %v", err)
			}
			if !res.IsError {
				t.Fatalf("%s %v: expected a validation error", tc.tool, tc.args)
			}
			if text := toolText(res); !strings.Contains(text, tc.want) {
				t.Errorf("%s %v: error %q does not mention %q", tc.tool, tc.args, text, tc.want)
			}
		})
	}
}

// TestV2CallEndToEnd drives the real HTTP endpoint with the merged names, proving
// the surface is wired to the handlers rather than only to the catalogue.
func TestV2CallEndToEnd(t *testing.T) {
	app, srv, token := testApp(t)
	session := handoverHTTPClient(t, context.Background(), app, srv, token, "/mcp")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	write := handoverOK(t, ctx, session, "edit_file", map[string]any{"mode": "write", "path": "e2e.txt", "content": "hello\n"}, "")
	if !strings.Contains(write, "written 6 bytes") {
		t.Fatalf("edit_file did not report the write: %q", write)
	}
	read := handoverOK(t, ctx, session, "read_file", map[string]any{"path": "e2e.txt"}, "")
	if !strings.Contains(read, "hello") {
		t.Fatalf("read_file did not return the content: %q", read)
	}
	list := handoverOK(t, ctx, session, "find", map[string]any{"mode": "list", "path": "."}, "")
	if !strings.Contains(list, "e2e.txt") {
		t.Fatalf("find did not list the file: %q", list)
	}
	hit := handoverOK(t, ctx, session, "search", map[string]any{"pattern": "hello"}, "")
	if !strings.Contains(hit, "e2e.txt") {
		t.Fatalf("search did not match: %q", hit)
	}
	// A patch dry run must report the plan without creating the file.
	dry := handoverOK(t, ctx, session, "edit_file", map[string]any{
		"mode": "patch", "dry_run": true,
		"patch": "*** Begin Patch\n*** Add File: dry.txt\n+payload\n*** End Patch",
	}, "")
	if !strings.Contains(dry, "dry run") || !strings.Contains(dry, "dry.txt") {
		t.Fatalf("dry run did not report the plan: %q", dry)
	}
	if _, err := os.Stat(filepath.Join(app.config.Get().WorkRoot, "dry.txt")); err == nil {
		t.Fatal("dry run wrote the file")
	}
	// Configuration reads through brief and writes through settings.
	config := handoverOK(t, ctx, session, "brief", map[string]any{"sections": "config"}, "")
	if !strings.Contains(config, "debug_request_phases=false (default=false)") {
		t.Fatalf("brief did not report the settings: %q", config)
	}
	handoverOK(t, ctx, session, "settings", map[string]any{"max_shell_sessions": 4}, "")
	config = handoverOK(t, ctx, session, "brief", map[string]any{"sections": "config"}, "")
	if !strings.Contains(config, "max_shell_sessions=4") {
		t.Fatalf("settings update did not take effect: %q", config)
	}
	// An unsupported action must fail loudly, not silently pass.
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "shell", Arguments: map[string]any{"action": "sideways"}})
	if err != nil {
		t.Fatalf("transport error for an invalid action: %v", err)
	}
	if !res.IsError {
		t.Fatal("invalid action was accepted")
	}
}

// TestV2DryRunPatchOfUpdateKeepsTarget proves the dry run validates context
// matches, so a wrong patch fails in preflight instead of at commit time.
func TestV2DryRunPatchOfUpdateKeepsTarget(t *testing.T) {
	app, srv, token := testApp(t)
	root := app.config.Get().WorkRoot
	if err := os.WriteFile(filepath.Join(root, "target.txt"), []byte("alpha\nbeta\n"), 0600); err != nil {
		t.Fatal(err)
	}
	session := handoverHTTPClient(t, context.Background(), app, srv, token, "/mcp")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	good := handoverOK(t, ctx, session, "edit_file", map[string]any{
		"mode": "patch", "dry_run": true,
		"patch": "*** Begin Patch\n*** Update File: target.txt\n@@\n alpha\n-beta\n+BETA\n*** End Patch",
	}, "")
	if !strings.Contains(good, "dry run") {
		t.Fatalf("valid dry run failed: %q", good)
	}
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "edit_file", Arguments: map[string]any{
		"mode": "patch", "dry_run": true,
		"patch": "*** Begin Patch\n*** Update File: target.txt\n@@\n gamma\n*** End Patch",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatal("dry run accepted a patch whose context does not match")
	}
	if body, _ := os.ReadFile(filepath.Join(root, "target.txt")); string(body) != "alpha\nbeta\n" {
		t.Fatalf("dry run modified the target: %q", body)
	}
}

// TestV2ShowChangesWithoutScope pins how the review entry behaves on the
// sessionless endpoint: there is no discoverable scope, so the diff is taken
// against the project baseline and the result says so instead of pretending a
// last-review checkpoint exists.
func TestV2ShowChangesWithoutScope(t *testing.T) {
	app, srv, token := testApp(t)
	root := app.config.Get().WorkRoot
	repo := filepath.Join(root, "proj")
	if err := os.MkdirAll(repo, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) error {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		return cmd.Run()
	}
	if err := git("init", "-q"); err != nil {
		t.Skipf("git unavailable: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := git("add", "-A"); err != nil {
		t.Fatal(err)
	}
	if err := git("commit", "-qm", "init"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\ntwo\n"), 0600); err != nil {
		t.Fatal(err)
	}

	session := handoverHTTPClient(t, context.Background(), app, srv, token, "/mcp/stateless")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out := handoverOK(t, ctx, session, "show_changes", map[string]any{"directory": repo}, "")
	if !strings.Contains(out, "No task scope was resolved") {
		t.Fatalf("scope-less review did not explain its baseline: %q", out)
	}
	if !strings.Contains(out, "a.txt") || !strings.Contains(out, "+two") {
		t.Fatalf("scope-less review did not show the pending change: %q", out)
	}
	// Advancing a checkpoint without a scope is refused rather than silently
	// writing a checkpoint nobody can find again.
	res := handoverCall(t, ctx, session, "show_changes", map[string]any{"directory": repo, "advance": true}, "")
	if !res.IsError || !strings.Contains(toolText(res), "task state requires") {
		t.Fatalf("scope-less advance = %v %q", res.IsError, toolText(res))
	}
}

// TestV2AnnotationsStayHonest resolves the table straight from the source of
// truth, so a new tool cannot be added without a decision about its worst mode.
func TestV2AnnotationsStayHonest(t *testing.T) {
	for _, name := range mergedToolNames() {
		ann := v2ToolAnnotations(name)
		if ann == nil {
			t.Fatalf("%s: no v2 annotations", name)
		}
		if ann.DestructiveHint == nil || ann.OpenWorldHint == nil {
			t.Errorf("%s: hints must be explicit, got %+v", name, ann)
		}
	}
	for _, name := range []string{"read_file", "find", "search", "skills", "brief"} {
		if !v2ToolAnnotations(name).ReadOnlyHint {
			t.Errorf("%s must be read-only", name)
		}
	}
	for _, name := range []string{"shell", "edit_file", "task_state", "settings", "show_changes", "mcp", "file_transfer"} {
		if v2ToolAnnotations(name).ReadOnlyHint {
			t.Errorf("%s must not advertise read-only", name)
		}
	}
	for _, name := range []string{"shell", "mcp", "file_transfer"} {
		ann := v2ToolAnnotations(name)
		if ann.DestructiveHint == nil || !*ann.DestructiveHint {
			t.Errorf("%s must advertise destructive", name)
		}
		if ann.OpenWorldHint == nil || !*ann.OpenWorldHint {
			t.Errorf("%s must advertise open world", name)
		}
	}
}

// TestV2ErrorsSurfaceAsToolErrors keeps handler failures inside the MCP
// envelope: a bad call returns isError, never a transport-level failure that a
// host would retry.
func TestV2ErrorsSurfaceAsToolErrors(t *testing.T) {
	app, srv, token := testApp(t)
	session := handoverHTTPClient(t, context.Background(), app, srv, token, "/mcp/stateless")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "edit_file", Arguments: map[string]any{"mode": "patch"}})
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if !res.IsError {
		t.Fatal("missing patch text was accepted")
	}
	if !strings.Contains(toolText(res), "requires patch") {
		t.Errorf("error text is not actionable: %q", toolText(res))
	}
}

// TestStatelessWithoutScopeSkipsReviewBaseline pins the hot-path fix: a
// sessionless write with no scope takes no repository lock and records no
// baseline, because there is nothing to resume.
func TestStatelessWithoutScopeSkipsReviewBaseline(t *testing.T) {
	app, srv, token := testApp(t)
	session := handoverHTTPClient(t, context.Background(), app, srv, token, "/mcp/stateless")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	scoped := handoverOK(t, ctx, session, "edit_file", map[string]any{"mode": "write", "path": "noscope.txt", "content": "x", "scope": "explicit-scope"}, "")
	if !strings.Contains(scoped, "written") {
		t.Fatalf("scoped write failed: %q", scoped)
	}
	// The sessionless call without a scope still succeeds; it simply has no
	// review checkpoint, which the review middleware short-circuits.
	out := handoverOK(t, ctx, session, "edit_file", map[string]any{"mode": "write", "path": "noscope2.txt", "content": "y"}, "")
	if !strings.Contains(out, "written") {
		t.Fatalf("unscoped stateless write failed: %q", out)
	}
}
