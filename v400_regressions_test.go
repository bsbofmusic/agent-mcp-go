package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// v4.0.0 fixed four contracts that a text-first host or a schema-reading host
// could observe: the shell text tail, the clobbered settings schema, the
// redundant shell mode field, and a replace mode for edit_file. Each test
// below pins one of them at the boundary a remote host actually sees.

// shellTextOf calls the real shell handler through the contract middleware and
// returns the structured object, the text block a host would render, and the
// raw result.
func shellTextOf(t *testing.T, app *App, args map[string]any) (map[string]any, string, *mcp.CallToolResult) {
	t.Helper()
	server := newTestToolsServer(t, app)
	server.AddReceivingMiddleware(app.toolContractsMiddleware)
	cs := contractClient(t, server)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "shell", Arguments: args})
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	return contractJSON(t, res.StructuredContent), toolText(res), res
}

// A clean exit prints only what the command printed: the tail exists for a
// state a text-only host cannot otherwise see, so the happy path stays quiet.
func TestV400ShellTextHasNoTailOnCleanExit(t *testing.T) {
	app, _, _ := testApp(t)
	obj, text, res := shellTextOf(t, app, map[string]any{"action": "exec", "cmd": "printf hello", "yield_time_ms": 5000})
	if res.IsError {
		t.Fatalf("clean exit marked as error: %s", text)
	}
	if obj["output"] != "hello" || text != "hello" {
		t.Fatalf("clean text = %q output = %v, want the bare output", text, obj["output"])
	}
	for _, marker := range []string{"[exit_code=", "session_id=", "[truncated]"} {
		if strings.Contains(text, marker) {
			t.Fatalf("clean exit grew a status tail (%s): %q", marker, text)
		}
	}
}

func TestStopReportsKilledProcessImmediately(t *testing.T) {
	app, _, _ := testApp(t)
	obj, _, _ := shellTextOf(t, app, map[string]any{"action": "exec", "cmd": "exec sleep 20", "yield_time_ms": 250})
	id, _ := obj["session_id"].(float64)
	if id == 0 {
		t.Fatalf("no session to stop: %v", obj)
	}
	obj, text, res := shellTextOf(t, app, map[string]any{"action": "stop", "session_id": int64(id)})
	if res.IsError || obj["output"] != "termination requested" || obj["finished"] != true || obj["exit_code"] != float64(-1) || !strings.Contains(text, "[exit_code=-1; error=signal: killed]") {
		t.Fatalf("stop lost process status: %v, %q", obj, text)
	}
}

// A non-zero exit with no output is otherwise indistinguishable from success on
// a text-first host, so the code is appended exactly once.
func TestV400ShellTextCarriesExitCodeOnce(t *testing.T) {
	app, _, _ := testApp(t)
	obj, text, res := shellTextOf(t, app, map[string]any{"action": "exec", "cmd": "exit 9", "yield_time_ms": 5000})
	if !res.IsError || obj["exit_code"] != float64(9) {
		t.Fatalf("exit 9 lost its structured receipt: %v %v", res.IsError, obj)
	}
	if text != "[exit_code=9]" {
		t.Fatalf("empty failing output = %q, want just the code tag", text)
	}
	if obj["output"] != "" {
		t.Fatalf("structured output was rewritten: %v", obj["output"])
	}

	// A command that prints before failing keeps its output and gains the tag
	// on a new line, never in the middle of the payload.
	obj, text, _ = shellTextOf(t, app, map[string]any{"action": "exec", "cmd": "echo boom; exit 9", "yield_time_ms": 5000})
	if text != "boom\n[exit_code=9]" {
		t.Fatalf("failing output = %q, want the output plus one tag line", text)
	}
	if obj["output"] != "boom\n" {
		t.Fatalf("structured output was rewritten: %q", obj["output"])
	}
}

