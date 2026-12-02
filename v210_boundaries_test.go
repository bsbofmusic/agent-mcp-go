package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Boundary regressions fixed in v2.1.0. Each test drives the public tool
// through the same contract middleware the binary installs.

func callTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: transport error: %v", name, err)
	}
	return res
}

func TestReadFileRefusesBinaryContent(t *testing.T) {
	app, _, _ := testApp(t)
	root := app.config.Get().WorkRoot
	cs := contractToolsClient(t, app)
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for name, data := range map[string][]byte{
		"nul.txt":     []byte("header\x00payload\n"),
		"control.dat": []byte(strings.Repeat("\x01\x02\x03\x04\x05\x06\x07\x0e", 64)),
	} {
		res := callTool(t, cs, "read_file", map[string]any{"path": write(name, data)})
		if text := toolText(res); !res.IsError || !strings.Contains(text, "binary") || !strings.Contains(text, "file_transfer") {
			t.Errorf("%s: binary content read as text: error=%t %q", name, res.IsError, text)
		}
	}
	// Tabs, CR, form feeds, ANSI colour escapes, UTF-8 and a stray control
	// byte inside real text all remain text.
	text := "col\tvalue\r\n\x1b[31mred\x1b[0m\fpage\nhéllo 世界\n" + strings.Repeat("plain line\n", 20) + "bell\x07\n"
	res := callTool(t, cs, "read_file", map[string]any{"path": write("text.log", []byte(text))})
	if out := toolText(res); res.IsError || !strings.Contains(out, "世界") || !strings.Contains(out, "red") || !strings.Contains(out, "bell") {
		t.Fatalf("text file refused or mangled: error=%t %q", res.IsError, out)
	}
	if res := callTool(t, cs, "read_file", map[string]any{"path": write("empty.txt", nil)}); res.IsError {
		t.Fatalf("empty file refused: %s", toolText(res))
	}
}

