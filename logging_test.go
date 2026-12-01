package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRequestLogEntriesAreStructuredSlogJSON(t *testing.T) {
	var buffer diagnosticBuffer
	// A nil config means verbose, so the phase line is written too.
	app := &App{requestLogger: newRequestLogger(&buffer)}
	httpCtx, finishHTTP := app.traceRequest(context.Background(), "http", "stateful", "")
	rpcCtx, finishRPC := app.traceRequest(httpCtx, "rpc", "tools/call", "shell")
	logRequestPhase(rpcCtx, "review_lock")
	finishRPC("tool_error")
	finishHTTP("returned")

	entries := diagnosticEntries(t, &buffer)
	if len(entries) != 5 {
		t.Fatalf("want 5 entries (2 received, phase, 2 finished), got %d: %s", len(entries), buffer.text())
	}
	for _, entry := range entries {
		if entry["msg"] != "amg_request" || entry["event"] != "amg_request" {
			t.Fatalf("msg/event = %v/%v", entry["msg"], entry["event"])
		}
		if entry["level"] != "INFO" {
			t.Fatalf("level %v on %v", entry["level"], entry["phase"])
		}
		if ts, _ := entry["time"].(string); ts == "" {
			t.Fatalf("missing time: %v", entry)
		}
		if _, ok := entry["elapsed_ms"].(float64); !ok {
			t.Fatalf("elapsed_ms is not a number: %v", entry)
		}
		for _, key := range []string{"request_id", "method", "phase"} {
			if s, _ := entry[key].(string); s == "" {
				t.Fatalf("missing %s: %v", key, entry)
			}
		}
	}

	httpReceived, rpcReceived, phase, rpcFinished, httpFinished := entries[0], entries[1], entries[2], entries[3], entries[4]
	if httpReceived["method"] != "stateful" || httpReceived["phase"] != "received" {
		t.Fatalf("http received %v", httpReceived)
	}
	if _, ok := httpReceived["parent_id"]; ok {
		t.Fatalf("root request has a parent: %v", httpReceived)
	}
	if _, ok := httpReceived["tool"]; ok {
		t.Fatalf("HTTP request has a tool: %v", httpReceived)
	}
	if _, ok := httpReceived["outcome"]; ok {
		t.Fatalf("received line has an outcome: %v", httpReceived)
	}
	if _, ok := httpReceived["stage"]; ok {
		t.Fatalf("received line has a stage: %v", httpReceived)
	}
	if rpcReceived["method"] != "tools/call" || rpcReceived["tool"] != "shell" || rpcReceived["parent_id"] != httpReceived["request_id"] {
		t.Fatalf("rpc received %v", rpcReceived)
	}
	if phase["phase"] != "review_lock" || phase["request_id"] != rpcReceived["request_id"] {
		t.Fatalf("phase line %v", phase)
	}
	if rpcFinished["phase"] != "finished" || rpcFinished["outcome"] != "tool_error" || rpcFinished["stage"] != "review_lock" {
		t.Fatalf("rpc finished %v", rpcFinished)
	}
	if httpFinished["phase"] != "finished" || httpFinished["outcome"] != "returned" || httpFinished["request_id"] != httpReceived["request_id"] {
		t.Fatalf("http finished %v", httpFinished)
	}
}

func TestRequestLogSlowLineIsWarnAndOthersAreInfo(t *testing.T) {
	var buffer diagnosticBuffer
	app := &App{requestLogger: newRequestLogger(&buffer)}
	trace := &requestTrace{logger: app.requestLogger, id: "rpc-1", method: "tools/call", tool: "read_file", started: time.Now().Add(-3 * time.Second), stage: "review_lock"}
	trace.warnSlow()
	trace.emit("finished", "ok")
	entries := diagnosticEntries(t, &buffer)
	if len(entries) != 2 {
		t.Fatalf("want slow+finished, got %s", buffer.text())
	}
	slow, done := entries[0], entries[1]
	if slow["level"] != "WARN" || slow["phase"] != "slow" || slow["stage"] != "review_lock" || slow["tool"] != "read_file" {
		t.Fatalf("slow line %v", slow)
	}
	if elapsed, _ := slow["elapsed_ms"].(float64); elapsed < 3000 {
		t.Fatalf("elapsed_ms %v", slow["elapsed_ms"])
	}
	if done["level"] != "INFO" || done["outcome"] != "ok" {
		t.Fatalf("finished line %v", done)
	}
}

