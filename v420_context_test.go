package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func writeV420Fixture(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestTier2V420ProjectRulesFallbackByDirectory(t *testing.T) {
	root, outsideHome := t.TempDir(), t.TempDir()
	t.Setenv("HOME", outsideHome)
	t.Setenv("USERPROFILE", outsideHome)
	project := filepath.Join(root, "project")
	pkg := filepath.Join(project, "pkg")
	paths := []string{
		filepath.Join(root, "CLAUDE.md"),
		filepath.Join(project, "AGENTS.md"),
		filepath.Join(pkg, "CLAUDE.md"),
	}
	markers := []string{"ROOT_RULES", "PROJECT_RULES", "PACKAGE_RULES"}
	for i, p := range paths {
		writeV420Fixture(t, p, markers[i])
	}
	writeV420Fixture(t, filepath.Join(project, "CLAUDE.md"), "SHADOWED_RULES")
	writeV420Fixture(t, filepath.Join(outsideHome, "CLAUDE.md"), "OUTSIDE_HOME_RULES")
	writeV420Fixture(t, filepath.Join(pkg, ".claude", "CLAUDE.md"), "NESTED_CONFIG_RULES")
	app := &App{config: &ConfigStore{cfg: Config{WorkRoot: root, DefaultWorkdir: pkg}}}

	for _, tc := range []struct {
		name, directory string
		count           int
	}{
		{"default scope", "", 3},
		{"explicit ancestor", project, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := app.projectDocAt(tc.directory)
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(doc.Files))
			for _, file := range doc.Files {
				got = append(got, file.Path)
			}
			if !reflect.DeepEqual(got, paths[:tc.count]) {
				t.Fatalf("rules selected %v, want %v", got, paths[:tc.count])
			}
			for _, marker := range markers[:tc.count] {
				if !strings.Contains(doc.Content, marker) {
					t.Errorf("selected rule content is missing %q: %q", marker, doc.Content)
				}
			}
			for _, marker := range []string{"SHADOWED_RULES", "OUTSIDE_HOME_RULES", "NESTED_CONFIG_RULES"} {
				if strings.Contains(doc.Content, marker) {
					t.Errorf("unselected rules appeared in project document: %q", marker)
				}
			}
		})
	}
}

func TestTier2V420ProjectRulesDoNotFallbackWhenAgentsExists(t *testing.T) {
	for _, name := range []string{"directory", "dangling symlink", "escaping symlink", "unreadable"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "AGENTS.md")
			writeV420Fixture(t, filepath.Join(root, "CLAUDE.md"), "UNSELECTED_CLAUDE_RULES")
			switch name {
			case "directory":
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "dangling symlink", "escaping symlink":
				target := "missing.md"
				if name == "escaping symlink" {
					outside := filepath.Join(t.TempDir(), "AGENTS.md")
					writeV420Fixture(t, outside, "OUTSIDE_AGENTS_RULES")
					var err error
					target, err = filepath.Rel(root, outside)
					if err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink(target, path); err != nil {
					t.Skipf("symlink creation unavailable: %v", err)
				}
			case "unreadable":
				writeV420Fixture(t, path, "UNREADABLE_AGENTS_RULES")
				if err := os.Chmod(path, 0000); err != nil {
					t.Skipf("file permissions unavailable: %v", err)
				}
				t.Cleanup(func() { _ = os.Chmod(path, 0600) })
				if f, err := os.Open(path); err == nil {
					f.Close()
					t.Skip("test user can still read the protected file")
				} else if !os.IsPermission(err) {
					t.Fatalf("expected a permission error from test fixture, got %v", err)
				}
			}
			app := &App{config: &ConfigStore{cfg: Config{WorkRoot: root}}}
			doc, err := app.projectDoc()
			if err != nil || len(doc.Files) != 0 || doc.Content != "" {
				t.Fatalf("unsafe AGENTS.md should suppress same-directory fallback, got %+v, %v", doc, err)
			}
		})
	}
}

