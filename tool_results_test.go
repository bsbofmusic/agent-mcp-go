package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestIgnoreExceptionsStillRequireCallerMatch(t *testing.T) {
	app, root := searchApp(t, nil)
	gitInit(t, root)
	writeTreeFixture(t, root, ".gitignore", "/docs/*\n!/docs/keep.md\n!/docs/keep.go\n*.tmp\n!other.tmp\n")
	writeTreeFixture(t, root, "src/.ignore", "*.go\n!keep.go\n!extra.txt\n")
	writeTreeFixture(t, root, "sub/.rgignore", "!extra.txt\n")
	for _, f := range []string{".github/workflows/ci.yml", "docs/keep.md", "docs/keep.go", "docs/ignored.go", "main.go", "other.tmp", "src/keep.go", "src/ignored.go", "src/extra.txt", "sub/extra.txt"} {
		writeTreeFixture(t, root, f, "needle\n")
	}
	for _, tc := range []struct{ pattern, find, search string }{
		{".github/**", ".github/workflows/ci.yml\n", ".github/workflows/ci.yml\n"},
		{"**/workflows/*.yml", "No files found matching pattern.", ".github/workflows/ci.yml\n"},
		{"**/*.go", "docs/keep.go\nmain.go\nsrc/keep.go\n", "docs/keep.go\nmain.go\nsrc/keep.go\n"},
		{"*.go", "main.go\n", "docs/keep.go\nmain.go\nsrc/keep.go\n"},
		{"src/**/*.{go,md}", "src/keep.go\n", "src/keep.go\n"},
		{"docs/ignored.go", "No files found matching pattern.", "No matches found."},
		{"**/*.py", "No files found matching pattern.", "No matches found."},
	} {
		if got := glob(t, app, GlobInput{Pattern: tc.pattern}); got != tc.find {
			t.Errorf("find %q got %q, want %q", tc.pattern, got, tc.find)
		}
		if got := grep(t, app, GrepInput{Pattern: "needle", Include: tc.pattern, FilesOnly: true}); got != tc.search {
			t.Errorf("search %q got %q, want %q", tc.pattern, got, tc.search)
		}
	}
}

func TestIgnoreExceptionsDoNotSpendResultBudgets(t *testing.T) {
	app, root := searchApp(t, func(c *Config) { c.MaxSearchEntries, c.MaxOutputBytes = 1, 1024 })
	gitInit(t, root)
	writeTreeFixture(t, root, ".gitignore", "!a.txt\n!aaa/inner.txt\n!z/keep.go\n")
	writeTreeFixture(t, root, "a.txt", strings.Repeat("needle ", 12000)+"\n")
	writeTreeFixture(t, root, "aaa/inner.txt", "needle\n")
	writeTreeFixture(t, root, "z/keep.go", "before\nneedle\nafter\n")
	if got := glob(t, app, GlobInput{Pattern: "z/*.go"}); got != "z/keep.go\n" {
		t.Errorf("glob budget: %q", got)
	}
	got := grep(t, app, GrepInput{Pattern: "needle", Include: "z/*.go", MaxResults: 1, Grouped: true, Context: 1})
	if !strings.HasPrefix(got, "z/keep.go\n1-before\n2:needle\n3-after\n") || strings.Contains(got, "max_output_bytes") {
		t.Fatalf("search budget: %.200q", got)
	}
}

func TestPathGlobMatchesInDirectoryWalkOrder(t *testing.T) {
	app, root := searchApp(t, nil)
	gitInit(t, root)
	writeTreeFixture(t, root, ".gitignore", "!a.go\n!dir/unrelated.txt\n!other.go\n")
	for _, f := range []string{"a/first.go", "a.go", "a.go.extra", "a-/second.go", "a.b/third.go", "dir/unrelated.txt", "dir/四.go", "other.go", "!foo:bar", "#foo:bar", "file "} {
		writeTreeFixture(t, root, f, "hit\n")
	}
	for pattern, want := range map[string]string{
		"{a,a-,a.b,dir}/*.go": "a/first.go\na-/second.go\na.b/third.go\ndir/四.go\n",
		"a*/**/*.go":          "a/first.go\na-/second.go\na.b/third.go\n",
		"!foo:bar":            "!foo:bar\n", "#foo:bar": "#foo:bar\n", "file ": "file \n",
	} {
		if got := grep(t, app, GrepInput{Include: pattern, Pattern: "hit", FilesOnly: true}); got != want {
			t.Errorf("search %q got %q, want %q", pattern, got, want)
		}
	}
	if got := glob(t, app, GlobInput{Pattern: "{a,a-,a.b,dir}/*.go"}); got != "a-/second.go\na.b/third.go\na/first.go\ndir/四.go\n" {
		t.Errorf("wrong results after sorting: %q", got)
	}
}

func TestPathGlobCancelReapsBothWalks(t *testing.T) {
	bin := t.TempDir()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "rg"), []byte("#!/bin/sh\n"+sleep+" 20\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	app, _ := searchApp(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	_, err = app.grepFiles(ctx, GrepInput{Pattern: "hit", Include: "src/**/*.go"})
	if !errors.Is(err, context.DeadlineExceeded) || ripgrepChildren(t) != 0 {
		t.Fatalf("cancelled search: %v", err)
	}
}