func TestRequestTraceWithoutLoggerWritesNothing(t *testing.T) {
	var buffer diagnosticBuffer
	app := &App{}
	ctx, finish := app.traceRequest(context.Background(), "rpc", "tools/call", "shell")
	logRequestPhase(ctx, "review_lock")
	finish("ok")
	app.logReviewBaseline("/repo", "timeout", errors.New("boom"))
	app.emitOAuthProbe("token", http.MethodPost, 401, "bad_client")
	if buffer.text() != "" {
		t.Fatal("a nil logger must stay silent")
	}
}

func TestReviewBaselineEventKeepsFieldsAndIsWarn(t *testing.T) {
	var buffer diagnosticBuffer
	app := &App{requestLogger: newRequestLogger(&buffer)}
	app.logReviewBaseline("/work/repo", "timeout", errors.New("git add timed out"))
	app.logReviewBaseline("/work/repo", "empty_tree", nil)
	entries := diagnosticEntries(t, &buffer)
	if len(entries) != 2 {
		t.Fatalf("got %s", buffer.text())
	}
	first, second := entries[0], entries[1]
	if first["msg"] != "amg_review_baseline" || first["event"] != "amg_review_baseline" || first["level"] != "WARN" {
		t.Fatalf("baseline line %v", first)
	}
	if first["repo"] != "/work/repo" || first["reason"] != "timeout" || first["error"] != "git add timed out" {
		t.Fatalf("baseline fields %v", first)
	}
	if _, ok := second["error"]; ok {
		t.Fatalf("nil cause must omit error: %v", second)
	}
	// review_baseline_guard_test and operators grep the compact form.
	if !strings.Contains(buffer.text(), `"reason":"timeout"`) {
		t.Fatalf("compact reason field changed: %s", buffer.text())
	}
}

func TestOAuthProbeEventKeepsFieldsAndSanitizesMethod(t *testing.T) {
	var buffer diagnosticBuffer
	app := &App{requestLogger: newRequestLogger(&buffer)}
	app.emitOAuthProbe("token", http.MethodPost, 401, "invalid_client")
	app.emitOAuthProbe("authorize", "PRIVATE_METHOD", 400, "")
	entries := diagnosticEntries(t, &buffer)
	if len(entries) != 2 {
		t.Fatalf("got %s", buffer.text())
	}
	first, second := entries[0], entries[1]
	if first["msg"] != "amg_oauth" || first["event"] != "amg_oauth" || first["level"] != "INFO" ||
		first["route"] != "token" || first["method"] != "POST" || first["status"] != float64(401) || first["reason"] != "invalid_client" {
		t.Fatalf("oauth line %v", first)
	}
	if second["method"] != "OTHER" {
		t.Fatalf("method label %v", second["method"])
	}
	if _, ok := second["reason"]; ok {
		t.Fatalf("empty reason must be omitted: %v", second)
	}
	if strings.Contains(buffer.text(), "PRIVATE_") {
		t.Fatal("client method reached the log")
	}
}