// action=argv already ends its output with "exit code: N", so the middleware
// must not append a second, differently shaped receipt.
func TestV400ShellTextDoesNotDuplicateArgvExitCode(t *testing.T) {
	app, _, _ := testApp(t)
	obj, text, res := shellTextOf(t, app, map[string]any{
		"action": "argv", "command": "sh", "args": []string{"-c", "echo hi; exit 3"},
	})
	if !res.IsError || obj["exit_code"] != float64(3) {
		t.Fatalf("argv exit 3 lost its receipt: %v %v", res.IsError, obj)
	}
	if !strings.Contains(text, "exit code: 3") {
		t.Fatalf("argv text lost its own tail: %q", text)
	}
	if strings.Contains(text, "[exit_code=") {
		t.Fatalf("argv text grew a duplicate receipt: %q", text)
	}
	if strings.Count(text, "hi") != 1 {
		t.Fatalf("argv output was duplicated: %q", text)
	}
}

// A yielding command has no exit code yet. Its text must name the live session
// handle in plain decimal: the handle is 46 bits, so a float64 printer would
// otherwise reach for scientific notation.
func TestV400ShellTextNamesRunningSessionInPlainDecimal(t *testing.T) {
	app, _, _ := testApp(t)
	obj, text, res := shellTextOf(t, app, map[string]any{"action": "exec", "cmd": "sleep 3", "yield_time_ms": 50})
	if res.IsError {
		t.Fatalf("a yielding command is not a failure: %s", text)
	}
	id, ok := obj["session_id"].(float64)
	if !ok || id == 0 {
		t.Fatalf("no session handle in the structured receipt: %v", obj)
	}
	if want := "[running session_id=" + strconv.FormatInt(int64(id), 10) + ";"; !strings.Contains(text, want) {
		t.Fatalf("text = %q, want %q", text, want)
	}
	if strings.Contains(text, "e+") || strings.Contains(text, "exit_code=") {
		t.Fatalf("a running command got a finished-command tail: %q", text)
	}
}

// A truncated output is marked once. action=exec and action=stdin come from the
// session snapshot, which carries only the flag; action=argv already writes the
// marker into its own output, so the middleware must not add a second one.
func TestV400ShellTextMarksTruncationOnce(t *testing.T) {
	app, _, _ := testApp(t)
	app.config.mu.Lock()
	cfg := app.config.cfg
	cfg.MaxOutputBytes = 1024
	app.config.cfg = cfg
	app.config.mu.Unlock()
	obj, text, _ := shellTextOf(t, app, map[string]any{
		"action": "exec", "cmd": "yes x | head -c 4000", "yield_time_ms": 5000,
	})
	if got := strings.Count(text, "[truncated]"); got != 1 {
		t.Fatalf("text = %q, want exactly one truncation marker, got %d", text, got)
	}
	if obj["truncated"] != true {
		t.Fatalf("the structured receipt lost the truncation flag: %v", obj)
	}
	if output, _ := obj["output"].(string); strings.Contains(output, "[truncated]") {
		t.Fatalf("structured output was rewritten: %q", output)
	}

	// action=argv writes its own marker, so the middleware adds nothing.
	obj, text, _ = shellTextOf(t, app, map[string]any{
		"action": "argv", "command": "sh", "args": []string{"-c", "yes x | head -c 4000"},
	})
	if obj["truncated"] != true || strings.Count(text, "[truncated]") != 1 {
		t.Fatalf("argv truncation = %v %q, want one marker", obj["truncated"], text)
	}
}

// A timeout or a killed process has exit code -1 and a real error string. That
// reason is the only thing telling a text-first host the command was terminated
// rather than exiting on its own, so it rides with the code.
func TestV400ShellTextCarriesTimeoutReason(t *testing.T) {
	app, _, _ := testApp(t)
	obj, text, res := shellTextOf(t, app, map[string]any{
		"action": "exec", "cmd": "sleep 5", "timeout_seconds": 1, "yield_time_ms": 5000,
	})
	if !res.IsError || obj["exit_code"] != float64(-1) {
		t.Fatalf("timeout lost its receipt: %v %v", res.IsError, obj)
	}
	if text != "[exit_code=-1; error=signal: killed]" {
		t.Fatalf("timeout text = %q, want the code with its reason", text)
	}
}

