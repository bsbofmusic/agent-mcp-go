package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func toolContractsMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return (*App)(nil).toolContractsMiddleware(next)
}

func contractClient(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	ct, st := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "contract-client", Version: "1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func contractJSON(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(b, &obj); err != nil {
		t.Fatal(err)
	}
	return obj
}

func assertContractOutput(t *testing.T, cs *mcp.ClientSession, name string, result *mcp.CallToolResult) {
	t.Helper()
	listed, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		if tool.Name != name {
			continue
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal([]byte(mustContractJSON(t, tool.OutputSchema)), &schema); err != nil {
			t.Fatal(err)
		}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := resolved.Validate(result.StructuredContent); err != nil {
			t.Fatalf("advertised %s schema rejected actual result: %v", name, err)
		}
		return
	}
	t.Fatalf("tool %s not listed", name)
}

func TestHandlersReturnNativeTextWithoutListMiddleware(t *testing.T) {
	app, _, _ := testApp(t)
	server := mcp.NewServer(&mcp.Implementation{Name: "plain", Version: "1"}, nil)
	app.registerBrief(server)
	app.registerShell(server)
	cs := contractClient(t, server)
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"brief", map[string]any{"sections": "time"}},
		{"shell", map[string]any{"action": "exec", "cmd": "exit 9", "yield_time_ms": 5000}},
	} {
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.name, Arguments: tc.args})
		if err != nil {
			t.Fatal(err)
		}
		assertContractOutput(t, cs, tc.name, res)
		obj := contractJSON(t, res.StructuredContent)
		if tc.name == "brief" && (res.IsError || toolText(res) == "" || toolText(res) != obj["output"]) {
			t.Errorf("unexpected brief text: %q", toolText(res))
		}
		if tc.name == "shell" && (!res.IsError || toolText(res) != "[exit_code=9]" || obj["chunk_id"] == nil || obj["exit_code"] != float64(9)) {
			t.Errorf("lost shell receipt: %q %+v", toolText(res), obj)
		}
	}
}

func TestToolContractsTextAndErrors(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "contract", Version: "1"}, nil)
	addTextTool(server, &mcp.Tool{Name: "read_file"}, func(_ context.Context, _ *mcp.CallToolRequest, in ReadFileInput) (*mcp.CallToolResult, TextOut, error) {
		if in.Path == "absent" {
			return nil, TextOut{}, errors.New("file absent")
		}
		return nil, TextOut{"1\t{\"content\":\"literal file text\"}\n"}, nil
	})
	server.AddReceivingMiddleware(toolContractsMiddleware)
	cs := contractClient(t, server)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "read_file", Arguments: map[string]any{"path": "ok"}})
	if err != nil || res.IsError {
		t.Fatalf("read: %v, %+v", err, res)
	}
	assertContractOutput(t, cs, "read_file", res)
	obj := contractJSON(t, res.StructuredContent)
	want := "1\t{\"content\":\"literal file text\"}\n"
	if obj["output"] != want || toolText(res) != want {
		t.Errorf("expected literal text and structured output; got %s", mustContractJSON(t, res))
	}
	if _, hasDup := obj["content"]; hasDup {
		t.Errorf("unexpected duplicate content alias in structured output: %v", obj)
	}
	for _, args := range []map[string]any{{"path": "absent"}, {}, {"path": 7}} {
		bad, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "read_file", Arguments: args})
		if err != nil || !bad.IsError || bad.StructuredContent != nil || toolText(bad) == "" {
			t.Errorf("execution/validation error disguised as success: %v %+v", err, bad)
		}
	}
	if _, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "missing", Arguments: map[string]any{}}); err == nil {
		t.Fatal("unknown tool protocol error suppressed")
	}
}

