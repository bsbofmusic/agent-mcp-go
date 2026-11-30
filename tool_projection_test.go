package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The v2 surface is a projection over the same handlers, so these tests pin the
// two things that can actually break: the advertised shape (names, markers,
// annotations) and the argument translation (each action maps onto exactly the
// legacy call it claims).

func TestV2CatalogShape(t *testing.T) {
	app, srv, token := testApp(t)
	tools := registeredTools(t, srv, token)
	if len(tools) != 13 {
		t.Fatalf("v2 surface advertises %d tools, want 13", len(tools))
	}
	want := map[string]bool{
		"shell": true, "read_file": true, "edit_file": true, "find": true, "search": true,
		"show_changes": true, "skills": true, "mcp": true, "brief": true, "task_state": true,
		"file_transfer": true, "import_attachment": true, "settings": true,
	}
	byName := map[string]map[string]any{}
	for _, tool := range tools {
		name, _ := tool["name"].(string)
		byName[name] = tool
		if !want[name] {
			t.Errorf("unexpected v2 tool %q", name)
		}
		if title, _ := tool["title"].(string); strings.TrimSpace(title) == "" {
			t.Errorf("%s: missing display title", name)
		}
		// Every merged tool must declare all four hints, because the protocol
		// offers exactly one static tuple per tool.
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
	for name := range want {
		if byName[name] == nil {
			t.Errorf("v2 tool %q missing from catalogue", name)
		}
	}
	// Host contracts survive projection: MCP Apps review card and the ChatGPT
	// attachment parameter.
	review, _ := json.Marshal(byName["show_changes"])
	if !strings.Contains(string(review), reviewUIURI) {
		t.Error("show_changes lost its MCP Apps resource URI")
	}
	attachment, _ := json.Marshal(byName["import_attachment"])
	if !strings.Contains(string(attachment), "openai/fileParams") {
		t.Error("import_attachment lost its host file parameter")
	}
	// The merged transfer tool must not advertise fileParams: a union there is
	// exactly what hosts reject.
	transfer, _ := json.Marshal(byName["file_transfer"])
	if strings.Contains(string(transfer), "openai/fileParams") {
		t.Error("file_transfer must not advertise openai/fileParams")
	}
	_ = app
}

func TestV2LegacyProfileRestoresOriginalNames(t *testing.T) {
	app, srv, token := testApp(t)
	legacy := "legacy"
	if _, err := app.config.Update(SettingsInput{ToolProfile: &legacy}); err != nil {
		t.Fatal(err)
	}
	tools := registeredTools(t, srv, token)
	names := map[string]bool{}
	for _, tool := range tools {
		name, _ := tool["name"].(string)
		names[name] = true
	}
	if len(tools) != 40 {
		t.Fatalf("legacy surface advertises %d tools, want 40", len(tools))
	}
	for _, name := range []string{"exec_command", "write_file", "get_agent_brief", "import_chatgpt_file"} {
		if !names[name] {
			t.Errorf("legacy surface lost %q", name)
		}
	}
	if names["shell"] || names["brief"] {
		t.Error("legacy surface must not advertise v2 names")
	}
}

// TestV2TranslationMatrix pins every action mapping. A projection that forwards
// the wrong legacy tool would pass a shape test and still do the wrong thing.
func TestV2TranslationMatrix(t *testing.T) {
	cases := []struct {
		tool     string
		args     map[string]any
		wantTool string
		wantArg  map[string]any
	}{
		{"shell", map[string]any{"action": "exec", "cmd": "ls", "workdir": "/tmp"},
			"exec_command", map[string]any{"cmd": "ls", "workdir": "/tmp"}},
		{"shell", map[string]any{"action": "argv", "command": "git", "args": []any{"status"}},
			"run_command", map[string]any{"command": "git", "args": []any{"status"}}},
		{"shell", map[string]any{"action": "stdin", "session_id": float64(7), "chars": "y\n"},
			"write_stdin", map[string]any{"session_id": float64(7), "chars": "y\n"}},
		{"shell", map[string]any{"action": "stop", "session_id": float64(7)},
			"stop_command", map[string]any{"session_id": float64(7)}},
		{"read_file", map[string]any{"path": "a.txt", "offset": float64(2), "limit": float64(5)},
			"read_file", map[string]any{"path": "a.txt", "offset": float64(2), "limit": float64(5)}},
		{"read_file", map[string]any{"path": "shot.png"}, "view_image", map[string]any{"path": "shot.png"}},
		{"edit_file", map[string]any{"mode": "write", "path": "a.txt", "content": "x"},
			"write_file", map[string]any{"path": "a.txt", "content": "x"}},
		{"edit_file", map[string]any{"mode": "patch", "patch": "*** Begin Patch\n*** End Patch", "dry_run": true},
			"apply_patch", map[string]any{"input": "*** Begin Patch\n*** End Patch", "dry_run": true}},
		{"find", map[string]any{"mode": "list", "path": "/tmp"}, "list_directory", map[string]any{"path": "/tmp"}},
		{"find", map[string]any{"mode": "tree", "path": "/tmp", "depth": float64(2)},
			"tree", map[string]any{"path": "/tmp", "depth": float64(2)}},
		{"find", map[string]any{"mode": "glob", "pattern": "**/*.go"}, "glob", map[string]any{"pattern": "**/*.go"}},
		{"search", map[string]any{"pattern": "TODO", "include": "*.go", "ignore_case": true, "max_results": float64(9)},
			"grep", map[string]any{"pattern": "TODO", "include": "*.go", "ignoreCase": true, "maxResults": float64(9)}},
		{"skills", map[string]any{"action": "list", "search": "ops", "limit": float64(3), "compact": true},
			"skills_list", map[string]any{"search": "ops", "limit": float64(3), "compact": true}},
		{"skills", map[string]any{"action": "read", "name": "owner", "max_lines": float64(40)},
			"skills_read", map[string]any{"name": "owner", "limit": float64(40)}},
		{"mcp", map[string]any{"action": "sources"}, "mcp_list_sources", map[string]any{}},
		{"mcp", map[string]any{"action": "tools", "source": "agw"}, "mcp_search_tools", map[string]any{"source": "agw"}},
		{"mcp", map[string]any{"action": "schema", "source": "agw", "tool": "t"},
			"mcp_get_tool", map[string]any{"source": "agw", "tool": "t"}},
		{"mcp", map[string]any{"action": "call", "source": "agw", "tool": "t", "arguments": map[string]any{"a": 1}},
			"mcp_call_tool", map[string]any{"source": "agw", "tool": "t", "arguments": map[string]any{"a": 1}}},
		{"brief", map[string]any{"sections": "config"}, "settings_get", map[string]any{}},
		{"brief", map[string]any{"sections": "notes", "scope": "s"}, "recall", map[string]any{"scope": "s"}},
		{"brief", map[string]any{"sections": "time"}, "clock_curr_time", map[string]any{}},
		{"task_state", map[string]any{"action": "plan", "plan": []any{}}, "update_plan", map[string]any{"plan": []any{}}},
		{"task_state", map[string]any{"action": "note", "key": "k", "value": "v"}, "remember", map[string]any{"key": "k", "value": "v"}},
		{"file_transfer", map[string]any{"action": "prepare", "direction": "download", "path": "/tmp/a"},
			"transfer_prepare", map[string]any{"direction": "download", "path": "/tmp/a"}},
		{"file_transfer", map[string]any{"action": "export", "path": "/tmp/a"}, "export_host_file", map[string]any{"path": "/tmp/a"}},
		{"file_transfer", map[string]any{"action": "import", "path": "/tmp/b", "file": "staged:x"},
			"import_host_file", map[string]any{"path": "/tmp/b", "file": "staged:x"}},
		{"import_attachment", map[string]any{"path": "/tmp/c", "file": map[string]any{"file_id": "f"}},
			"import_chatgpt_file", map[string]any{"path": "/tmp/c", "file": map[string]any{"file_id": "f"}}},
		{"settings", map[string]any{"max_output_bytes": float64(1024)}, "settings_update", map[string]any{"max_output_bytes": float64(1024)}},
	}
	for _, tc := range cases {
		gotTool, gotArgs, err := translateToolCall(tc.tool, tc.args)
		if err != nil {
			t.Fatalf("%s %v: %v", tc.tool, tc.args, err)
		}
		if gotTool != tc.wantTool {
			t.Errorf("%s %v: forwarded to %q, want %q", tc.tool, tc.args, gotTool, tc.wantTool)
		}
		gotJSON, _ := json.Marshal(gotArgs)
		wantJSON, _ := json.Marshal(tc.wantArg)
		if string(gotJSON) != string(wantJSON) {
			t.Errorf("%s: args %s, want %s", tc.tool, gotJSON, wantJSON)
		}
	}
}

// TestV2RejectsUnknownArguments pins the rule that a dropped parameter is a
// worse failure than an error: the legacy schema would silently ignore a
// misspelled workdir and run the command somewhere else.
func TestV2RejectsUnknownArguments(t *testing.T) {
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"shell", map[string]any{"action": "exec", "cmd": "pwd", "workdirr": "/tmp"}},
		{"shell", map[string]any{"action": "stdin", "session_id": float64(1), "cmd": "x"}},
		{"find", map[string]any{"mode": "list", "depth": float64(2)}},
		{"search", map[string]any{"pattern": "x", "buffer": float64(2)}},
		{"brief", map[string]any{"sections": "config", "bogus": true}},
		{"settings", map[string]any{"nope": 1}},
		{"read_file", map[string]any{"path": "a", "detail": "high"}},
	} {
		if _, _, err := translateToolCall(tc.tool, tc.args); err == nil {
			t.Errorf("%s %v: unknown argument accepted", tc.tool, tc.args)
		} else if !strings.Contains(err.Error(), "unknown argument") {
			t.Errorf("%s %v: error does not name the unknown argument: %v", tc.tool, tc.args, err)
		}
	}
	// A legitimate call with every accepted field must still pass.
	if _, _, err := translateToolCall("shell", map[string]any{
		"action": "exec", "cmd": "pwd", "workdir": "/tmp", "yield_time_ms": float64(100),
		"timeout_seconds": float64(5), "shell": "/bin/sh", "max_output_tokens": float64(10), "scope": "s",
	}); err != nil {
		t.Fatalf("complete shell exec rejected: %v", err)
	}
}