// The settings schema is the host's only discovery surface for a hot tunable:
// an empty {} property is an undocumented field, and a [null, <kind>] type
// union is what Gemini Web silently downgrades to {}. Every property must carry
// one plain JSON string type plus a non-empty description.
func TestV400SettingsSchemaDescribesEveryField(t *testing.T) {
	_, srv, token := testApp(t)
	tools := registeredTools(t, srv, token)
	schema, ok := toolByName(t, tools, "settings")["inputSchema"].(map[string]any)
	if !ok {
		t.Fatal("settings: no inputSchema")
	}
	props, _ := schema["properties"].(map[string]any)
	if len(props) != 19 {
		t.Fatalf("settings properties = %d, want all 19 tunables", len(props))
	}
	allowed := map[string]bool{"integer": true, "boolean": true, "string": true, "array": true}
	for name, raw := range props {
		field, ok := raw.(map[string]any)
		if !ok || len(field) == 0 {
			t.Errorf("settings.%s is an empty property: %v", name, raw)
			continue
		}
		if description, _ := field["description"].(string); strings.TrimSpace(description) == "" {
			t.Errorf("settings.%s has no description: %v", name, field)
		}
		// A plain string type is the only shape Gemini Web keeps intact. A
		// []any array union such as ["null", "integer"] is rejected here
		// explicitly rather than being accepted as "some type".
		kind, isString := field["type"].(string)
		if !isString {
			t.Errorf("settings.%s type is not a plain string (got %T %v): a nullable union downgrades to {}", name, field["type"], field["type"])
			continue
		}
		if !allowed[kind] {
			t.Errorf("settings.%s type = %q, want one of integer|boolean|string|array", name, kind)
		}
		if name == "bootstrap_files" {
			if kind != "array" {
				t.Errorf("settings.bootstrap_files type = %q, want array", kind)
			}
			items, ok := field["items"].(map[string]any)
			if !ok {
				t.Fatalf("settings.bootstrap_files has no items object: %v", field)
			}
			if items["type"] != "string" {
				t.Errorf("settings.bootstrap_files items.type = %v, want string", items["type"])
			}
		}
	}
	if _, present := props["reset"]; !present {
		t.Error("settings.reset is missing from the schema")
	}
	// The closed property set is what makes an unknown argument a schema
	// rejection rather than a silently dropped field (cf. TestV2UnknownParamsFail).
	if value, present := schema["additionalProperties"]; !present || value != false {
		if not, ok := schema["not"].(map[string]any); !ok || len(not) != 0 {
			t.Errorf("settings schema does not close the property set: additionalProperties=%v not=%v", schema["additionalProperties"], schema["not"])
		}
	}
}

// Explicit zero values must survive the wire. The SDK validates arguments
// against strictSchemaFor[SettingsInput]() and decodes them straight into the
// pointer-field struct, so an omitted field stays nil while an explicit zero
// allocates a non-nil pointer (and an explicit [] a non-nil empty slice). That
// pointer presence is what lets ConfigStore.Update tell a supplied false, an
// empty list, or an out-of-range zero from an omission; {} supplies nothing.
func TestV400SettingsExplicitZeroValues(t *testing.T) {
	app, _, _ := testApp(t)
	session := contractClient(t, newTestToolsServer(t, app))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	call := func(args map[string]any) (string, bool) {
		t.Helper()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "settings", Arguments: args})
		if err != nil {
			t.Fatalf("transport error: %v", err)
		}
		if res.IsError {
			return toolText(res), true
		}
		obj := contractJSON(t, res.StructuredContent)
		output, _ := obj["output"].(string)
		return output, false
	}

	// Turn debug_request_phases on, then an explicit false must flip it off.
	if output, isErr := call(map[string]any{"debug_request_phases": true}); isErr || !strings.Contains(output, "debug_request_phases=true") {
		t.Fatalf("enable debug_request_phases: isError=%v %q", isErr, output)
	}
	if !app.config.Get().requestPhaseDebugOn() {
		t.Fatal("debug_request_phases did not turn on")
	}
	if output, isErr := call(map[string]any{"debug_request_phases": false}); isErr || !strings.Contains(output, "debug_request_phases=false") {
		t.Fatalf("explicit false debug_request_phases: isError=%v %q", isErr, output)
	}
	if app.config.Get().requestPhaseDebugOn() {
		t.Fatal("explicit false did not turn debug_request_phases off")
	}

	// Set a bootstrap file, then an explicit [] must clear it.
	boot := filepath.Join(app.config.Get().WorkRoot, "boot.md")
	if output, isErr := call(map[string]any{"bootstrap_files": []string{boot}}); isErr || !strings.Contains(output, "bootstrap_files=1 paths=["+boot+"]") {
		t.Fatalf("set bootstrap_files: isError=%v %q", isErr, output)
	}
	if got := app.config.Get().BootstrapFiles; len(got) != 1 {
		t.Fatalf("bootstrap_files was not set: %v", got)
	}
	if output, isErr := call(map[string]any{"bootstrap_files": []string{}}); isErr || !strings.Contains(output, "bootstrap_files=0 paths=[]") {
		t.Fatalf("explicit [] bootstrap_files: isError=%v %q", isErr, output)
	}
	if got := app.config.Get().BootstrapFiles; len(got) != 0 {
		t.Fatalf("explicit [] did not clear bootstrap_files: %v", got)
	}

	// An explicit zero is a supplied value, so Update must reject it as out of
	// range rather than silently keeping the old budget as an omission would.
	before := app.config.Get().MaxOutputBytes
	if output, isErr := call(map[string]any{"max_output_bytes": 0}); !isErr || !strings.Contains(output, "max_output_bytes") {
		t.Fatalf("explicit max_output_bytes=0 was not rejected: isError=%v %q", isErr, output)
	}
	if app.config.Get().MaxOutputBytes != before {
		t.Fatalf("rejected max_output_bytes=0 changed the live value: %d -> %d", before, app.config.Get().MaxOutputBytes)
	}

	// An empty object supplies nothing, so no field is written.
	output, isErr := call(map[string]any{})
	if isErr || !strings.HasPrefix(output, "no changes:") {
		t.Fatalf("empty settings call = isError=%v %q, want a no-changes receipt", isErr, output)
	}
}