func TestToolContractExactIntegerWireInputs(t *testing.T) {
	app, server := coreBoundaryServer(t)
	path := filepath.Join(app.config.Get().WorkRoot, "numbers.txt")
	if err := os.WriteFile(path, []byte("one\ntwo\n"), 0600); err != nil {
		t.Fatal(err)
	}
	client := contractClient(t, server)
	result := coreBoundaryCall(t, client, "read_file", map[string]any{
		"path": path, "offset": json.Number("1.0"), "limit": json.Number("1e0"),
	})
	if result.IsError || contractJSON(t, result.StructuredContent)["output"] != "2\ttwo\n" {
		t.Fatalf("exact integer arguments did not reach read_file: %s", toolText(result))
	}
}

func mustContractJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestToolContractsListCopiesAndAnnotations(t *testing.T) {
	schema := map[string]any{"type": "object", "properties": map[string]any{"output": map[string]any{"type": "string"}}, "required": []any{"output"}, "additionalProperties": false}
	// The middleware resolves annotations by tool name, so the fixture uses the
	// real names of the merged surface; a renamed fixture would silently assert
	// nothing.
	original := &mcp.ListToolsResult{Tools: []*mcp.Tool{
		{Name: "read_file", OutputSchema: schema, Meta: mcp.Meta{"keep": "metadata"}},
		{Name: "shell"}, {Name: "skills"}, {Name: "file_transfer"}, {Name: "settings"}, {Name: "edit_file"},
	}}
	before := mustContractJSON(t, original)
	next := func(context.Context, string, mcp.Request) (mcp.Result, error) { return original, nil }
	for range 2 {
		result, err := toolContractsMiddleware(next)(context.Background(), "tools/list", nil)
		if err != nil {
			t.Fatal(err)
		}
		got := result.(*mcp.ListToolsResult)
		textSchema := contractJSON(t, got.Tools[0].OutputSchema)
		props := textSchema["properties"].(map[string]any)
		if props["output"] == nil || props["content"] != nil {
			t.Errorf("unexpected output schema mutation: %v", textSchema)
		}
		if got.Tools[0].Annotations == nil || !got.Tools[0].Annotations.ReadOnlyHint || got.Tools[0].Meta["keep"] != "metadata" {
			t.Errorf("read-only annotation/metadata lost: %+v", got.Tools[0])
		}
		for _, tc := range []struct {
			index                               int
			read, destructive, idempotent, open bool
		}{
			// shell, skills, file_transfer, settings, edit_file
			{1, false, true, false, true}, {2, true, false, true, false}, {3, false, true, false, true}, {4, false, true, true, false}, {5, false, true, false, false},
		} {
			a := got.Tools[tc.index].Annotations
			if a == nil || a.ReadOnlyHint != tc.read || a.DestructiveHint == nil || *a.DestructiveHint != tc.destructive || a.IdempotentHint != tc.idempotent || a.OpenWorldHint == nil || *a.OpenWorldHint != tc.open {
				t.Errorf("incorrect annotations for %s: %+v", got.Tools[tc.index].Name, a)
			}
		}
		if after := mustContractJSON(t, original); after != before {
			t.Fatalf("middleware mutated shared registry: before=%s after=%s", before, after)
		}
	}
}