func TestRedactSensitiveAttrByKeyName(t *testing.T) {
	var buffer bytes.Buffer
	logger := newRequestLogger(&buffer)
	logger.Info("probe",
		"bearer_token", "PRIVATE_A",
		"Client_Secret", "PRIVATE_B",
		"Authorization", "PRIVATE_C",
		"db_password", "PRIVATE_D",
		slog.Group("oauth", slog.String("refresh_token", "PRIVATE_E"), slog.String("route", "token")),
		"request_id", "rpc-1",
	)
	text := buffer.String()
	if strings.Contains(text, "PRIVATE_") {
		t.Fatalf("sensitive value printed: %s", text)
	}
	var entry map[string]any
	if err := json.Unmarshal([]byte(text), &entry); err != nil {
		t.Fatal(err)
	}
	if entry["bearer_token"] != "[redacted]" || entry["Client_Secret"] != "[redacted]" || entry["Authorization"] != "[redacted]" || entry["db_password"] != "[redacted]" {
		t.Fatalf("redaction %v", entry)
	}
	group, _ := entry["oauth"].(map[string]any)
	if group["refresh_token"] != "[redacted]" || group["route"] != "token" {
		t.Fatalf("group redaction %v", entry["oauth"])
	}
	if entry["request_id"] != "rpc-1" || entry["msg"] != "probe" || entry["level"] != "INFO" {
		t.Fatalf("benign fields changed: %v", entry)
	}
}

func TestSDKLoggerPassesOnlyWarnAndAbove(t *testing.T) {
	var buffer diagnosticBuffer
	base := newRequestLogger(&buffer)
	sdk := sdkLogger(base)
	sdk.Info("server session connected", "session_id", "PRIVATE_SESSION")
	sdk.Debug("debug detail")
	sdk.Warn("Writing keep-alive: broken pipe")
	sdk.With("token", "PRIVATE_TOKEN").Error("server session ended with error", "error", "boom")
	base.Info("own info line is not filtered")

	entries := diagnosticEntries(t, &buffer)
	if len(entries) != 3 {
		t.Fatalf("want warn, error and own info, got %s", buffer.text())
	}
	if entries[0]["level"] != "WARN" || entries[0]["component"] != "mcp-sdk" || entries[0]["msg"] != "Writing keep-alive: broken pipe" {
		t.Fatalf("sdk warn %v", entries[0])
	}
	if entries[1]["level"] != "ERROR" || entries[1]["component"] != "mcp-sdk" || entries[1]["token"] != "[redacted]" {
		t.Fatalf("sdk error %v", entries[1])
	}
	if _, ok := entries[2]["component"]; ok {
		t.Fatalf("own line tagged as sdk: %v", entries[2])
	}
	if strings.Contains(buffer.text(), "PRIVATE_") {
		t.Fatal("filtered or redacted value printed")
	}
	if sdkLogger(nil) != nil {
		t.Fatal("a nil base logger must leave SDK logging off")
	}
}

func TestFatalLogsErrorAndExitsWithStatusOne(t *testing.T) {
	var buffer diagnosticBuffer
	logger := newRequestLogger(&buffer)
	code := -1
	original := exitProcess
	exitProcess = func(status int) { code = status }
	t.Cleanup(func() { exitProcess = original })

	fatal(logger, "startup failed", errors.New("read config: no such file"))
	fatal(logger, "set --config or AGENT_MCP_GO_CONFIG", nil)

	if code != 1 {
		t.Fatalf("exit status %d, want 1", code)
	}
	entries := diagnosticEntries(t, &buffer)
	if len(entries) != 2 {
		t.Fatalf("got %s", buffer.text())
	}
	if entries[0]["level"] != "ERROR" || entries[0]["msg"] != "startup failed" || entries[0]["error"] != "read config: no such file" {
		t.Fatalf("fatal line %v", entries[0])
	}
	if entries[1]["level"] != "ERROR" || entries[1]["msg"] != "set --config or AGENT_MCP_GO_CONFIG" {
		t.Fatalf("usage line %v", entries[1])
	}
	if _, ok := entries[1]["error"]; ok {
		t.Fatalf("nil error must be omitted: %v", entries[1])
	}
}

