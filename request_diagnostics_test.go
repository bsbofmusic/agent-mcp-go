package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type diagnosticBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *diagnosticBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(p)
}
func (b *diagnosticBuffer) text() string { b.mu.Lock(); defer b.mu.Unlock(); return b.Buffer.String() }
func diagnosticEntries(t *testing.T, buffer *diagnosticBuffer) []map[string]any {
	t.Helper()
	var entries []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buffer.text()), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry)
	}
	return entries
}

func TestRequestDiagnosticsCancelBeforeHandlerReturns(t *testing.T) {
	var buffer diagnosticBuffer
	app := &App{requestLogger: newRequestLogger(&buffer)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	handler := app.requestDiagnosticsMiddleware(requestDispatchMiddleware(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
		logRequestPhase(ctx, "review_lock")
		close(entered)
		<-release
		return nil, ctx.Err()
	}))
	go func() {
		defer close(returned)
		_, _ = handler(ctx, "tools/call", &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "shell", Arguments: json.RawMessage(`{"action":"exec","cmd":"PRIVATE_COMMAND","scope":"PRIVATE_SCOPE"}`)}})
	}()
	<-entered
	cancel()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	observed := false
	for !observed {
		select {
		case <-deadline.C:
			close(release)
			<-returned
			t.Fatal("cancellation was not logged while handler remained blocked")
		case <-ticker.C:
			observed = strings.Contains(buffer.text(), `"phase":"context_done"`)
		}
	}
	close(release)
	<-returned
	entries := diagnosticEntries(t, &buffer)
	if len(entries) != 5 {
		t.Fatalf("want receive/dispatch/lock/cancel/finish: %s", buffer.text())
	}
	id := entries[0]["request_id"]
	for _, entry := range entries {
		if entry["request_id"] != id || entry["tool"] != "shell" {
			t.Fatalf("correlation lost: %v", entry)
		}
	}
	if entries[4]["outcome"] != "canceled" {
		t.Fatalf("wrong outcome: %v", entries[4])
	}
	if strings.Contains(buffer.text(), "PRIVATE_") {
		t.Fatal("arguments leaked")
	}
}

func TestRequestDiagnosticsSafeErrorsAndUnknownNames(t *testing.T) {
	cases := []struct {
		label  string
		result mcp.Result
		err    error
		want   string
	}{
		{"error", nil, errors.New("PRIVATE_ERROR_URL_TOKEN"), "error"},
		{"tool error", &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "PRIVATE_OUTPUT"}}}, nil, "tool_error"},
		{"deadline", nil, context.DeadlineExceeded, "deadline"},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			var buffer diagnosticBuffer
			app := &App{requestLogger: newRequestLogger(&buffer)}
			handler := app.requestDiagnosticsMiddleware(func(context.Context, string, mcp.Request) (mcp.Result, error) { return tc.result, tc.err })
			_, _ = handler(context.Background(), "tools/call", &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "PRIVATE_UNKNOWN_TOOL"}})
			_, _ = handler(context.Background(), "PRIVATE_UNKNOWN_METHOD", nil)
			if strings.Contains(buffer.text(), "PRIVATE_") {
				t.Fatal("untrusted names/errors/results leaked")
			}
			entries := diagnosticEntries(t, &buffer)
			if entries[1]["tool"] != "other" || entries[1]["outcome"] != tc.want || entries[2]["method"] != "other" {
				t.Fatalf("bad safe diagnostic labels: %s", buffer.text())
			}
		})
	}
}

func TestRequestDiagnosticsPanicDoesNotLogPanicPayload(t *testing.T) {
	var buffer diagnosticBuffer
	app := &App{requestLogger: newRequestLogger(&buffer)}
	handler := app.requestDiagnosticsMiddleware(func(context.Context, string, mcp.Request) (mcp.Result, error) { panic("PRIVATE_PANIC") })
	func() {
		defer func() {
			if recover() != "PRIVATE_PANIC" {
				t.Error("panic propagation changed")
			}
		}()
		_, _ = handler(context.Background(), "ping", nil)
	}()
	if strings.Contains(buffer.text(), "PRIVATE_") || !strings.Contains(buffer.text(), `"outcome":"panic"`) {
		t.Fatalf("unsafe panic diagnostics: %s", buffer.text())
	}
}

// TestRequestDiagnosticsSingleSafeLoggerBoundary keeps every diagnostic on the
// logEvent exit: production code may not use the legacy log package, write to
// stderr, or call a method on a logger stored in a struct field, so a new
// event cannot bypass the fixed event/level/attribute shape. The request
// trace itself must emit through exactly one logEvent call.
func TestRequestDiagnosticsSingleSafeLoggerBoundary(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	traceExits := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range file.Imports {
			if spec.Path.Value == `"log"` {
				t.Errorf("%s imports the legacy log package; use log/slog through logEvent", name)
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.SelectorExpr:
				if pkg, ok := n.X.(*ast.Ident); ok && pkg.Name == "os" && n.Sel.Name == "Stderr" && name != "main.go" {
					t.Errorf("%s writes to os.Stderr directly", name)
				}
			case *ast.CallExpr:
				selector, ok := n.Fun.(*ast.SelectorExpr)
				if ok {
					if owner, ok := selector.X.(*ast.SelectorExpr); ok && (owner.Sel.Name == "logger" || owner.Sel.Name == "requestLogger") {
						t.Errorf("%s calls %s.%s directly; emit through logEvent", name, owner.Sel.Name, selector.Sel.Name)
					}
				}
				if ident, ok := n.Fun.(*ast.Ident); ok && ident.Name == "logEvent" && name == "request_diagnostics.go" {
					traceExits++
					if len(n.Args) < 3 {
						t.Error("logEvent call lost its event argument")
					} else if event, ok := n.Args[2].(*ast.Ident); !ok || event.Name != "eventRequest" {
						t.Error("request diagnostics must emit the fixed eventRequest label")
					}
				}
			}
			return true
		})
	}
	if traceExits != 1 {
		t.Fatalf("want one request trace exit, got %d", traceExits)
	}
}