func TestEditFileWriteDistinguishesMissingFromEmptyContent(t *testing.T) {
	app, _, _ := testApp(t)
	root := app.config.Get().WorkRoot
	cs := contractToolsClient(t, app)
	existing := filepath.Join(root, "truncate.txt")
	if err := os.WriteFile(existing, []byte("old content\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{existing, filepath.Join(root, "fresh-empty.txt")} {
		res := callTool(t, cs, "edit_file", map[string]any{"mode": "write", "path": path, "content": ""})
		if res.IsError || !strings.Contains(toolText(res), "written 0 bytes") {
			t.Fatalf("explicit empty content refused for %s: %s", path, toolText(res))
		}
		if info, err := os.Stat(path); err != nil || info.Size() != 0 {
			t.Fatalf("%s is not an empty file: %v %v", path, info, err)
		}
	}
	missing := filepath.Join(root, "missing-content.txt")
	res := callTool(t, cs, "edit_file", map[string]any{"mode": "write", "path": missing})
	if !res.IsError || !strings.Contains(toolText(res), "requires path and content") {
		t.Fatalf("omitted content accepted: %s", toolText(res))
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("omitted content created a file: %v", err)
	}
	// A JSON null must never be read as "" and truncate a file: a host that
	// nulls an optional field would otherwise wipe it.
	keep := filepath.Join(root, "null-content.txt")
	if err := os.WriteFile(keep, []byte("keep me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if res := callTool(t, cs, "edit_file", map[string]any{"mode": "write", "path": keep, "content": nil}); !res.IsError {
		t.Fatalf("null content accepted: %s", toolText(res))
	}
	if raw, err := os.ReadFile(keep); err != nil || string(raw) != "keep me\n" {
		t.Fatalf("null content changed the file: %q %v", raw, err)
	}
	// The published schema keeps content a plain string: null is not a value
	// the handler accepts, so the schema does not advertise it.
	listed, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		if tool.Name != "edit_file" {
			continue
		}
		props, _ := contractJSON(t, tool.InputSchema)["properties"].(map[string]any)
		content, _ := props["content"].(map[string]any)
		if content["type"] != "string" {
			t.Fatalf("edit_file content schema = %v, want type string", content)
		}
	}
}

func TestBriefRejectsUnknownSections(t *testing.T) {
	app, _, _ := testApp(t)
	cs := contractToolsClient(t, app)
	res := callTool(t, cs, "brief", map[string]any{"sections": "bogus-section"})
	text := toolText(res)
	if !res.IsError || !strings.Contains(text, "bogus-section") {
		t.Fatalf("unknown section accepted: error=%t %q", res.IsError, text)
	}
	for _, legal := range []string{"identity", "skills", "project", "bootstrap", "config", "time"} {
		if !strings.Contains(text, legal) {
			t.Errorf("error does not list legal section %q: %s", legal, text)
		}
	}
	if res := callTool(t, cs, "brief", map[string]any{"sections": " , ,"}); !res.IsError || !strings.Contains(toolText(res), "names no section") {
		t.Fatalf("a sections list naming nothing returned %q instead of an error", toolText(res))
	}
	if res := callTool(t, cs, "brief", map[string]any{"sections": "time", "max_bytes": -1}); !res.IsError || !strings.Contains(toolText(res), "max_bytes") {
		t.Fatalf("negative max_bytes returned %q instead of an error", toolText(res))
	}
	// A standalone section mixed with others used to render nothing at all.
	if res := callTool(t, cs, "brief", map[string]any{"sections": "config,time"}); !res.IsError || !strings.Contains(toolText(res), "alone") {
		t.Fatalf("config,time returned %q instead of an error", toolText(res))
	}
	for _, ok := range []string{"identity", " identity , project ", "time", "all"} {
		if res := callTool(t, cs, "brief", map[string]any{"sections": ok}); res.IsError || toolText(res) == "" {
			t.Errorf("sections=%q failed or rendered nothing: %s", ok, toolText(res))
		}
	}
}

func TestBriefMaxBytesCapsWholeResponse(t *testing.T) {
	app, _, _ := testApp(t)
	skillsRoot := app.config.Get().SkillsRoot
	for i := range 12 {
		writeTestSkill(t, skillsRoot, fmt.Sprintf("skill-%02d", i), strings.Repeat("多字节描述 ", 6)+fmt.Sprintf("entry %d", i))
	}
	cs := contractToolsClient(t, app)
	for _, sections := range []string{"skills", "identity,skills", "identity,project,bootstrap", "config"} {
		for _, limit := range []int{64, 200, 512, 1024} {
			res := callTool(t, cs, "brief", map[string]any{"sections": sections, "max_bytes": limit})
			text := toolText(res)
			if res.IsError || len(text) > limit || !utf8.ValidString(text) || text == "" {
				t.Errorf("sections=%s max_bytes=%d: error=%t len=%d valid=%t", sections, limit, res.IsError, len(text), utf8.ValidString(text))
			}
		}
	}
	// When the budget allows, the Skills block keeps its title and says what
	// it left out instead of ending mid-entry.
	text := toolText(callTool(t, cs, "brief", map[string]any{"sections": "skills", "max_bytes": 512}))
	if !strings.HasPrefix(text, "## Available Skills") || !strings.Contains(text, "Catalogue preview") {
		t.Fatalf("budgeted Skills block lost its title or notice: %q", text)
	}
	full := toolText(callTool(t, cs, "brief", map[string]any{"sections": "skills"}))
	if !strings.Contains(full, "skill-11") || strings.Contains(full, "Catalogue preview") {
		t.Fatalf("default budget no longer renders the whole small catalogue: %q", full)
	}
}

func TestFindGlobRejectsInvalidPattern(t *testing.T) {
	app, _, _ := testApp(t)
	cs := contractToolsClient(t, app)
	for _, pattern := range []string{"[", "src/[unclosed", "a{b"} {
		res := callTool(t, cs, "find", map[string]any{"mode": "glob", "pattern": pattern})
		if text := toolText(res); !res.IsError || !strings.Contains(text, "invalid glob pattern") {
			t.Errorf("pattern %q: error=%t %q", pattern, res.IsError, text)
		}
	}
	if res := callTool(t, cs, "find", map[string]any{"mode": "glob", "pattern": "**/*.none"}); res.IsError || !strings.Contains(toolText(res), "No files found") {
		t.Fatalf("a valid pattern with no match must still report no match: %s", toolText(res))
	}
}