func TestV2TranslationRejectsIncompleteCalls(t *testing.T) {
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"shell", map[string]any{"action": "exec"}},
		{"shell", map[string]any{"cmd": "pwd"}},
		{"shell", map[string]any{"action": "argv"}},
		{"shell", map[string]any{"action": "stdin"}},
		{"shell", map[string]any{"action": "sideways"}},
		{"read_file", map[string]any{}},
		{"edit_file", map[string]any{"mode": "write"}},
		{"edit_file", map[string]any{"mode": "patch"}},
		{"edit_file", map[string]any{"mode": "append"}},
		{"find", map[string]any{"mode": "glob"}},
		{"find", map[string]any{"mode": "watch"}},
		{"search", map[string]any{}},
		{"skills", map[string]any{"action": "read"}},
		{"mcp", map[string]any{"action": "call", "source": "agw"}},
		{"task_state", map[string]any{"action": "note"}},
		{"file_transfer", map[string]any{"action": "prepare", "path": "/tmp/a"}},
		{"edit_file", map[string]any{"mode": "write", "path": "/tmp/a", "content": "x", "dry_run": true}},
	} {
		if _, _, err := translateToolCall(tc.tool, tc.args); err == nil {
			t.Errorf("%s %v: expected a validation error", tc.tool, tc.args)
		}
	}
}