// mode used to be a second action switch on shell. With additionalProperties
// closed, sending it is a schema rejection rather than a runtime guess.
func TestV400ShellModeIsRejectedBySchema(t *testing.T) {
	app, _, _ := testApp(t)
	server := newTestToolsServer(t, app)
	cs := contractClient(t, server)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, args := range []map[string]any{
		{"action": "exec", "cmd": "true", "mode": "bogus"},
		{"action": "argv", "command": "true", "mode": "shell"},
		{"action": "stdin", "session_id": 1, "mode": "argv"},
	} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "shell", Arguments: args})
		if err != nil {
			t.Fatalf("transport error: %v", err)
		}
		if !res.IsError || !strings.Contains(toolText(res), "additional properties") {
			t.Errorf("%v: mode was not rejected by the schema: isError=%v %s", args, res.IsError, toolText(res))
		}
	}
	// The four documented actions still pass schema validation on their own,
	// so the rejection above is the closed property set and not a missing switch.
	for _, args := range []map[string]any{
		{"action": "exec", "cmd": "true"},
		{"action": "argv", "command": "true"},
		{"action": "stdin", "session_id": 1},
		{"action": "stop", "session_id": 1},
	} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "shell", Arguments: args})
		if err != nil {
			t.Fatalf("transport error: %v", err)
		}
		if text := toolText(res); strings.Contains(text, "additional properties") {
			t.Errorf("%v: a documented action was rejected by the schema: %s", args, text)
		}
	}
}