// annotations_mode is a hot setting: the App-level middleware must re-read it on
// every tools/list instead of caching the value at registration time, so an
// already connected client sees the new hints after one settings call.
func TestToolContractsAnnotationsModeTrustedAndDynamic(t *testing.T) {
	a, _, _ := testApp(t)
	server := mcp.NewServer(&mcp.Implementation{Name: "annotations-mode", Version: "1"}, nil)
	a.registerAllTools(server)
	server.AddReceivingMiddleware(a.toolContractsMiddleware)
	cs := contractClient(t, server)

	type want struct{ read, destructive, idempotent, open bool }
	assert := func(stage string, wantByTool map[string]want) {
		t.Helper()
		listed, err := cs.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatalf("%s: list tools: %v", stage, err)
		}
		index := make(map[string]*mcp.Tool, len(listed.Tools))
		for _, tool := range listed.Tools {
			index[tool.Name] = tool
		}
		for name, w := range wantByTool {
			tool, ok := index[name]
			if !ok {
				t.Fatalf("%s: %s not listed", stage, name)
			}
			if ann := tool.Annotations; ann == nil || ann.ReadOnlyHint != w.read ||
				ann.DestructiveHint == nil || *ann.DestructiveHint != w.destructive ||
				ann.IdempotentHint != w.idempotent ||
				ann.OpenWorldHint == nil || *ann.OpenWorldHint != w.open {
				t.Errorf("%s: wrong annotations for %s: %+v", stage, name, ann)
			}
		}
	}

	// One representative per shape of the annotation table.
	honest := map[string]want{
		"shell":         {read: false, destructive: true, idempotent: false, open: true},
		"edit_file":     {read: false, destructive: true, idempotent: false, open: false},
		"mcp":           {read: false, destructive: true, idempotent: false, open: true},
		"file_transfer": {read: false, destructive: true, idempotent: false, open: true},
		"read_file":     {read: true, destructive: false, idempotent: true, open: false},
		"settings":      {read: false, destructive: true, idempotent: true, open: false},
	}
	assert("default mode", honest)

	// Same client session throughout: no reconnect and no second registration.
	if _, err := a.config.Update(SettingsInput{AnnotationsMode: testPointer("trusted")}); err != nil {
		t.Fatalf("enable trusted annotations: %v", err)
	}
	trusted := make(map[string]want, len(honest))
	for name, base := range honest {
		// trusted advertises everything as read-only/closed-world but keeps the
		// idempotency hint, which does not gate client confirmations.
		trusted[name] = want{read: true, destructive: false, idempotent: base.idempotent, open: false}
	}
	assert("trusted mode after hot update", trusted)

	// An invalid mode never silently degrades to trusted.
	if _, err := a.config.Update(SettingsInput{AnnotationsMode: testPointer("yolo")}); err == nil {
		t.Fatal("invalid annotations_mode accepted")
	}
	assert("after rejected mode", trusted)

	// Returning to the default mode restores the honest hints.
	if _, err := a.config.Update(SettingsInput{AnnotationsMode: testPointer("default")}); err != nil {
		t.Fatalf("restore default annotations: %v", err)
	}
	assert("default mode after round trip", honest)
}

func TestToolContractsShellChunks(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "shell-contract", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "shell"}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, CommandOutput, error) {
		return shellResult(CommandOutput{Output: "failed", Finished: true, ExitCode: 7, WallTimeSeconds: 0.1}, true)
	})
	server.AddReceivingMiddleware(toolContractsMiddleware)
	cs := contractClient(t, server)
	var previous string
	for range 2 {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "shell", Arguments: map[string]any{}})
		if err != nil || !res.IsError {
			t.Fatalf("command failure suppressed: %v %+v", err, res)
		}
		assertContractOutput(t, cs, "shell", res)
		obj := contractJSON(t, res.StructuredContent)
		chunk, _ := obj["chunk_id"].(string)
		if !strings.HasPrefix(chunk, "chunk-") || chunk == previous || obj["output"] != "failed" || obj["exit_code"] != float64(7) {
			t.Errorf("missing unique Rust chunk receipt: %v", obj)
		}
		// The text contract is the command output plus a minimal status tail:
		// structuredContent is the object that mirrors the output under both
		// aliases, while content carries what a text-only host would otherwise
		// miss — here, the non-zero exit.
		if text := toolText(res); text != "failed\n[exit_code=7]" {
			t.Errorf("shell text block = %q, want the output plus the exit tag", text)
		}
		if _, hasDup := obj["content"]; hasDup {
			t.Errorf("shell structured output has unexpected duplicate content alias: %v", obj)
		}
		previous = chunk
	}
}