func TestProjectBriefDistinguishesMissingAndUnavailableRules(t *testing.T) {
	app, root := searchApp(t, nil)
	t.Setenv("HOME", root)
	client := contractClient(t, newTestToolsServer(t, app))
	brief := func(sections string) string {
		t.Helper()
		res := coreBoundaryCall(t, client, "brief", map[string]any{"sections": sections, "directory": "code"})
		if res.IsError {
			t.Fatal(toolText(res))
		}
		return toolText(res)
	}
	if err := os.Mkdir(filepath.Join(root, "code"), 0700); err != nil {
		t.Fatal(err)
	}
	if got := brief("project"); !strings.Contains(got, "No project instructions") {
		t.Errorf("missing rules: %q", got)
	}
	target := writeTreeFixture(t, root, "rules/source.md", "ROOT_RULES")
	if err := os.Symlink(target, filepath.Join(root, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	outside := writeTreeFixture(t, t.TempDir(), "private-target.md", "OUTSIDE_RULES")
	if err := os.Symlink(outside, filepath.Join(root, "code/AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	writeTreeFixture(t, root, "code/CLAUDE.md", "SHADOW_RULES")
	for _, section := range []string{"project", "all"} {
		got := brief(section)
		if !strings.Contains(got, "ROOT_RULES") || !strings.Contains(got, "unavailable") || !strings.Contains(got, "code/AGENTS.md") || strings.Contains(got, "OUTSIDE_RULES") || strings.Contains(got, outside) || strings.Contains(got, "SHADOW_RULES") {
			t.Errorf("%s project selection or diagnostics: %.500q", section, got)
		}
	}
}

func TestProjectBriefKeepsRootedAliasesAndRejectsBadEntries(t *testing.T) {
	app, root := searchApp(t, nil)
	t.Setenv("HOME", root)
	target := writeTreeFixture(t, root, "rule.md", "KEPT")
	outside := writeTreeFixture(t, root+"-sibling", "private.md", "EXTERNAL")
	if err := os.Symlink(outside, filepath.Join(root, "relay")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, link string
		ok         bool
	}{
		{"absolute", target, true}, {"relative", "../rule.md", true}, {"dangling", filepath.Join(root, "missing"), false},
		{"outside", outside, false}, {"indirect", filepath.Join(root, "relay"), false}, {"special", filepath.Join(root, "pipe"), false},
		{"unclean", root + "/not-a-directory/../rule.md", false},
	} {
		dir := filepath.Join(root, tc.name)
		writeTreeFixture(t, dir, "CLAUDE.md", "SHADOWED")
		if err := os.Symlink(tc.link, filepath.Join(dir, "AGENTS.md")); err != nil {
			t.Fatal(err)
		}
		got := app.buildAgentBrief(map[string]bool{"project": true}, 0, dir)
		if strings.Contains(got, "KEPT") != tc.ok || strings.Contains(got, "unavailable") == tc.ok || strings.Contains(got, "EXTERNAL") || strings.Contains(got, "SHADOWED") || strings.Contains(got, outside) {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
}

func TestReadFileDistinguishesEmptyAndPastEnd(t *testing.T) {
	app, root := searchApp(t, nil)
	writeTreeFixture(t, root, "empty.txt", "")
	writeTreeFixture(t, root, "one.txt", "hello")
	for _, tc := range []struct {
		path   string
		offset int
		hint   string
	}{{"empty.txt", 0, "empty file"}, {"one.txt", 1, "end of file"}, {"one.txt", 40, "end of file"}} {
		_, out, err := app.readFileWindow(t.Context(), ReadFileInput{Path: tc.path, Offset: tc.offset})
		if err != nil || !strings.Contains(out.Output, tc.hint) {
			t.Errorf("%s offset %d: %q, %v", tc.path, tc.offset, out.Output, err)
		}
	}
	name := filepath.Join(root, "missing.txt")
	_, _, err := app.readFileWindow(t.Context(), ReadFileInput{Path: name})
	if err == nil || !strings.Contains(err.Error(), name) {
		t.Errorf("lost absolute path: %v", err)
	}
	_, _, err = app.listWorkspaceDirectory(t.Context(), name)
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), name) {
		t.Errorf("lost list path: %v", err)
	}
	_, err = app.grepFiles(t.Context(), GrepInput{Path: name, Pattern: "abc"})
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), name) {
		t.Errorf("lost search path: %v", err)
	}
}

func TestShellStopReportsActualStatusWithoutDraining(t *testing.T) {
	app, _, _ := testApp(t)
	buf := newShellBuffer(1024, 0)
	_, _ = buf.Write([]byte("late output"))
	s := &Session{ID: 42, done: make(chan struct{}), started: time.Now().Add(-time.Second), finished: time.Now(), exitCode: 7, errorMessage: "exit status 7", output: buf}
	close(s.done)
	app.sessions.sessions[s.ID] = s
	obj, text, res := shellTextOf(t, app, map[string]any{"action": "stop", "session_id": s.ID})
	if res.IsError || obj["finished"] != true || obj["exit_code"] != float64(7) || !strings.Contains(text, "exit_code=7") {
		t.Errorf("stop: %v %q", obj, text)
	}
	if got := s.snapshot(); got.Output != "late output" || got.ExitCode != 7 {
		t.Errorf("stop consumed output: %+v", got)
	}
}

func TestSearchRegexErrorDescribesAvailableEngine(t *testing.T) {
	app, root := searchApp(t, nil)
	writeTreeFixture(t, root, "x", "x")
	for _, pattern := range []string{`(?=x)`, `(x)\1`} {
		_, err := app.grepFiles(t.Context(), GrepInput{Pattern: pattern})
		if err == nil || !strings.Contains(err.Error(), "Rust regex") || strings.Contains(err.Error(), "--pcre2") {
			t.Errorf("%q: %v", pattern, err)
		}
	}
}