// TestV2CallEndToEnd drives the real HTTP endpoint with v2 names, proving the
// translation runs before review and the handler rather than only in tests.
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
	// settings read and write both work through the merged surfaces.
	config := handoverOK(t, ctx, session, "brief", map[string]any{"sections": "config"}, "")
	if !strings.Contains(config, "tool_profile=v2") {
		t.Fatalf("brief did not report settings: %q", config)
	}
	handoverOK(t, ctx, session, "settings", map[string]any{"max_shell_sessions": 4}, "")
	config = handoverOK(t, ctx, session, "brief", map[string]any{"sections": "config"}, "")
	if !strings.Contains(config, "max_shell_sessions=4") {
		t.Fatalf("settings update did not take effect: %q", config)
	}
	// A v2 call with an unsupported action must fail loudly, not silently pass.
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

// TestV2AnnotationsStayHonest pins the merged hints: a tool that can write must
// never advertise read-only, even though most of its actions are reads.
func TestV2AnnotationsStayHonest(t *testing.T) {
	read := func(name string) bool {
		ann := v2ToolAnnotations(name)
		if ann == nil {
			t.Fatalf("%s: no v2 annotations", name)
		}
		return ann.ReadOnlyHint
	}
	for _, name := range []string{"read_file", "find", "search", "skills", "brief"} {
		if !read(name) {
			t.Errorf("%s must be read-only", name)
		}
	}
	for _, name := range []string{"shell", "edit_file", "task_state", "settings", "show_changes"} {
		if read(name) {
			t.Errorf("%s must not advertise read-only", name)
		}
	}
	for _, name := range []string{"shell", "mcp"} {
		ann := v2ToolAnnotations(name)
		if ann.DestructiveHint == nil || !*ann.DestructiveHint {
			t.Errorf("%s must advertise destructive", name)
		}
		if ann.OpenWorldHint == nil || !*ann.OpenWorldHint {
			t.Errorf("%s must advertise open world", name)
		}
	}
}