// edit_file mode=replace is one surgical edit: a unique literal match is
// swapped, the rest of the file is untouched, and the file mode survives.
func TestV400EditFileReplace(t *testing.T) {
	app, _, _ := testApp(t)
	root := app.config.Get().WorkRoot
	path := filepath.Join(root, "replace.txt")
	if err := os.WriteFile(path, []byte("alpha\nbeta\ngamma\n"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0640); err != nil {
		t.Fatal(err)
	}
	server := newTestToolsServer(t, app)
	cs := contractClient(t, server)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	call := func(args map[string]any) (*mcp.CallToolResult, string) {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "edit_file", Arguments: args})
		if err != nil {
			t.Fatalf("transport error: %v", err)
		}
		return res, toolText(res)
	}

	res, text := call(map[string]any{"mode": "replace", "path": "replace.txt", "old_text": "beta", "new_text": "BETA"})
	if res.IsError || !strings.Contains(text, "replaced 4 bytes with 4 bytes") {
		t.Fatalf("replace failed: isError=%v %s", res.IsError, text)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "alpha\nBETA\ngamma\n" {
		t.Fatalf("replace rewrote more than the match: %q", body)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0640 {
		t.Fatalf("replace lost the file mode: %v %v", info.Mode(), err)
	}

	// An empty new_text deletes the match; the field must be present, because
	// an omitted one is an incomplete call.
	if res, text := call(map[string]any{"mode": "replace", "path": "replace.txt", "old_text": "gamma\n", "new_text": ""}); res.IsError {
		t.Fatalf("delete-by-replace failed: %s", text)
	}
	if body, _ := os.ReadFile(path); string(body) != "alpha\nBETA\n" {
		t.Fatalf("empty new_text did not delete the match: %q", body)
	}

	// Failure shapes are explicit, not silent no-ops.
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing old_text", map[string]any{"mode": "replace", "path": "replace.txt", "new_text": "x"}, "requires path and a non-empty old_text"},
		{"missing new_text", map[string]any{"mode": "replace", "path": "replace.txt", "old_text": "alpha"}, "requires new_text"},
		{"absent match", map[string]any{"mode": "replace", "path": "replace.txt", "old_text": "zeta", "new_text": "x"}, "old_text not found"},
		{"ambiguous match", map[string]any{"mode": "replace", "path": "replace.txt", "old_text": "a", "new_text": "x"}, "matched 2 times"},
		{"dry_run rejected by schema", map[string]any{"mode": "replace", "path": "replace.txt", "old_text": "alpha", "new_text": "x", "dry_run": true}, "additional properties"},
		{"patch field rejected by schema", map[string]any{"mode": "replace", "path": "replace.txt", "old_text": "alpha", "new_text": "x", "patch": "x"}, "additional properties"},
		{"patch mode rejected", map[string]any{"mode": "patch", "path": "replace.txt"}, "mode must be write or replace"},
		{"missing file", map[string]any{"mode": "replace", "path": "nope.txt", "old_text": "a", "new_text": "b"}, "does not exist"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, text := call(tc.args)
			if !res.IsError || !strings.Contains(text, tc.want) {
				t.Fatalf("want %q, got isError=%v %q", tc.want, res.IsError, text)
			}
		})
	}
	if body, _ := os.ReadFile(path); string(body) != "alpha\nBETA\n" {
		t.Fatalf("a rejected replace modified the file: %q", body)
	}
}

// A leaf symlink pointing out of work_root must never be followed by a replace.
func TestV400EditFileReplaceRefusesEscapingSymlink(t *testing.T) {
	app, _, _ := testApp(t)
	root := app.config.Get().WorkRoot
	outside := t.TempDir()
	target := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(target, []byte("SECRET\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "link.txt")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	server := newTestToolsServer(t, app)
	cs := contractClient(t, server)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "edit_file", Arguments: map[string]any{
		"mode": "replace", "path": "link.txt", "old_text": "SECRET", "new_text": "PWNED",
	}})
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("replace followed a symlink out of work_root: %s", toolText(res))
	}
	if body, _ := os.ReadFile(target); string(body) != "SECRET\n" {
		t.Fatalf("replace wrote through the symlink: %q", body)
	}
}

// A command that merely prints the words of the tail must not suppress the real
// receipt: the suppression checks match the marker line and the exact code.
func TestV400ShellTailNotSuppressedByPayload(t *testing.T) {
	app, _, _ := testApp(t)
	obj, text, res := shellTextOf(t, app, map[string]any{
		"action": "exec", "cmd": "printf '[truncated] exit code: 3'; exit 4", "yield_time_ms": 5000,
	})
	if !res.IsError || obj["exit_code"] != float64(4) {
		t.Fatalf("exit 4 lost its receipt: %v %v", res.IsError, obj)
	}
	want := "[truncated] exit code: 3\n[exit_code=4]"
	if text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
	if obj["output"] != "[truncated] exit code: 3" {
		t.Fatalf("structured output was rewritten: %q", obj["output"])
	}
}