// TestLoggingNeverCarriesSecretsOrRequestContent drives the whole handler,
// including the SDK logger, with requests that carry a bearer token, wrong
// bearers, tool arguments, paths, session ids and unknown methods, then checks
// that none of those strings reach the log and every line is JSON.
func TestLoggingNeverCarriesSecretsOrRequestContent(t *testing.T) {
	var buffer diagnosticBuffer
	app, srv, token := testAppWithLogger(t, newRequestLogger(&buffer))
	if _, err := app.config.Update(SettingsInput{DebugRequestPhases: testPointer(true)}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	for _, endpoint := range []string{"/mcp", "/mcp/stateless"} {
		client := mcp.NewClient(&mcp.Implementation{Name: "PRIVATE_CLIENT_NAME", Version: "test"}, nil)
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: srv.URL + endpoint, HTTPClient: &http.Client{Transport: testAuthenticatedHostTransport{token: token}}, DisableStandaloneSSE: true}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "edit_file", Arguments: map[string]any{"mode": "write", "path": "PRIVATE_FILENAME", "content": "PRIVATE_FILE_CONTENT", "scope": "leak-scope"}}); err != nil || out.IsError {
			t.Fatalf("write failed: %v %v", out, err)
		}
		// One call succeeds, one fails on a path outside work_root; both carry private text.
		_, _ = session.CallTool(ctx, &mcp.CallToolParams{Name: "shell", Arguments: map[string]any{"action": "exec", "cmd": "echo PRIVATE_COMMAND", "scope": "leak-scope"}})
		_, _ = session.CallTool(ctx, &mcp.CallToolParams{Name: "shell", Arguments: map[string]any{"action": "exec", "cmd": "echo PRIVATE_COMMAND", "workdir": "/PRIVATE_DIR", "scope": "leak-scope"}})
		// Unknown tool name: the SDK answers with an error and the trace labels it "other".
		_, _ = session.CallTool(ctx, &mcp.CallToolParams{Name: "PRIVATE_TOOL", Arguments: map[string]any{"PRIVATE_ARG": "PRIVATE_VALUE"}})
		session.Close()
	}

	raw := func(method, path, body string, headers map[string]string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "127.0.0.1:3100"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
	}
	good := map[string]string{"Authorization": "Bearer " + token}
	wrong := map[string]string{"Authorization": "Bearer PRIVATE_WRONG_BEARER"}
	withSession := map[string]string{"Authorization": "Bearer " + token, "Mcp-Session-Id": "PRIVATE_SESSION_ID"}
	unknownMethod := `{"jsonrpc":"2.0","id":1,"method":"PRIVATE_METHOD","params":{"PRIVATE_PARAM":"PRIVATE_VALUE"}}`
	preInitCall := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"shell","arguments":{"cmd":"echo PRIVATE_PRE_INIT"}}}`
	for _, endpoint := range []string{"/mcp", "/mcp/stateless"} {
		raw("POST", endpoint, unknownMethod, wrong)
		raw("POST", endpoint, unknownMethod, good)
		raw("POST", endpoint, unknownMethod, withSession)
		raw("POST", endpoint, preInitCall, good)
		raw("POST", endpoint, `{"jsonrpc":"2.0","id":1,"method":"PRIVATE_METHOD","params":{"PRIVATE_PARAM":"PRIVATE_VALUE"`, good)
		raw("DELETE", endpoint, "", withSession)
	}
	raw("GET", "/transfer/PRIVATE_TICKET", "", good)
	raw("GET", "/healthz?PRIVATE_QUERY=1", "", nil)

	text := buffer.text()
	for _, secret := range []string{token, "PRIVATE_", "Bearer", "Authorization"} {
		if strings.Contains(text, secret) {
			t.Fatalf("log output contains %q:\n%s", secret, text)
		}
	}
	entries := diagnosticEntries(t, &buffer) // fails the test on any non-JSON line
	if len(entries) == 0 {
		t.Fatal("expected request diagnostics")
	}
	sawTool := false
	for _, entry := range entries {
		if entry["tool"] == "edit_file" || entry["tool"] == "shell" {
			sawTool = true
		}
		if tool, ok := entry["tool"].(string); ok && strings.Contains(tool, "PRIVATE") {
			t.Fatalf("unknown tool label %q", tool)
		}
	}
	if !sawTool {
		t.Fatalf("known tool labels missing: %s", text)
	}
}

// TestOAuthLoggingNeverCarriesCredentials sends client secrets, refresh tokens,
// codes and redirect URIs to the OAuth endpoints and requires that only the
// fixed route/method/status/reason labels are logged.
func TestOAuthLoggingNeverCarriesCredentials(t *testing.T) {
	const clientSecret = "PRIVATE_CLIENT_SECRET_0123456789"
	app, server, ownerToken := v113OriginServer(t, func(cfg *Config) {
		cfg.OAuth = &OAuthConfig{
			Enabled: true,
			Clients: []OAuthClientConfig{{
				ClientID:           "leak-client",
				ClientName:         "PRIVATE_CLIENT_LABEL",
				ClientSecretSHA256: sha256Hex(clientSecret),
				RedirectURIs:       []string{"https://oauth-redirect.googleusercontent.com/r/*"},
			}},
		}
	})
	var buffer diagnosticBuffer
	app.requestLogger = newRequestLogger(&buffer)
	client := oauthNoRedirectClient(server)
	base := server.URL

	oauthSend(t, client, http.MethodPost, base+"/oauth/token", oauthFormContentType,
		"grant_type=refresh_token&client_id=leak-client&client_secret=PRIVATE_WRONG_SECRET&refresh_token=PRIVATE_REFRESH_TOKEN", nil).Body.Close()
	oauthSend(t, client, http.MethodPost, base+"/oauth/token", oauthFormContentType,
		"grant_type=authorization_code&client_id=leak-client&client_secret="+clientSecret+"&code=PRIVATE_CODE&redirect_uri=https%3A%2F%2Fprivate.invalid%2Fcb&code_verifier=PRIVATE_VERIFIER", nil).Body.Close()
	oauthSend(t, client, http.MethodGet, base+"/oauth/authorize?response_type=code&client_id=leak-client&redirect_uri=https%3A%2F%2Fprivate.invalid%2Fcb&state=PRIVATE_STATE&code_challenge=PRIVATE_CHALLENGE&code_challenge_method=S256", "", "", nil).Body.Close()
	oauthSend(t, client, http.MethodPost, base+"/oauth/register", "application/json",
		`{"client_name":"PRIVATE_REGISTERED_NAME","redirect_uris":["https://private.invalid/cb"]}`, nil).Body.Close()
	oauthSend(t, client, http.MethodPost, base+"/oauth/revoke", oauthFormContentType, "token=PRIVATE_REVOKED", nil).Body.Close()
	oauthSend(t, client, http.MethodPost, base+"/mcp", "application/json", "{}", func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer PRIVATE_WRONG_BEARER")
	}).Body.Close()
	oauthSend(t, client, http.MethodPost, base+"/mcp", "application/json", "{}", nil).Body.Close()

	text := buffer.text()
	for _, secret := range []string{ownerToken, clientSecret, "PRIVATE_", "private.invalid"} {
		if strings.Contains(text, secret) {
			t.Fatalf("oauth log output contains %q:\n%s", secret, text)
		}
	}
	entries := diagnosticEntries(t, &buffer)
	if len(entries) == 0 {
		t.Fatalf("expected oauth probe events")
	}
	for _, entry := range entries {
		if entry["event"] != "amg_oauth" {
			continue
		}
		for key := range entry {
			switch key {
			case "time", "level", "msg", "event", "route", "method", "status", "reason":
			default:
				t.Fatalf("unexpected oauth field %q in %v", key, entry)
			}
		}
	}
}