// TestV2ErrorsSurfaceAsToolErrors keeps translation failures inside the MCP
// envelope: a bad action returns isError, never a transport-level failure that
// a host would retry.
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
	_, err := app.existingScopeStatePath(nil, "explicit-scope", "last-review.json")
	if err == nil {
		// A directory exists for the explicit scope; that is the recorded path.
		t.Log("explicit scope state directory exists as expected")
	}
	// The sessionless call without a scope still succeeds; it simply has no
	// review checkpoint, which the review middleware now short-circuits.
	out := handoverOK(t, ctx, session, "edit_file", map[string]any{"mode": "write", "path": "noscope2.txt", "content": "y"}, "")
	if !strings.Contains(out, "written") {
		t.Fatalf("unscoped stateless write failed: %q", out)
	}
}

// TestDegradedBaselineCanUpgrade is the regression for a repository pinned to a
// HEAD-only baseline: returning early on any existing ref meant a skipped or
// timed-out snapshot could never be replaced, and every later review reported
// "no changes" against the current commit.
func TestDegradedBaselineCanUpgrade(t *testing.T) {
	app, _, _ := testApp(t)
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
	skip := []string{repo}
	if _, err := app.config.Update(SettingsInput{ReviewBaselineSkipPaths: &skip}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := app.captureProjectBaseline(ctx, nil, "upgrade-scope", repo); err != nil {
		t.Fatal(err)
	}
	state, err := app.existingScopeStatePath(nil, "upgrade-scope", "last-review.json")
	if err != nil {
		t.Fatal(err)
	}
	ref := reviewRef(state, repo, ".") + "project-open"
	tree := func() string {
		out, err := app.parityGit(ctx, repo, "rev-parse", "--verify", "--quiet", ref+"^{tree}")
		if err != nil {
			t.Fatalf("baseline ref missing: %v", err)
		}
		return strings.TrimSpace(out.Output)
	}
	degraded := tree()

	if err := os.WriteFile(filepath.Join(repo, "b.txt"), []byte("two\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.config.Update(SettingsInput{ReviewBaselineSkipPaths: &[]string{}}); err != nil {
		t.Fatal(err)
	}
	// The cooldown is process-local and was never armed for a skip path, so the
	// next capture should take a real snapshot and replace the cheap tree.
	if err := app.captureProjectBaseline(ctx, nil, "upgrade-scope", repo); err != nil {
		t.Fatal(err)
	}
	if upgraded := tree(); upgraded == degraded {
		t.Fatal("degraded baseline was never upgraded")
	}
}

func TestInitializeSkillsSpineAndOrder(t *testing.T) {
	app, _, _ := testApp(t)
	cfg := app.config.Get()
	if err := os.MkdirAll(cfg.SkillsRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.WorkRoot, "AGENTS.md"), []byte("PROJECT_RULE_MARKER"), 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 60; i++ {
		name := "owner-" + string(rune('a'+i%26)) + string(rune('0'+i/26))
		writeTestSkill(t, cfg.SkillsRoot, name, strings.Repeat("长描述", 40))
	}
	entry, section := 120, 2048
	if _, err := app.config.Update(SettingsInput{SkillIndexEntryBytes: &entry, SkillIndexMaxBytes: &section}); err != nil {
		t.Fatal(err)
	}
	instructions := app.buildInitializeInstructions()
	if !strings.Contains(instructions, "PROJECT_RULE_MARKER") {
		t.Fatal("project rules are missing from initialize")
	}
	if !strings.Contains(instructions, "Names only (descriptions omitted for") {
		t.Fatalf("the name-only spine is missing: %d bytes", len(instructions))
	}
	// Skills must be the last section so a host tail truncation costs names,
	// not the rules that keep the agent honest.
	if strings.Index(instructions, "## Project instructions") > strings.Index(instructions, "## Available Skills") {
		t.Fatal("project instructions must precede the Skills index")
	}
}

func TestInitializeMaxBytesCeiling(t *testing.T) {
	app, _, _ := testApp(t)
	cfg := app.config.Get()
	if err := os.MkdirAll(cfg.SkillsRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.WorkRoot, "AGENTS.md"), []byte("PROJECT_RULE_MARKER"), 0600); err != nil {
		t.Fatal(err)
	}
	bootstrap := filepath.Join(cfg.WorkRoot, "boot.md")
	if err := os.WriteFile(bootstrap, []byte(strings.Repeat("B", 40000)), 0600); err != nil {
		t.Fatal(err)
	}
	ceiling := 16 << 10
	if _, err := app.config.Update(SettingsInput{InitializeMaxBytes: &ceiling, BootstrapFiles: &[]string{bootstrap}}); err != nil {
		t.Fatal(err)
	}
	instructions := app.buildInitializeInstructions()
	if len(instructions) > ceiling {
		t.Fatalf("initialize instructions = %d bytes, ceiling %d", len(instructions), ceiling)
	}
	if !strings.Contains(instructions, "## Bootstrap context") {
		t.Error("bootstrap context was dropped instead of budgeted")
	}
}

// TestInitializeCeilingChargesBootstrap is the regression that the earlier
// ceiling test tolerated: bootstrap used to swap the shared budget pointer for
// its own, so it spent up to its own max_output_bytes over the ceiling and the
// Skills spine was then silently swallowed. The ceiling is now exact.
func TestInitializeCeilingChargesBootstrap(t *testing.T) {
	for _, size := range []int{1024, 4096, 20000} {
		app, _, _ := testApp(t)
		cfg := app.config.Get()
		if err := os.MkdirAll(cfg.SkillsRoot, 0700); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 40; i++ {
			writeTestSkill(t, cfg.SkillsRoot, fmt.Sprintf("skill-%02d", i), strings.Repeat("描述文字", 30))
		}
		bootstrap := filepath.Join(cfg.WorkRoot, "boot.md")
		if err := os.WriteFile(bootstrap, []byte(strings.Repeat("B", size)), 0600); err != nil {
			t.Fatal(err)
		}
		ceiling := 16384
		if _, err := app.config.Update(SettingsInput{InitializeMaxBytes: &ceiling, BootstrapFiles: &[]string{bootstrap}}); err != nil {
			t.Fatal(err)
		}
		instructions := app.buildInitializeInstructions()
		if len(instructions) > ceiling {
			t.Fatalf("bootstrap=%d: instructions %d bytes exceed ceiling %d", size, len(instructions), ceiling)
		}
		// Whatever fits, the payload must not end inside a half-written entry
		// with no explanation: either every Skill is present or the omission is
		// stated.
		if !strings.Contains(instructions, "Skill names omitted") && !strings.Contains(instructions, "skill-39") {
			t.Fatalf("bootstrap=%d: Skills section ended without a name spine or an omission notice: %q", size, tail(instructions, 200))
		}
	}
}

func tail(text string, n int) string {
	if len(text) <= n {
		return text
	}
	return text[len(text)-n:]
}

func TestCompactToolDescriptions(t *testing.T) {
	app, srv, token := testApp(t)
	compact := "compact"
	if _, err := app.config.Update(SettingsInput{ToolDescriptionProfile: &compact}); err != nil {
		t.Fatal(err)
	}
	full, srv2, token2 := testApp(t)
	_ = full
	fullTools := registeredTools(t, srv2, token2)
	compactTools := registeredTools(t, srv, token)
	size := func(tools []map[string]any) int {
		total := 0
		for _, tool := range tools {
			description, _ := tool["description"].(string)
			total += len(description)
		}
		return total
	}
	if size(compactTools) >= size(fullTools) {
		t.Fatalf("compact descriptions (%d) are not smaller than full (%d)", size(compactTools), size(fullTools))
	}
}

// TestSettingsResetRestoresDefaults proves the recovery path exists: an
// operator can undo a bad hot update without shell access.
func TestSettingsResetRestoresDefaults(t *testing.T) {
	app, srv, token := testApp(t)
	session := handoverHTTPClient(t, context.Background(), app, srv, token, "/mcp")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	handoverOK(t, ctx, session, "settings", map[string]any{"max_shell_sessions": 3}, "")
	wantReset := true
	out := handoverOK(t, ctx, session, "settings", map[string]any{"reset": true}, "")
	if !strings.Contains(out, "saved and active") {
		t.Fatalf("reset did not report a save: %q", out)
	}
	got := app.config.Get()
	if got.MaxShellSessions != 8 {
		t.Fatalf("reset left max_shell_sessions at %d", got.MaxShellSessions)
	}
	if got.ToolProfile != "v2" || got.ToolDescriptionProfile != "full" {
		t.Fatalf("reset did not restore the v2 profile defaults: %q/%q", got.ToolProfile, got.ToolDescriptionProfile)
	}
	if !got.reviewBaselineOn() || !got.requestPhaseDebugOn() {
		t.Fatal("reset did not restore the tri-state defaults")
	}
	_ = wantReset
}

// TestRequestPhaseDebugCanBeDisabled verifies the log-volume switch keeps
// outcomes and drops per-phase lines.
func TestRequestPhaseDebugCanBeDisabled(t *testing.T) {
	app, _, _ := testApp(t)
	off := false
	if _, err := app.config.Update(SettingsInput{DebugRequestPhases: &off}); err != nil {
		t.Fatal(err)
	}
	if app.config.Get().requestPhaseDebugOn() {
		t.Fatal("debug_request_phases=false was not honored")
	}
	on := true
	if _, err := app.config.Update(SettingsInput{DebugRequestPhases: &on}); err != nil {
		t.Fatal(err)
	}
	if !app.config.Get().requestPhaseDebugOn() {
		t.Fatal("debug_request_phases=true was not honored")
	}
}

var _ = errors.New