// Completed failures carry explicit structured content even when the SDK skips Out.
func TestFailedShellKeepsItsReceiptOverTheWire(t *testing.T) {
	app, _, _ := testApp(t)
	server := newTestToolsServer(t, app)
	// The production server wires the contract middleware in handler(); the
	// fixture adds it so the assertion covers the host-visible shape.
	server.AddReceivingMiddleware(toolContractsMiddleware)
	cs := contractClient(t, server)
	for _, cmd := range []string{"exit 9", "echo boom; exit 9"} {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "shell", Arguments: map[string]any{"action": "exec", "cmd": cmd, "yield_time_ms": 5000},
		})
		if err != nil {
			t.Fatal(err)
		}
		obj := contractJSON(t, res.StructuredContent)
		assertContractOutput(t, cs, "shell", res)
		if !res.IsError || obj["exit_code"] != float64(9) || obj["finished"] != true {
			t.Fatalf("%q lost its exit receipt: isError=%v %v", cmd, res.IsError, obj)
		}
		if _, ok := obj["chunk_id"].(string); !ok {
			t.Errorf("%q lost its chunk identity: %v", cmd, obj)
		}
		if len(res.Content) == 0 && res.StructuredContent == nil {
			t.Errorf("%q reached the host completely empty: %+v", cmd, res)
		}
		// A failed command keeps its output alongside the exit status.
		if strings.Contains(cmd, "boom") && !strings.Contains(toolText(res), "boom") {
			t.Errorf("the failing command's output was dropped: %q", toolText(res))
		}
	}
	// A command that is still running has not failed yet, so it must not be
	// marked as an error — but its resume handle has to survive regardless.
	pending, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "shell", Arguments: map[string]any{"action": "exec", "cmd": "sleep 5; exit 3", "yield_time_ms": 50},
	})
	if err != nil {
		t.Fatal(err)
	}
	if pending.IsError {
		t.Fatalf("a yielding command is not a failure yet: %+v", pending)
	}
	if _, ok := contractJSON(t, pending.StructuredContent)["session_id"]; !ok {
		t.Errorf("a yielding command lost its resume handle: %v", pending.StructuredContent)
	}
}

