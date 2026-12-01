package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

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
		if err := resolved.Validate(contractValidationInstance(t, result.StructuredContent)); err != nil {
			t.Fatalf("advertised %s schema rejected actual result: %v", name, err)
		}
		return
	}
	t.Fatalf("tool %s not listed", name)
}

// contractValidationInstance re-numbers a decoded payload for validation.
//
// go-sdk v1.9.0 decodes wire numbers as json.Number to keep them exact. That is
// the improvement this release wants, but jsonschema treats a json.Number as an
// opaque string, so validating the raw value would report every number as a type
// error. The SDK resolves the same conflict internally before it validates a
// handler's Out; this mirrors it for the value decoded back off the wire.
func contractValidationInstance(t *testing.T, value any) any {
	t.Helper()
	switch v := value.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i
		}
		f, err := v.Float64()
		if err != nil {
			t.Fatalf("number %s is not representable for validation", v)
		}
		return f
	case map[string]any:
		m := make(map[string]any, len(v))
		for k, e := range v {
			m[k] = contractValidationInstance(t, e)
		}
		return m
	case []any:
		s := make([]any, len(v))
		for i, e := range v {
			s[i] = contractValidationInstance(t, e)
		}
		return s
	default:
		return value
	}
}

func TestToolContractsTextAndErrors(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "contract", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "read_file"}, func(_ context.Context, _ *mcp.CallToolRequest, in ReadInput) (*mcp.CallToolResult, TextOut, error) {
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
	if obj["content"] != want || obj["output"] != want || toolText(res) != want {
		t.Errorf("expected literal text with both structured aliases; got %s", mustContractJSON(t, res))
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
		{Name: "shell"}, {Name: "skills"}, {Name: "import_attachment"}, {Name: "show_changes"},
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
		if props["content"] == nil || props["output"] == nil {
			t.Errorf("canonical output schema absent: %v", textSchema)
		}
		if got.Tools[0].Annotations == nil || !got.Tools[0].Annotations.ReadOnlyHint || got.Tools[0].Meta["keep"] != "metadata" {
			t.Errorf("read-only annotation/metadata lost: %+v", got.Tools[0])
		}
		for _, tc := range []struct {
			index                               int
			read, destructive, idempotent, open bool
		}{
			// shell, skills, import_attachment, show_changes
			{1, false, true, false, true}, {2, true, false, true, false}, {3, false, false, false, true}, {4, false, false, false, false},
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

	// One representative per shape of the v2 annotation table.
	honest := map[string]want{
		"shell":             {read: false, destructive: true, idempotent: false, open: true},
		"edit_file":         {read: false, destructive: true, idempotent: false, open: false},
		"mcp":               {read: false, destructive: true, idempotent: false, open: true},
		"file_transfer":     {read: false, destructive: true, idempotent: false, open: true},
		"read_file":         {read: true, destructive: false, idempotent: true, open: false},
		"settings":          {read: false, destructive: true, idempotent: true, open: false},
		"task_state":        {read: false, destructive: true, idempotent: true, open: false},
		"show_changes":      {read: false, destructive: false, idempotent: false, open: false},
		"import_attachment": {read: false, destructive: false, idempotent: false, open: true},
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
	// The chunk receipt is minted per call for the merged shell tool, so the
	// fixture must carry that exact name.
	mcp.AddTool(server, &mcp.Tool{Name: "shell"}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, CommandOutput, error) {
		out := CommandOutput{Output: "failed", Finished: true, ExitCode: 7, WallTimeSeconds: 0.1}
		// Mirrors registerShell: a completed failure keeps its typed receipt
		// even though the SDK no longer attaches Out to an IsError result.
		return restoreErrorOutput(&mcp.CallToolResult{IsError: true}, out), out, nil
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
		// The text contract is the bare command output; structuredContent is
		// the object that mirrors it under both aliases. Comparing the text to
		// the serialized object would pin the old, duplicated contract.
		if text := toolText(res); text != "failed" {
			t.Errorf("shell text block = %q, want the bare output", text)
		}
		if obj["content"] != obj["output"] {
			t.Errorf("shell structured aliases diverged: %v", obj)
		}
		previous = chunk
	}
}

// TestFailedShellKeepsItsReceiptOverTheWire pins the reason restoreErrorOutput
// exists. go-sdk v1.9.0 stopped attaching a handler's typed Out value to an
// IsError result (upstream PR #1397), and no MCPGODEBUG flag reverts it. AMG
// marks a *completed* non-zero exit as an error, so without the restoration a
// failing shell call reaches the host as {isError:true, content:[]}: the exit
// code, the output the operator needs, and the resumable session handle all
// vanish. This test would fail on a plain SDK upgrade.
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
		// The shell text contract is the bare command output, so a silent
		// failure stays silent in content; a failing command that printed
		// keeps what it printed.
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

// Each route-discovery process owns only this disposable SDK server, never a real shared route.

func TestToolContractsRouteHelperProcess(t *testing.T) {
	if os.Getenv("AMG_CONTRACT_HELPER") != "1" {
		return
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "route-fixture", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "mcp_list_routes"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, map[string]any, error) {
		return nil, map[string]any{"routes": []any{map[string]any{"name": "fixture", "path": "/mcp/fixture", "url": os.Getenv("AMG_CONTRACT_UPSTREAM")}}}, nil
	})
	if err := s.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

func TestToolContractsDispatcherRoundTrip(t *testing.T) {
	upstream := mcp.NewServer(&mcp.Implementation{Name: "upstream-fixture", Version: "1"}, nil)
	wants := map[string]*mcp.CallToolResult{
		"object": {Content: []mcp.Content{&mcp.TextContent{Text: "literal upstream text"}, &mcp.ImageContent{Data: []byte{1, 2, 3}, MIMEType: "image/png"}, &mcp.ResourceLink{URI: "fixture://artifact", Name: "artifact"}}, StructuredContent: map[string]any{"output": "upstream field", "payload": float64(23)}, Meta: mcp.Meta{"fixture": "keep"}},
		"array":  {Content: []mcp.Content{&mcp.TextContent{Text: "array"}}, StructuredContent: []any{"one", float64(2)}, Meta: mcp.Meta{"fixture": "array"}},
		"error":  {Content: []mcp.Content{&mcp.TextContent{Text: "upstream execution failed"}}, StructuredContent: map[string]any{"reason": "fixture"}, Meta: mcp.Meta{"fixture": "error"}, IsError: true},
	}
	for name, want := range wants {
		upstream.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) { return want, nil })
	}
	web := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, &mcp.StreamableHTTPOptions{JSONResponse: true}))
	t.Cleanup(web.Close)
	t.Setenv("AMG_CONTRACT_HELPER", "1")
	t.Setenv("AMG_CONTRACT_UPSTREAM", web.URL)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(t.TempDir(), "route-helper")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec '"+strings.ReplaceAll(exe, "'", "'\"'\"'")+"' -test.run='^TestToolContractsRouteHelperProcess$'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	app := &App{config: &ConfigStore{cfg: Config{SharedMCPBin: wrapper}}}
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
			// structuredContent may legitimately be an array or an object. For an
			// object the contract adds the `content` alias on top of the upstream
			// fields, so that one key is removed before comparing the rest.
			if wantObj, ok := want.StructuredContent.(map[string]any); ok {
				got := contractJSON(t, res.StructuredContent)
				if got["content"] != got["output"] {
					t.Errorf("content alias not mirrored from output: %v", got)
				}
				delete(got, "content")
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

// TestToolContractsHostImportNestedAndLegacy pins the two halves the v2 surface
// split the old union into: import_attachment is the only tool that declares a
// host file parameter and takes one strict native object, while
// file_transfer(action=import) keeps the portable "staged:<name>" form.
func TestToolContractsHostImportNestedAndLegacy(t *testing.T) {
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
	app.registerImportAttachment(server)
	app.registerFileTransfer(server)
	server.AddReceivingMiddleware(toolContractsMiddleware)
	cs := contractClient(t, server)
	listed, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var sawAttachment, sawTransfer bool
	for _, tool := range listed.Tools {
		switch tool.Name {
		case "import_attachment":
			sawAttachment = true
			if _, present := tool.Meta["openai/fileParams"]; !present {
				t.Errorf("import_attachment lost its host file parameter: %v", tool.Meta)
			}
			input := contractJSON(t, tool.InputSchema)
			properties, _ := input["properties"].(map[string]any)
			file, _ := properties["file"].(map[string]any)
			// One strict object, never an object-or-string union: the union is
			// exactly what a chat host rejects.
			if options, _ := file["oneOf"].([]any); len(options) != 0 {
				t.Errorf("import_attachment advertises a compatibility union: %v", file)
			}
			if file["type"] != "object" || file["additionalProperties"] != false {
				t.Errorf("native file schema is not strict: %v", file)
			}
			if !reflect.DeepEqual(file["required"], []any{"download_url", "file_id"}) {
				t.Errorf("native file required set = %v", file["required"])
			}
		case "file_transfer":
			sawTransfer = true
			if _, present := tool.Meta["openai/fileParams"]; present {
				t.Errorf("portable transfer tool advertised a host file parameter: %v", tool.Meta)
			}
		}
	}
	if !sawAttachment || !sawTransfer {
		t.Fatalf("catalogue missing a tool: attachment=%t transfer=%t", sawAttachment, sawTransfer)
	}
	for i, file := range []any{
		map[string]any{"download_url": "https://files.example.com/a"},
		map[string]any{"download_url": "https://files.example.com/a", "file_id": ""},
		map[string]any{"download_url": "https://files.example.com/a", "file_id": "   "},
		map[string]any{"download_url": 7, "file_id": "id"},
		map[string]any{"download_url": "https://files.example.com/a", "file_id": "id", "extra": "reject"},
		map[string]any{"download_url": "https://files.example.com/a", "file_id": "id", "mime_type": nil},
		map[string]any{"download_url": "https://127.0.0.1/private", "file_id": "id"},
		map[string]any{"download_url": "http://files.example.com/a", "file_id": "id"},
		nil, 7, []any{"no"},
	} {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "import_attachment", Arguments: map[string]any{"file": file, "path": "incoming.txt", "scope": "contract-task"}})
		if err != nil || !res.IsError {
			t.Errorf("invalid nested file %d accepted: %v %+v", i, err, res)
		}
	}
	// The portable half still refuses a malformed staged reference, and it is
	// also the half that validates every native field for control characters
	// (import_attachment only bounds file_name's length, which is cosmetic).
	for i, file := range []any{
		"file-private-id", "staged:../../escape", nil, 7,
		map[string]any{"download_url": "https://files.example.com/a", "file_id": "id", "file_name": "\n"},
		map[string]any{"download_url": "https://files.example.com/a", "file_id": "id", "extra": "reject"},
		map[string]any{"download_url": "https://127.0.0.1/private", "file_id": "id"},
	} {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "file_transfer", Arguments: map[string]any{"action": "import", "file": file, "path": "portable.txt"}})
		if err != nil || !res.IsError {
			t.Errorf("invalid portable file %d accepted: %v %+v", i, err, res)
		}
	}
	if downloads != 0 {
		t.Fatalf("invalid inputs triggered %d downloads", downloads)
	}
	file := map[string]any{"download_url": "https://files.example.com/a?sig=fixture", "file_id": "fixture-id", "file_name": "attached.txt", "mime_type": "text/plain"}
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "import_attachment", Arguments: map[string]any{"file": file, "path": "incoming.txt", "scope": "contract-task"}})
	if err != nil || res.IsError {
		t.Fatalf("native object import failed: %v %+v", err, res)
	}
	if obj := contractJSON(t, res.StructuredContent); obj["source"] != "openai_file" || obj["mimeType"] != "text/plain" || obj["bytes"] != float64(12) {
		t.Errorf("native receipt lost: %v", obj)
	}
	if got, err := os.ReadFile(filepath.Join(root, "incoming.txt")); err != nil || string(got) != "native bytes" {
		t.Errorf("native bytes not published: %q %v", got, err)
	}
	res, err = cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "import_attachment", Arguments: map[string]any{"file": file, "path": "incoming.txt", "scope": "contract-task"}})
	if err != nil || !res.IsError || downloads != 1 {
		t.Errorf("native import overwrote or redownloaded destination: %v %+v downloads=%d", err, res, downloads)
	}
	if err := os.MkdirAll(filepath.Join(state, "staged"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "staged", "fixture"), []byte("staged bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	res, err = cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "file_transfer", Arguments: map[string]any{"action": "import", "file": "staged:fixture", "path": "portable.txt"}})
	if err != nil || res.IsError || contractJSON(t, res.StructuredContent)["source"] != "staged_transfer" || downloads != 1 {
		t.Errorf("staged import regressed: %v %+v", err, res)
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
	// fills a structured payload with empty strings. What must not happen is an
	// invented image description masquerading as structured output.
	if obj := contractJSON(t, res.StructuredContent); len(obj) != 0 && (obj["output"] != "" || obj["content"] != "") {
		t.Errorf("image got fabricated structured output: %v", obj)
	}
	if img, ok := res.Content[0].(*mcp.ImageContent); !ok || img.MIMEType != "image/png" || !bytes.Equal(img.Data, pngBytes.Bytes()) {
		t.Errorf("image changed: %+v", res)
	}
}