func newV420SkillsApp(t *testing.T, legacy string, roots []string) *App {
	t.Helper()
	cfg := baseTestConfig(t, t.TempDir(), "")
	cfg.SkillsRoot = legacy
	data, err := json.Marshal(struct {
		Config
		Roots []string `json:"skills_roots"`
	}{cfg, roots})
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "config.json")
	writeV420Fixture(t, config, string(data))
	store, err := newConfigStore(config)
	if err != nil {
		t.Fatal(err)
	}
	return &App{config: store}
}

func TestTier2V420SkillsRootPrecedence(t *testing.T) {
	first, second, legacy := t.TempDir(), t.TempDir(), t.TempDir()
	writeSkillFixture(t, first, "shared", "first owner")
	writeSkillFixture(t, second, "shared", "second owner")
	writeSkillFixture(t, second, "later", "other owner")
	writeSkillFixture(t, legacy, "legacy-only", "legacy owner")
	writeV420Fixture(t, filepath.Join(first, "shared", "reference.md"), "FIRST_REFERENCE")
	writeV420Fixture(t, filepath.Join(second, "shared", "reference.md"), "SECOND_REFERENCE")
	writeV420Fixture(t, filepath.Join(second, "shared", "later-only.md"), "SECOND_ONLY_REFERENCE")
	// A directory without a manifest is ineligible, even if it has support files.
	writeV420Fixture(t, filepath.Join(first, "later", "resource.md"), "INELIGIBLE_REFERENCE")
	writeV420Fixture(t, filepath.Join(second, "later", "resource.md"), "ELIGIBLE_REFERENCE")

	for _, tc := range []struct {
		name, legacy, winner, description, reference string
		roots                                        []string
	}{
		{"explicit array overrides legacy", legacy, first, "first owner", "FIRST_REFERENCE", []string{first, second}},
		{"array alone and reversed", "", second, "second owner", "SECOND_REFERENCE", []string{second, first}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := newV420SkillsApp(t, tc.legacy, tc.roots)
			listed, err := app.listCanonicalSkills("")
			want := []SkillInfo{
				{Name: "later", Description: "other owner", Path: filepath.Join(second, "later", "SKILL.md"), Scope: "user"},
				{Name: "shared", Description: tc.description, Path: filepath.Join(tc.winner, "shared", "SKILL.md"), Scope: "user"},
			}
			if err != nil || !reflect.DeepEqual(listed.Skills, want) {
				t.Fatalf("merged catalog = %+v, %v; want %+v", listed.Skills, err, want)
			}
			read, err := app.readCanonicalSkill(SkillReadInput{Name: "shared"})
			if err != nil || !strings.Contains(read.Content, tc.description) || !strings.Contains(read.Content, want[1].Path) {
				t.Fatalf("shared manifest = %q, %v", read.Content, err)
			}
			read, err = app.readCanonicalSkill(SkillReadInput{Name: "shared", Resource: "reference.md"})
			if err != nil || !strings.Contains(read.Content, tc.reference) {
				t.Fatalf("shared support file = %q, %v; want %s", read.Content, err, tc.reference)
			}
			read, err = app.readCanonicalSkill(SkillReadInput{Name: "later", Resource: "resource.md"})
			if err != nil || !strings.Contains(read.Content, "ELIGIBLE_REFERENCE") || strings.Contains(read.Content, "INELIGIBLE_REFERENCE") {
				t.Fatalf("support file from first eligible package = %q, %v", read.Content, err)
			}
			if tc.winner == first {
				if _, err = app.readCanonicalSkill(SkillReadInput{Name: "shared", Resource: "later-only.md"}); err == nil {
					t.Fatal("looked for a missing support file in a shadowed Skill package")
				}
			}
		})
	}
	t.Run("empty array uses legacy", func(t *testing.T) {
		app := newV420SkillsApp(t, legacy, []string{})
		listed, err := app.listCanonicalSkills("")
		if err != nil || len(listed.Skills) != 1 || listed.Skills[0].Name != "legacy-only" {
			t.Fatalf("legacy catalog = %+v, %v", listed.Skills, err)
		}
	})
}