// The edit_file description must stay compact, name every mode and omit retired
// patch grammar or dry_run wording.
func TestV400EditFileDescriptionStaysCompactAndComplete(t *testing.T) {
	_, srv, token := testApp(t)
	tools := registeredTools(t, srv, token)
	description, _ := toolByName(t, tools, "edit_file")["description"].(string)
	if len(description) > 350 {
		t.Errorf("edit_file description = %d chars, want a compact guide", len(description))
	}
	for _, mode := range []string{"write", "replace", "batch"} {
		if !strings.Contains(description, mode) {
			t.Errorf("edit_file description omits mode=%s", mode)
		}
	}
	for _, retired := range []string{"*** Begin Patch", "dry_run"} {
		if strings.Contains(description, retired) {
			t.Errorf("edit_file description still mentions retired %q", retired)
		}
	}
}

// A line of ordinary program output is not evidence of why the process stopped.
func TestShellReportsActualTimeoutAfterContextLikeOutput(t *testing.T) {
	app, _, _ := testApp(t)
	obj, text, result := shellTextOf(t, app, map[string]any{
		"action": "exec", "cmd": "printf 'data\\n\\nexit code: -1\\ncontext=printed'; sleep 5",
		"timeout_seconds": 1, "yield_time_ms": 5000,
	})
	if !result.IsError || obj["exit_code"] != float64(-1) || obj["output"] != "data\n\nexit code: -1\ncontext=printed" {
		t.Fatalf("command receipt changed: %+v", obj)
	}
	if text != "data\n\nexit code: -1\ncontext=printed\n[exit_code=-1; error=signal: killed]" {
		t.Fatalf("lost the actual termination reason: %q", text)
	}
}

// A partial match in the payload must not suppress the command's exit code.
func TestV400ExecExitReceiptNotSuppressedByPayload(t *testing.T) {
	app, _, _ := testApp(t)

	// The phrase is present, but not as the trailing receipt, and the process
	// really exits 1: the tag must still be appended.
	obj, text, res := shellTextOf(t, app, map[string]any{
		"action": "exec", "cmd": "printf '\n\nexit code: 10'; exit 1", "yield_time_ms": 5000,
	})
	if !res.IsError || obj["exit_code"] != float64(1) {
		t.Fatalf("exit 1 lost its receipt: %v %v", res.IsError, obj)
	}
	if want := "\n\nexit code: 10\n[exit_code=1]"; text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}

	// A trailing receipt for another code, or a receipt with more output after
	// it, is not this exit's receipt either.
	for _, tc := range []struct {
		name string
		cmd  string
		code int
		want string
	}{
		{"other code then more output", "printf '\n\nexit code: 4\nmore'; exit 4", 4, "\n\nexit code: 4\nmore\n[exit_code=4]"},
		{"receipt mid-payload", "printf '\n\nexit code: 4\nthen'; exit 4", 4, "\n\nexit code: 4\nthen\n[exit_code=4]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj, text, res := shellTextOf(t, app, map[string]any{"action": "exec", "cmd": tc.cmd, "yield_time_ms": 5000})
			if !res.IsError || obj["exit_code"] != float64(tc.code) {
				t.Fatalf("exit %d lost its receipt: %v %v", tc.code, res.IsError, obj)
			}
			if text != tc.want {
				t.Fatalf("text = %q, want %q", text, tc.want)
			}
		})
	}

	// The real trailing receipt still suppresses the duplicate, including when
	// the exec output happens to end exactly like tools_exec.go's own tail.
	_, text, _ = shellTextOf(t, app, map[string]any{
		"action": "exec", "cmd": "printf 'done\n\nexit code: 4'; exit 4", "yield_time_ms": 5000,
	})
	if text != "done\n\nexit code: 4" {
		t.Fatalf("trailing receipt was duplicated: %q", text)
	}

	// A timed-out argv command already carries "\n\nexit code: -1" plus its
	// reason, so the middleware must not append a second receipt.
	obj, text, res = shellTextOf(t, app, map[string]any{
		"action": "argv", "command": "sleep", "args": []string{"5"}, "timeout_seconds": 1,
	})
	if !res.IsError || obj["exit_code"] != float64(-1) {
		t.Fatalf("timeout lost its receipt: %v %v", res.IsError, obj)
	}
	if got := strings.Count(text, "exit code: -1"); got != 1 {
		t.Fatalf("timeout text = %q, want exactly one exit receipt, got %d", text, got)
	}
	if strings.Contains(text, "[exit_code=") {
		t.Fatalf("timeout text grew a duplicate receipt: %q", text)
	}
	if !strings.Contains(text, "context=") {
		t.Fatalf("timeout text lost its reason: %q", text)
	}

	// A yielding exec that later finishes non-zero through a stdin poll must
	// report the code: the poll's text is just the drained output, no receipt.
	obj, text, _ = shellTextOf(t, app, map[string]any{"action": "exec", "cmd": "sleep 1; exit 7", "yield_time_ms": 50})
	id, _ := obj["session_id"].(float64)
	if id == 0 {
		t.Fatalf("yielding exec returned no session handle: %v", obj)
	}
	obj, text, res = shellTextOf(t, app, map[string]any{"action": "stdin", "session_id": int64(id), "yield_time_ms": 5000})
	if !res.IsError || obj["exit_code"] != float64(7) {
		t.Fatalf("stdin poll lost the exit receipt: %v %v", res.IsError, obj)
	}
	if text != "[exit_code=7]" {
		t.Fatalf("stdin poll text = %q, want just the code tag", text)
	}
}