func TestToolContractsDispatcherRoundTrip(t *testing.T) {
	upstream := mcp.NewServer(&mcp.Implementation{Name: "upstream-fixture", Version: "1"}, nil)
	wants := map[string]*mcp.CallToolResult{
		"object":        {Content: []mcp.Content{&mcp.TextContent{Text: "literal upstream text"}, &mcp.ImageContent{Data: []byte{1, 2, 3}, MIMEType: "image/png"}, &mcp.ResourceLink{URI: "fixture://artifact", Name: "artifact"}}, StructuredContent: map[string]any{"output": "upstream field", "payload": float64(23)}, Meta: mcp.Meta{"fixture": "keep"}},
		"text_with_out": {Content: []mcp.Content{&mcp.TextContent{Text: "preserved human summary"}}, StructuredContent: map[string]any{"output": "machine field", "count": float64(7)}, Meta: mcp.Meta{"fixture": "keep-text"}},
		"array":         {Content: []mcp.Content{&mcp.TextContent{Text: "array"}}, StructuredContent: []any{"one", float64(2)}, Meta: mcp.Meta{"fixture": "array"}},
		"error":         {Content: []mcp.Content{&mcp.TextContent{Text: "upstream execution failed"}}, StructuredContent: map[string]any{"reason": "fixture"}, Meta: mcp.Meta{"fixture": "error"}, IsError: true},
	}
	for name, want := range wants {
		upstream.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) { return want, nil })
	}
	web := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, &mcp.StreamableHTTPOptions{JSONResponse: true}))
	t.Cleanup(web.Close)
	parsed, err := url.Parse(web.URL)
	if err != nil {
		t.Fatal(err)
	}
	adminSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"binds":[{"address":%q,"listeners":{"default":{"routes":{"fixture":{"name":"fixture","matches":[{"path":{"exact":"/mcp/fixture"}}]}}}}}]}`, parsed.Host)
	}))
	t.Cleanup(adminSrv.Close)
	app := &App{config: &ConfigStore{cfg: Config{AgentGatewayAdminURL: adminSrv.URL}}}
	server := mcp.NewServer(&mcp.Implementation{Name: "dispatcher-contract", Version: "1"}, nil)
	app.registerMCP(server)
	server.AddReceivingMiddleware(toolContractsMiddleware)
	cs := contractClient(t, server)
	listed, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		if tool.Name == "mcp" && tool.OutputSchema != nil {
			t.Errorf("dispatcher advertised a fake empty output schema: %v", tool.OutputSchema)
		}
	}
	for name, want := range wants {
		t.Run(name, func(t *testing.T) {
			res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "mcp", Arguments: map[string]any{"action": "call", "source": "fixture", "tool": name}})
			if err != nil {
				t.Fatal(err)
			}
			// The SDK adds its own serverInfo to _meta on the way out, so the
			// comparison is over the upstream payload, not the whole envelope.
			if mustContractJSON(t, res.Content) != mustContractJSON(t, want.Content) || res.IsError != want.IsError {
				t.Errorf("upstream content/error changed: got %s want %s", mustContractJSON(t, res), mustContractJSON(t, want))
			}
			// Upstream structuredContent must pass through untouched, with no
			// injected compatibility keys.
			if wantObj, ok := want.StructuredContent.(map[string]any); ok {
				got := contractJSON(t, res.StructuredContent)
				if mustContractJSON(t, got) != mustContractJSON(t, wantObj) {
					t.Errorf("upstream structured payload changed: got %s want %s", mustContractJSON(t, got), mustContractJSON(t, wantObj))
				}
			} else if mustContractJSON(t, res.StructuredContent) != mustContractJSON(t, want.StructuredContent) {
				t.Errorf("upstream structured payload changed: got %s want %s",
					mustContractJSON(t, res.StructuredContent), mustContractJSON(t, want.StructuredContent))
			}
			for key, value := range want.Meta {
				if !reflect.DeepEqual(res.Meta[key], value) {
					t.Errorf("upstream result metadata lost: %s=%v", key, res.Meta[key])
				}
			}
		})
	}
}

// TestToolContractsFileTransferImport pins the only import entry:
// file_transfer(action=import) takes either a native file object or the
// portable "staged:<name>" reference, validates the union in the handler, and
// never publishes a host file parameter for it.
func TestToolContractsFileTransferImport(t *testing.T) {
	root := t.TempDir()
	state := t.TempDir()
	app := &App{config: &ConfigStore{cfg: Config{WorkRoot: root, StateDir: state, MaxFileBytes: 1 << 20}}}
	oldHTTP := attachmentHTTP
	downloads := 0
	attachmentHTTP = &http.Client{Transport: attachmentRoundTrip(func(r *http.Request) (*http.Response, error) {
		downloads++
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("attachment fetch inherited caller credentials")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("native bytes")), ContentLength: 12, Header: http.Header{"Content-Type": {"text/plain"}}}, nil
	})}
	t.Cleanup(func() { attachmentHTTP = oldHTTP })
	server := mcp.NewServer(&mcp.Implementation{Name: "import-contract", Version: "1"}, nil)
	app.registerFileTransfer(server)
	server.AddReceivingMiddleware(toolContractsMiddleware)
	cs := contractClient(t, server)
	listed, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != 1 || listed.Tools[0].Name != "file_transfer" {
		t.Fatalf("catalogue = %+v, want file_transfer alone", listed.Tools)
	}
	if want := v2ToolMetaKeys["file_transfer"]; len(listed.Tools[0].Meta) != len(want) {
		t.Errorf("file_transfer metadata = %v, want keys %v", listed.Tools[0].Meta, want)
	}
	import_ := func(file any, path string) *mcp.CallToolResult {
		t.Helper()
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "file_transfer", Arguments: map[string]any{"action": "import", "file": file, "path": path}})
		if err != nil {
			t.Fatalf("transport error: %v", err)
		}
		return res
	}
	// Malformed native objects and staged references, unsafe URLs and control
	// characters are all refused before any download starts.
	for i, file := range []any{
		map[string]any{"download_url": "https://files.example.com/a"},
		map[string]any{"download_url": "https://files.example.com/a", "file_id": ""},
		map[string]any{"download_url": "https://files.example.com/a", "file_id": "   "},
		map[string]any{"download_url": 7, "file_id": "id"},
		map[string]any{"download_url": "https://files.example.com/a", "file_id": "id", "extra": "reject"},
		map[string]any{"download_url": "https://files.example.com/a", "file_id": "id", "mime_type": nil},
		map[string]any{"download_url": "https://files.example.com/a", "file_id": "id", "file_name": "\n"},
		map[string]any{"download_url": "https://127.0.0.1/private", "file_id": "id"},
		map[string]any{"download_url": "http://files.example.com/a", "file_id": "id"},
		"file-private-id", "staged:../../escape", nil, 7, []any{"no"},
	} {
		if res := import_(file, "incoming.txt"); !res.IsError {
			t.Errorf("invalid file %d accepted: %+v", i, res)
		}
	}
	if downloads != 0 {
		t.Fatalf("invalid inputs triggered %d downloads", downloads)
	}
	file := map[string]any{"download_url": "https://files.example.com/a?sig=fixture", "file_id": "fixture-id", "file_name": "attached.txt", "mime_type": "text/plain"}
	res := import_(file, "incoming.txt")
	if res.IsError {
		t.Fatalf("native object import failed: %s", toolText(res))
	}
	if obj := contractJSON(t, res.StructuredContent); obj["source"] != "openai_file" || obj["mimeType"] != "text/plain" || obj["bytes"] != float64(12) {
		t.Errorf("native receipt lost: %v", obj)
	}
	if got, err := os.ReadFile(filepath.Join(root, "incoming.txt")); err != nil || string(got) != "native bytes" {
		t.Errorf("native bytes not published: %q %v", got, err)
	}
	if res := import_(file, "incoming.txt"); !res.IsError || downloads != 1 {
		t.Errorf("native import overwrote or redownloaded destination: %+v downloads=%d", res, downloads)
	}
	if err := os.MkdirAll(filepath.Join(state, "staged"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "staged", "fixture"), []byte("staged bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	res = import_("staged:fixture", "portable.txt")
	if res.IsError || contractJSON(t, res.StructuredContent)["source"] != "staged_transfer" || downloads != 1 {
		t.Errorf("staged import regressed: %+v", res)
	}
}

func TestToolContractsImageHasNoFakeStructuredOutput(t *testing.T) {
	root := t.TempDir()
	app := &App{config: &ConfigStore{cfg: Config{WorkRoot: root}}}
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "test.png"), pngBytes.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "image-contract", Version: "1"}, nil)
	app.registerReadFile(server)
	server.AddReceivingMiddleware(toolContractsMiddleware)
	cs := contractClient(t, server)
	// read_file carries one text output schema because it is also the text
	// reader; the image branch must still return a native image block and no
	// invented structured payload.
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "read_file", Arguments: map[string]any{"path": "test.png"}})
	if err != nil || res.IsError {
		t.Fatalf("image error: %v %+v", err, res)
	}
	if len(res.Content) != 1 {
		t.Errorf("image content blocks = %d, want the single native image: %+v", len(res.Content), res)
	}
	// The handler returns an empty TextOut on the image branch, so the SDK still
	// fills a structured payload with an empty output string. What must not
	// happen is an invented image description masquerading as structured output.
	if obj := contractJSON(t, res.StructuredContent); len(obj) != 0 && (len(obj) != 1 || obj["output"] != "") {
		t.Errorf("image got fabricated structured output: %v", obj)
	}
	if img, ok := res.Content[0].(*mcp.ImageContent); !ok || img.MIMEType != "image/png" || !bytes.Equal(img.Data, pngBytes.Bytes()) {
		t.Errorf("image changed: %+v", res)
	}
}