func TestTier2V420SkillsUnavailableRoot(t *testing.T) {
	bad, good := filepath.Join(t.TempDir(), "not-a-directory"), t.TempDir()
	writeV420Fixture(t, bad, "regular file")
	writeSkillFixture(t, good, "demo", "known owner")

	app := newV420SkillsApp(t, "", []string{bad, good})
	if _, err := app.listCanonicalSkills(""); err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("list silently skipped an unavailable root: %v", err)
	}
	if _, err := app.readCanonicalSkill(SkillReadInput{Name: "demo"}); err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("read silently bypassed an unavailable higher-priority root: %v", err)
	}

	app = newV420SkillsApp(t, "", []string{good, bad})
	if read, err := app.readCanonicalSkill(SkillReadInput{Name: "demo"}); err != nil || !strings.Contains(read.Content, "known owner") {
		t.Fatalf("lower-priority root affected an already selected Skill: %q, %v", read.Content, err)
	}
}

func TestTier2V420SkillsRootedAliases(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	writeSkillFixture(t, first, "package", "first package")
	writeSkillFixture(t, second, "alias", "later package")
	writeSkillFixture(t, second, "outside", "outside package")
	writeSkillFixture(t, second, "fallback", "eligible descriptor")
	if err := os.Symlink("package", filepath.Join(first, "alias")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(filepath.Join(second, "outside"), filepath.Join(first, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(first, "fallback"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(second, "outside", "SKILL.md"), filepath.Join(first, "fallback", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	for _, app := range []*App{newV420SkillsApp(t, first, nil), newV420SkillsApp(t, "", []string{first, second})} {
		listed, err := app.listCanonicalSkills("alias")
		if err != nil || len(listed.Skills) != 1 || listed.Skills[0].Description != "first package" {
			t.Fatalf("listing did not select the rooted alias: %+v, %v", listed.Skills, err)
		}
		if read, err := app.readCanonicalSkill(SkillReadInput{Name: "alias"}); err != nil || !strings.Contains(read.Content, "first package") {
			t.Fatalf("reading did not select the rooted alias: %q, %v", read.Content, err)
		}
		if _, err := app.readCanonicalSkill(SkillReadInput{Name: "escape"}); err == nil {
			t.Fatal("read followed a top-level Skill alias outside its root")
		}
	}
	app := newV420SkillsApp(t, "", []string{first, second})
	listed, err := app.listCanonicalSkills("fallback")
	if err != nil || len(listed.Skills) != 1 || listed.Skills[0].Description != "eligible descriptor" {
		t.Fatalf("listing failed to skip an escaping manifest: %+v, %v", listed.Skills, err)
	}
	if read, err := app.readCanonicalSkill(SkillReadInput{Name: "fallback"}); err != nil || !strings.Contains(read.Content, "eligible descriptor") {
		t.Fatalf("reading failed to skip an escaping manifest: %q, %v", read.Content, err)
	}
}

func TestTier2V420SkillsRefreshAcrossRoots(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	writeSkillFixture(t, second, "demo", "second owner")
	app := newV420SkillsApp(t, "", []string{first, second})
	check := func(root, description string) {
		t.Helper()
		listed, err := app.listCanonicalSkills("")
		want := filepath.Join(root, "demo", "SKILL.md")
		if err != nil || len(listed.Skills) != 1 || listed.Skills[0].Path != want || listed.Skills[0].Description != description {
			t.Fatalf("catalog = %+v, %v; want %s (%s)", listed.Skills, err, want, description)
		}
		if read, err := app.readCanonicalSkill(SkillReadInput{Name: "demo"}); err != nil || !strings.Contains(read.Content, want) || !strings.Contains(read.Content, description) {
			t.Fatalf("read = %q, %v; want %s (%s)", read.Content, err, want, description)
		}
	}
	check(second, "second owner")
	writeSkillFixture(t, first, "demo", "first owner")
	check(first, "first owner")
	if err := os.Remove(filepath.Join(first, "demo", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	check(second, "second owner")
}

func TestTier2V420SkillsCacheCannotMaskUnknownPrecedence(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	earlier := filepath.Join(first, "demo")
	if err := os.Mkdir(earlier, 0700); err != nil {
		t.Fatal(err)
	}
	writeSkillFixture(t, second, "demo", "second owner")
	app := newV420SkillsApp(t, "", []string{first, second})
	if listed, err := app.listCanonicalSkills(""); err != nil || len(listed.Skills) != 1 || listed.Skills[0].Description != "second owner" {
		t.Fatalf("readable first package has no manifest, want the second owner: %+v, %v", listed.Skills, err)
	}
	if err := os.Chmod(earlier, 0000); err != nil {
		t.Skipf("directory permissions unavailable: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(earlier, 0700) })
	if _, err := os.Stat(filepath.Join(earlier, "SKILL.md")); os.IsNotExist(err) {
		t.Skip("test user can still resolve names in the protected directory")
	} else if !os.IsPermission(err) {
		t.Fatalf("expected a permission error from test fixture, got %v", err)
	}
	if _, err := app.readCanonicalSkill(SkillReadInput{Name: "demo"}); !errors.Is(err, os.ErrPermission) {
		t.Errorf("read should report unknown precedence after the first package becomes inaccessible, got %v", err)
	}
	if _, err := app.listCanonicalSkills(""); !errors.Is(err, os.ErrPermission) {
		t.Errorf("catalog cache should report unknown precedence after the first package becomes inaccessible, got %v", err)
	}
	writeSkillFixture(t, first, "healthy", "legacy owner")
	legacy := newV420SkillsApp(t, first, nil)
	if listed, err := legacy.listCanonicalSkills(""); err != nil || len(listed.Skills) != 1 || listed.Skills[0].Name != "healthy" {
		t.Errorf("single-root catalog should retain the healthy package: %+v, %v", listed.Skills, err)
	}
}

func TestTier2V420ContextWire(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	writeSkillFixture(t, first, "shared", "WIRE_SELECTED_SKILL")
	writeSkillFixture(t, second, "shared", "WIRE_SHADOWED_SKILL")
	writeSkillFixture(t, second, "other", "WIRE_SECOND_ROOT_SKILL")
	writeV420Fixture(t, filepath.Join(first, "shared", "notes.md"), "WIRE_SELECTED_RESOURCE")
	app := newV420SkillsApp(t, "", []string{first, second})
	root := app.config.Get().WorkRoot
	writeV420Fixture(t, filepath.Join(root, "CLAUDE.md"), "WIRE_CLAUDE_RULES")
	writeV420Fixture(t, filepath.Join(root, "project", "AGENTS.md"), "WIRE_AGENTS_RULES")
	client := contractClient(t, newTestToolsServer(t, app))
	call := func(tool string, args map[string]any, markers ...string) string {
		t.Helper()
		res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("%s %v = %+v, %v", tool, args, res, err)
		}
		text := toolText(res)
		for _, marker := range markers {
			if !strings.Contains(text, marker) {
				t.Errorf("%s %v missing %q: %s", tool, args, marker, text)
			}
		}
		return text
	}
	call("brief", map[string]any{"sections": "project,skills"}, "## Project instructions (CLAUDE.md)", "WIRE_CLAUDE_RULES", "WIRE_SELECTED_SKILL", "WIRE_SECOND_ROOT_SKILL")
	mixed := call("brief", map[string]any{"sections": "project", "directory": "project"}, "WIRE_CLAUDE_RULES", "WIRE_AGENTS_RULES")
	if !strings.Contains(mixed, "## Project instructions (CLAUDE.md, AGENTS.md)") && !strings.Contains(mixed, "## Project instructions (AGENTS.md, CLAUDE.md)") {
		t.Errorf("mixed project instructions missed the combined heading: %s", mixed)
	}
	listed := call("skills", map[string]any{"action": "list"}, "WIRE_SELECTED_SKILL", "WIRE_SECOND_ROOT_SKILL")
	if strings.Contains(listed, "WIRE_SHADOWED_SKILL") {
		t.Errorf("catalog included the shadowed duplicate: %s", listed)
	}
	call("skills", map[string]any{"action": "read", "name": "shared", "resource": "notes.md"}, "WIRE_SELECTED_RESOURCE")
}
