package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTier2RipgrepWorkspace(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	t.Setenv("TEMP", temp)
	app, root := searchApp(t, nil)
	gitInit(t, root)
	writeTreeFixture(t, root, ".gitignore", "ignored.txt\n")
	writeTreeFixture(t, root, "space dir/keep.txt", "needle\r\n")
	writeTreeFixture(t, root, "space dir/other.md", "needle\n")
	writeTreeFixture(t, root, "space dir/ignored.txt", "needle\n")
	writeTreeFixture(t, root, "space dir/binary.txt", "needle\n\x00\n")
	if got := grep(t, app, GrepInput{Pattern: "needle", Include: "*.txt"}); got != "space dir/keep.txt:1:needle\r\n" {
		t.Fatalf("included directory search: %q", got)
	}
	if got := glob(t, app, GlobInput{Pattern: "**/*.txt"}); !strings.Contains(got, "space dir/keep.txt") || strings.Contains(got, "ignored.txt") || strings.Contains(got, "other.md") {
		t.Fatalf("native listing or slash normalization failed: %q", got)
	}
	if got := grep(t, app, GrepInput{Path: "space dir/keep.txt", Pattern: "needle"}); got != "keep.txt:1:needle\r\n" {
		t.Fatalf("explicit file search: %q", got)
	}
	if got := grep(t, app, GrepInput{Path: "space dir/binary.txt", Pattern: "needle"}); got != "No matches found." {
		t.Fatalf("explicit binary file returned matches: %q", got)
	}
	if _, err := app.grepFiles(t.Context(), GrepInput{Pattern: "needle", Include: "["}); err == nil || !strings.Contains(err.Error(), "invalid include glob") {
		t.Fatalf("malformed include was accepted: %v", err)
	}
	if filters, err := filepath.Glob(filepath.Join(temp, "agent-mcp-go-include-*.ignore")); err != nil || len(filters) != 0 {
		t.Fatalf("temporary includes left behind: %v, %v", filters, err)
	}
}

func TestTier2SkillsRefreshWithRestoredMtime(t *testing.T) {
	root := t.TempDir()
	app := &App{config: &ConfigStore{cfg: Config{SkillsRoot: root, MaxOutputBytes: 4096}}}
	name := "same-size"
	path := writeTreeFixture(t, root, name+"/SKILL.md", "---\ndescription: first\n---\n")
	check := func(want string) {
		t.Helper()
		list, err := app.listCanonicalSkills("")
		if err != nil || len(list.Skills) != 1 || list.Skills[0].Description != want {
			t.Fatalf("Skills catalog = %+v, %v; want %q", list, err, want)
		}
	}
	check("first")
	check("first")
	initial, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	writeTreeFixture(t, root, name+"/SKILL.md", "---\ndescription: other\n---\n")
	if err := os.Chtimes(path, initial.ModTime(), initial.ModTime()); err != nil {
		t.Fatal(err)
	}
	check("other")
}

func TestTier2StateLockCoversExportCleanup(t *testing.T) {
	cfg := baseTestConfig(t, t.TempDir(), "")
	config := filepath.Join(t.TempDir(), "config.json")
	writeTestConfig(t, config, cfg)
	app, err := newApp(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.transfers.close)
	snapshot := writeTreeFixture(t, cfg.StateDir, "exports/snapshot-active", "fixture export")
	if second, err := newApp(config); err == nil || !strings.Contains(err.Error(), "in use") {
		if second != nil {
			second.transfers.close()
		}
		t.Fatalf("second startup must report the state lock: %v", err)
	}
	if data, err := os.ReadFile(snapshot); err != nil || string(data) != "fixture export" {
		t.Fatalf("rejected startup touched an active export: %q, %v", data, err)
	}
	app.transfers.close()
	restarted, err := newApp(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.transfers.close)
	if _, err := os.Stat(snapshot); !os.IsNotExist(err) {
		t.Fatalf("orphaned export was not removed after lock release: %v", err)
	}
}