// shell.args is the one array property a strict host still sees: jsonschema-go
// would otherwise emit the nullable ["null", "array"] union that Gemini Web
// downgrades to {}. The published schema must carry one plain array type with a
// string item and its description, consistent with settings.bootstrap_files.
func TestV400ShellArgsSchemaIsPlainArray(t *testing.T) {
	_, srv, token := testApp(t)
	tools := registeredTools(t, srv, token)
	schema, ok := toolByName(t, tools, "shell")["inputSchema"].(map[string]any)
	if !ok {
		t.Fatal("shell: no inputSchema")
	}
	props, _ := schema["properties"].(map[string]any)
	args, ok := props["args"].(map[string]any)
	if !ok {
		t.Fatalf("shell.args is not an object property: %v", props["args"])
	}
	kind, isString := args["type"].(string)
	if !isString {
		t.Fatalf("shell.args type is not a plain string (got %T %v): a nullable union downgrades to {}", args["type"], args["type"])
	}
	if kind != "array" {
		t.Fatalf("shell.args type = %q, want array", kind)
	}
	items, ok := args["items"].(map[string]any)
	if !ok {
		t.Fatalf("shell.args has no items object: %v", args)
	}
	if items["type"] != "string" {
		t.Errorf("shell.args items.type = %v, want string", items["type"])
	}
	if description, _ := args["description"].(string); strings.TrimSpace(description) == "" {
		t.Error("shell.args has no description")
	}
}

// An overlapping match (aa inside aaa) is ambiguous just like a repeated one:
// the replace must be refused and the file left byte-for-byte untouched.
func TestV400EditFileReplaceRejectsOverlappingMatch(t *testing.T) {
	app, _, _ := testApp(t)
	root := app.config.Get().WorkRoot
	path := filepath.Join(root, "overlap.txt")
	if err := os.WriteFile(path, []byte("aaa"), 0640); err != nil {
		t.Fatal(err)
	}
	cs := contractClient(t, newTestToolsServer(t, app))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "edit_file", Arguments: map[string]any{
		"mode": "replace", "path": "overlap.txt", "old_text": "aa", "new_text": "b",
	}})
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("overlapping match was replaced: %s", toolText(res))
	}
	text := toolText(res)
	if !strings.Contains(text, "overlapping") && !strings.Contains(text, "matched") {
		t.Fatalf("overlap rejection is not explicit: %q", text)
	}
	if body, _ := os.ReadFile(path); string(body) != "aaa" {
		t.Fatalf("a rejected overlapping replace modified the file: %q", body)
	}
}

// A parent-directory symlink pointing outside work_root must never redirect a
// replace: the pinned parent refuses the escape and the outside file is intact.
func TestV400EditFileReplaceRefusesParentDirSymlinkEscape(t *testing.T) {
	app, _, _ := testApp(t)
	root := app.config.Get().WorkRoot
	outside := t.TempDir()
	target := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(target, []byte("SECRET\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "dir_link")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	cs := contractClient(t, newTestToolsServer(t, app))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "edit_file", Arguments: map[string]any{
		"mode": "replace", "path": "dir_link/secret.txt", "old_text": "SECRET", "new_text": "PWNED",
	}})
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("replace followed a parent-directory symlink out of work_root: %s", toolText(res))
	}
	if body, _ := os.ReadFile(target); string(body) != "SECRET\n" {
		t.Fatalf("replace wrote through the parent symlink: %q", body)
	}
}

