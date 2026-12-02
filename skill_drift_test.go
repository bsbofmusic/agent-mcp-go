package main

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// The repository ships a deployment-neutral Skill (skills/agent-mcp-go). It
// must not carry facts the running server reports itself: the version comes
// from brief(sections=config) and the tool surface from tools/list. These
// tests fail the moment the Skill restates either one, or names a tool the
// binary no longer registers.

// retiredToolNames are tool names an earlier release advertised and the
// current binary does not register: every v1.2.5 tool not carried into v2,
// the v2.0.x attachment entry removed in v2.1.0, and show_changes/task_state
// removed in v3.0.0.
var retiredToolNames = []string{
	"apply_patch", "clock_curr_time", "clock_sleep", "exec_command", "export_host_file",
	"get_agent_brief", "get_environment", "get_project_doc", "git_commit", "git_log",
	"git_push", "git_status", "glob", "grep", "import_chatgpt_file", "import_host_file",
	"list_directory", "mcp_call_tool", "mcp_get_tool", "mcp_list_sources", "mcp_search_tools",
	"recall", "remember", "run_command", "settings_get", "settings_update", "shared_mcp_call",
	"shared_mcp_routes", "shared_mcp_tools", "show_changes", "skills_list", "skills_read",
	"stop_command", "task_state", "transfer_prepare", "tree", "update_plan", "view_image",
	"write_file", "write_stdin", "import_attachment",
}

// retiredHomonyms are retired tool names that are also live vocabulary: glob
// and tree are find modes, grep is the shell command. A backticked mention of
// them is not a tool reference, so the retired-name check skips them.
var retiredHomonyms = []string{"glob", "grep", "tree"}

var (
	backtickSpan  = regexp.MustCompile("`([^`\n]+)`")
	toolHeading   = regexp.MustCompile("\\*\\*`([a-z_]+)`\\*\\*")
	toolCount     = regexp.MustCompile(`(?i)\b(\d+|ten|eleven|twelve|thirteen|forty)\s+(?:[a-z-]+\s+){0,2}tools?\b`)
	semverLiteral = regexp.MustCompile(`(?:^|[^\w.])v?\d+\.\d+\.\d+(?:[^\w.]|$)`)
)

// repoSkillDocuments returns SKILL.md and every Markdown reference of the
// repository Skill, keyed by repository-relative path.
func repoSkillDocuments(t *testing.T) map[string]string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("skills", "agent-mcp-go", "references", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	paths = append([]string{filepath.Join("skills", "agent-mcp-go", "SKILL.md")}, paths...)
	docs := make(map[string]string, len(paths))
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		docs[path] = string(data)
	}
	return docs
}

// liveToolNames lists the tools the binary registers, read through tools/list.
func liveToolNames(t *testing.T) []string {
	t.Helper()
	app, _, _ := testApp(t)
	listed, err := contractClient(t, newTestToolsServer(t, app)).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(listed.Tools))
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

func TestRepoSkillFrontmatterCarriesNoVersion(t *testing.T) {
	f, err := os.Open(filepath.Join("skills", "agent-mcp-go", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	block, ok := readSkillFrontmatter(f, skillFrontmatterBytes)
	if !ok {
		t.Fatal("repo Skill has no closed frontmatter block")
	}
	var fm map[string]any
	if err := yaml.Unmarshal([]byte(block), &fm); err != nil {
		t.Fatal(err)
	}
	if name, _ := fm["name"].(string); name != "agent-mcp-go" {
		t.Errorf("frontmatter name = %q", name)
	}
	if description, _ := fm["description"].(string); strings.TrimSpace(description) == "" {
		t.Error("frontmatter description is empty")
	}
	var walk func(prefix string, node any)
	walk = func(prefix string, node any) {
		object, ok := node.(map[string]any)
		if !ok {
			return
		}
		for key, value := range object {
			if strings.EqualFold(key, "version") {
				t.Errorf("frontmatter key %s%s drifts from the runtime; remove it (the server reports %s through brief(sections=config))", prefix, key, version)
			}
			walk(prefix+key+".", value)
		}
	}
	walk("", fm)
}

func TestRepoSkillNamesOnlyLiveTools(t *testing.T) {
	live := liveToolNames(t)
	docs := repoSkillDocuments(t)
	for path, text := range docs {
		for _, match := range backtickSpan.FindAllStringSubmatch(text, -1) {
			name := strings.TrimSpace(match[1])
			if slices.Contains(retiredToolNames, name) && !slices.Contains(retiredHomonyms, name) {
				t.Errorf("%s names retired tool `%s`", path, name)
			}
		}
		for _, match := range toolHeading.FindAllStringSubmatch(text, -1) {
			if !slices.Contains(live, match[1]) {
				t.Errorf("%s documents unregistered tool **`%s`**", path, match[1])
			}
		}
	}
	// Every live tool has its own entry in SKILL.md, so a new tool cannot ship
	// undocumented and a removed one cannot linger.
	skill := docs[filepath.Join("skills", "agent-mcp-go", "SKILL.md")]
	for _, name := range live {
		if !strings.Contains(skill, "**`"+name+"`**") {
			t.Errorf("SKILL.md has no **`%s`** entry", name)
		}
	}
}

func TestRepoSkillStatesNoCountOrVersion(t *testing.T) {
	for path, text := range repoSkillDocuments(t) {
		for _, count := range toolCount.FindAllString(text, -1) {
			t.Errorf("%s hardcodes a tool count %q; point to tools/list instead", path, count)
		}
		for _, literal := range semverLiteral.FindAllString(text, -1) {
			t.Errorf("%s hardcodes a version %q; point to brief(sections=config) instead", path, strings.TrimSpace(literal))
		}
	}
	skill := repoSkillDocuments(t)[filepath.Join("skills", "agent-mcp-go", "SKILL.md")]
	for _, pointer := range []string{"brief(sections=config)", "tools/list"} {
		if !strings.Contains(skill, pointer) {
			t.Errorf("SKILL.md does not point to %s for live facts", pointer)
		}
	}
}