func TestRequestDiagnosticsHTTPBothModesPreserveProtocolAndPrivacy(t *testing.T) {
	for _, endpoint := range []string{"/mcp", "/mcp/stateless"} {
		t.Run(endpoint, func(t *testing.T) {
			app, srv, token := testApp(t)
			// Per-phase lines are opt-in since v2; the sequence below is exactly
			// the detail this switch unlocks.
			if _, err := app.config.Update(SettingsInput{DebugRequestPhases: testPointer(true)}); err != nil {
				t.Fatal(err)
			}
			var buffer diagnosticBuffer
			app.requestLogger = newRequestLogger(&buffer)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			client := mcp.NewClient(&mcp.Implementation{Name: "PRIVATE_CLIENT_NAME", Version: "test"}, nil)
			session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: srv.URL + endpoint, HTTPClient: &http.Client{Transport: testAuthenticatedHostTransport{token: token}}, DisableStandaloneSSE: true}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			// An explicit scope keeps the review-baseline path exercised: a
			// stateless call with no scope now skips it by design.
			out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "edit_file", Arguments: map[string]any{"mode": "write", "path": "PRIVATE_FILENAME", "content": "PRIVATE_FILE_CONTENT", "scope": "diag-scope"}})
			if err != nil || out.IsError {
				t.Fatalf("write failed: %v %v", out, err)
			}
			if _, err = session.ListTools(ctx, nil); err != nil {
				t.Fatal(err)
			}
			// Let transport teardown finish before inspecting logs.
			if err = session.Close(); err != nil {
				t.Fatal(err)
			}
			text := buffer.text()
			if strings.Contains(text, "PRIVATE_") || strings.Contains(text, token) {
				t.Fatal("request details or bearer leaked")
			}
			entries := diagnosticEntries(t, &buffer)
			phases := map[string]bool{}
			httpIDs := map[any]bool{}
			for _, entry := range entries {
				if strings.HasPrefix(entry["request_id"].(string), "http-") {
					httpIDs[entry["request_id"]] = true
				}
			}
			foundParent := false
			for _, entry := range entries {
				if entry["tool"] == "edit_file" {
					phases[entry["phase"].(string)] = true
					if httpIDs[entry["parent_id"]] {
						foundParent = true
					}
				}
			}
			for _, phase := range []string{"received", "review_locate", "review_lock", "review_baseline", "handler_start", "finished"} {
				if !phases[phase] {
					t.Fatalf("missing %s: %s", phase, text)
				}
			}
			if !foundParent {
				t.Fatalf("HTTP/RPC correlation lost: %s", text)
			}
		})
	}
}

func TestRequestDiagnosticsSlowWarningIsBoundedAndPhaseAware(t *testing.T) {
	var buffer diagnosticBuffer
	app := &App{requestLogger: newRequestLogger(&buffer)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx, finish := app.traceRequest(ctx, "rpc", "tools/call", "read_file")
	_, finishHTTP := app.traceRequest(context.Background(), "http", "stateless", "")
	_, finishIdle := app.traceRequest(context.Background(), "rpc", "other", "")
	logRequestPhase(ctx, "handler_start")
	logRequestPhase(ctx, "review_lock")
	deadline := time.NewTimer(2500 * time.Millisecond)
	defer deadline.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for !strings.Contains(buffer.text(), `"phase":"slow"`) {
		select {
		case <-deadline.C:
			finish("ok")
			t.Fatal("no in-flight slow warning before handler returned")
		case <-ticker.C:
		}
	}
	ctx.Value(requestTraceKey{}).(*requestTrace).warnSlow()
	finishHTTP("returned")
	finishIdle("ok")
	finish("ok")
	ctx.Value(requestTraceKey{}).(*requestTrace).warnSlow()
	cancel()
	entries := diagnosticEntries(t, &buffer)
	count := 0
	for _, e := range entries {
		if e["phase"] == "slow" {
			count++
			if e["method"] != "tools/call" || e["level"] != "WARN" || e["stage"] != "review_lock" || e["elapsed_ms"].(float64) < 2000 {
				t.Fatalf("missing slow phase evidence: %v", e)
			}
		}
	}
	if count != 1 || entries[len(entries)-1]["phase"] != "finished" {
		t.Fatalf("want one warning then finish: %s", buffer.text())
	}
	// The warning must neither cancel nor replace the operation's outcome.
	if entries[len(entries)-1]["outcome"] != "ok" {
		t.Fatal("warning changed outcome")
	}
}

func TestRequestDiagnosticsFinishedCannotEmitSlowOrLatePhase(t *testing.T) {
	var buffer diagnosticBuffer
	app := &App{requestLogger: newRequestLogger(&buffer)}
	ctx, finish := app.traceRequest(context.Background(), "rpc", "tools/call", "read_file")
	finish("ok")
	ctx.Value(requestTraceKey{}).(*requestTrace).warnSlow()
	logRequestPhase(ctx, "file_read")
	if entries := diagnosticEntries(t, &buffer); len(entries) != 2 || entries[1]["phase"] != "finished" {
		t.Fatalf("late diagnostics: %s", buffer.text())
	}
}