// A non-standard failure reason is never suppressed. An action=exec command can
// print its own "\n\nexit code: -1" tail and then be killed, so the plain
// trailing-receipt check alone would drop the one word distinguishing a signal
// from a self-inflicted exit. The reason must still ride with the code.
func TestV400ShellTextNeverSuppressesSignalReason(t *testing.T) {
	got := CommandOutput{Output: "out\n\nexit code: -1", Finished: true, ExitCode: -1, Error: "signal: killed"}.displayText()
	const want = "[exit_code=-1; error=signal: killed]"
	if !strings.HasSuffix(got, want) {
		t.Fatalf("signal reason was suppressed: %q", got)
	}
	if strings.Count(got, want) != 1 {
		t.Fatalf("signal reason duplicated: %q", got)
	}
}

// Every advertised tool schema must be host-safe: no property anywhere carries
// a []any type union such as ["null", "array"] that a strict host downgrades to
// {}. Each property either has one plain JSON string type, or omits type only
// for file_transfer.file, the documented string-or-object any union.
func TestV400AllToolSchemasHaveNoNullableTypeUnions(t *testing.T) {
	_, srv, token := testApp(t)
	tools := registeredTools(t, srv, token)
	if len(tools) != 10 {
		t.Fatalf("registered tools = %d, want the 10-tool core surface", len(tools))
	}
	var walk func(toolName, path string, schema map[string]any)
	walk = func(toolName, path string, schema map[string]any) {
		props, ok := schema["properties"].(map[string]any)
		if !ok {
			return
		}
		for name, raw := range props {
			field, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			propPath := path + "." + name
			if typeVal, hasType := field["type"]; hasType {
				if _, isString := typeVal.(string); !isString {
					t.Errorf("%s%s type is a non-string union (%T %v)", toolName, propPath, typeVal, typeVal)
				}
			} else if !(toolName == "file_transfer" && name == "file") {
				t.Errorf("%s%s omits type entirely: %v", toolName, propPath, field)
			}
			if items, ok := field["items"].(map[string]any); ok {
				walk(toolName, propPath+"[]", items)
			}
			walk(toolName, propPath, field)
		}
	}
	for _, tool := range tools {
		name, _ := tool["name"].(string)
		schema, ok := tool["inputSchema"].(map[string]any)
		if !ok {
			t.Errorf("%s: no inputSchema object", name)
			continue
		}
		walk(name, "", schema)
	}
}

// A payload that prints "\ncontext=" mid-stream must not spoof the argv tail's
// trailing context receipt: only the real trailing receipt may suppress the
// signal reason, and a genuine trailing context line must not be duplicated.
func TestV400ShellTextMidPayloadContextCannotSuppressSignalReason(t *testing.T) {
	got := CommandOutput{Output: "out\ncontext=fake\n\nexit code: -1", Finished: true, ExitCode: -1, Error: "signal: killed"}.displayText()
	const want = "[exit_code=-1; error=signal: killed]"
	if !strings.HasSuffix(got, want) {
		t.Fatalf("mid-payload context spoofed the tail: %q, want suffix %q", got, want)
	}

	legit := CommandOutput{Output: "out\n\nexit code: -1\ncontext=context deadline exceeded", Finished: true, ExitCode: -1, Error: "context deadline exceeded"}.displayText()
	if strings.Contains(legit, "[exit_code=-1") {
		t.Fatalf("real trailing context receipt was duplicated: %q", legit)
	}
}

// find(mode=list) is a raw single-level listing with no pattern to match, so a
// supplied pattern is a loud error that redirects to mode=glob rather than a
// silently ignored argument.
func TestV400FindListRejectsPattern(t *testing.T) {
	app, _, _ := testApp(t)
	server := newTestToolsServer(t, app)
	cs := contractClient(t, server)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "find", Arguments: map[string]any{"mode": "list", "pattern": "*.go"}})
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if !res.IsError || !strings.Contains(toolText(res), "does not take pattern") {
		t.Fatalf("find mode=list with pattern = isError=%v %q, want a does-not-take-pattern error", res.IsError, toolText(res))
	}
}
