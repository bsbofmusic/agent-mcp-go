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
		{"src/", "No files found matching pattern.", "No matches found."},
		{"src/**", "src/extra.txt\nsrc/keep.go\n", "src/extra.txt\nsrc/keep.go\n"},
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

func TestFilesOnlyChargesNamesNotMatchingLines(t *testing.T) {
	app, root := searchApp(t, func(c *Config) { c.MaxOutputBytes = 1024 })
	gitInit(t, root)
	writeTreeFixture(t, root, ".gitignore", "!other.js\n")
	long := "marker" + strings.Repeat("x", 600000) + "\n"
	writeTreeFixture(t, root, "other.js", long)
	writeTreeFixture(t, root, "src/a.js", long)
	writeTreeFixture(t, root, "src/b.js", "marker\n")
	writeTreeFixture(t, root, "src/binary.js", "marker\n\x00\n")
	for _, tc := range []struct{ path, include, want string }{
		{"", "src/*.js", "src/a.js\nsrc/b.js\n"},
		{"src/a.js", "", "a.js\n"},
		{"src/binary.js", "", "No matches found."},
	} {
		got := grep(t, app, GrepInput{Path: tc.path, Include: tc.include, Pattern: "marker", FilesOnly: true})
		if got != tc.want {
			t.Errorf("path %q include %q got %.150q", tc.path, tc.include, got)
		}
	}
	got := grep(t, app, GrepInput{Include: "src/*.js", Pattern: "marker", FilesOnly: true, MaxResults: 1})
	if !strings.HasPrefix(got, "src/a.js\n[search hit max_results") || ripgrepChildren(t) != 0 {
		t.Errorf("capped names: %.150q", got)
	}
}

func TestSearchOversizedLineKeepsEarlierMatches(t *testing.T) {
	app, root := searchApp(t, func(c *Config) { c.MaxOutputBytes = 1024 })
	long := strings.Repeat("x", 600000) + "\n"
	for _, tc := range []struct {
		tail           string
		limit, context int
		want           string
	}{
		{"hit" + long, 1, 0, "max_results"},
		{"hit" + long, 1, 1, "max_results"},
		{"hit" + long, 0, 0, "max_output_bytes"},
		{long, 1, 1, "max_output_bytes"},
		{"after\n" + long + "hit\n", 1, 1, "max_results"},
	} {
		writeTreeFixture(t, root, "f", "hit\n"+tc.tail)
		got := grep(t, app, GrepInput{Pattern: "hit", MaxResults: tc.limit, Context: tc.context})
		if !strings.HasPrefix(got, "f:1:hit\n") || !strings.Contains(got, "[search hit "+tc.want+".") || len(got) > 1024 {
			t.Errorf("limit=%d context=%d want %s, got %.180q", tc.limit, tc.context, tc.want, got)
		}
	}
}

func TestSearchInterruptedOversizedRecord(t *testing.T) {
	bin := t.TempDir()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%600000d' 0\nexec " + sleep + " 20\n"
	if err := os.WriteFile(filepath.Join(bin, "rg"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	app, _ := searchApp(t, func(c *Config) { c.MaxOutputBytes, c.CommandTimeoutSec = 1024, 1 })
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if out, err := app.grepFiles(ctx, GrepInput{Pattern: "hit"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("caller deadline: %q %v", out.Output, err)
	}
	out, err := app.grepFiles(t.Context(), GrepInput{Pattern: "hit"})
	if err != nil || !strings.Contains(out.Output, "command_timeout_seconds") || strings.Contains(out.Output, "max_output_bytes") || ripgrepChildren(t) != 0 {
		t.Errorf("command deadline: %q %v", out.Output, err)
	}
}

func TestPathFilterFailureWithoutCandidates(t *testing.T) {
	bin := t.TempDir()
	// The name walk can fill a pipe before it reports an error. The content
	// search has no matches, so no candidate triggers a read from that pipe.
	script := "#!/bin/sh\nfor arg do case $arg in --files) printf '%200000d\\000' 0; echo 'selector failed' >&2; exit 2;; esac; done\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "rg"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	app, _ := searchApp(t, func(c *Config) { c.CommandTimeoutSec = 2 })
	got, err := app.grepFiles(t.Context(), GrepInput{Pattern: "missing", Include: "dir/*.go"})
	if err == nil || !strings.Contains(err.Error(), "selector failed") || ripgrepChildren(t) != 0 {
		t.Errorf("selector error lost: %q %v", got.Output, err)
	}
}

func TestIgnoreExceptionsDoNotSpendResultBudgets(t *testing.T) {
	app, root := searchApp(t, func(c *Config) { c.MaxSearchEntries, c.MaxOutputBytes = 1, 1024 })
	gitInit(t, root)
	writeTreeFixture(t, root, ".gitignore", "!a.txt\n!aaa/inner.txt\n!z/keep.go\n")
	writeTreeFixture(t, root, "a.txt", strings.Repeat("needle ", 35000)+"\n")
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
	script := `#!/bin/sh
for arg do
  case $arg in
    --glob=src/*) echo started > names-walk; if [ -f fail ]; then echo 'selection failed' >&2; exit 2; fi; break;;
    --json) echo '{"type":"begin","data":{"path":{"text":"./src/a.go"}}}'; break;;
    --ignore-file=*) if [ "$3" = --files ]; then printf './src/a.go\000'; break; fi;;
  esac
done
` + sleep + " 20\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "rg"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	for _, mode := range []string{"search", "glob", "failed selector"} {
		app, root := searchApp(t, nil)
		if mode == "failed selector" {
			writeTreeFixture(t, root, "fail", "")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		if mode == "search" {
			_, err = app.grepFiles(ctx, GrepInput{Pattern: "hit", Include: "src/**/*.go"})
		} else {
			_, err = app.globFiles(ctx, GlobInput{Pattern: "src/**/*.go"})
		}
		cancel()
		if _, e := os.Stat(filepath.Join(root, "names-walk")); e != nil || ripgrepChildren(t) != 0 {
			t.Fatalf("%s did not start and reap the selector: %v", mode, e)
		}
		if mode == "failed selector" {
			if err == nil || !strings.Contains(err.Error(), "selection failed") {
				t.Fatalf("selector error: %v", err)
			}
		} else if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("%s cancelled: %v", mode, err)
		}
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

func TestProjectWarningsLeaveRoomForRules(t *testing.T) {
	app, root := searchApp(t, nil)
	t.Setenv("HOME", root)
	boot := writeTreeFixture(t, root, "boot.md", strings.Repeat("B", 16000))
	writeTreeFixture(t, root, "AGENTS.md", "KEEP_ROOT_RULE")
	dir := root
	for range 6 {
		dir = filepath.Join(dir, "subpackage")
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("absent.md", filepath.Join(dir, "AGENTS.md")); err != nil {
			t.Fatal(err)
		}
	}
	app.config.cfg.DefaultWorkdir = dir
	app.config.cfg.InitializeMaxBytes = 8192
	app.config.cfg.BootstrapFiles = []string{boot}
	got := app.buildInitializeInstructions()
	if len(got) > 8192 || !strings.Contains(got, "KEEP_ROOT_RULE") || !strings.Contains(got, "unavailable") {
		t.Fatalf("warnings displaced valid rules: %q", tailText(got, 485))
	}
}

func TestProjectWarningDoesNotDisplaceDeepRule(t *testing.T) {
	app, root := searchApp(t, nil)
	t.Setenv("HOME", root)
	// Leave room for the path and rule but no separate warning paragraph.
	dir := filepath.Join(root, strings.Repeat("d", 160))
	writeTreeFixture(t, dir, "AGENTS.md", "KEEP_CHILD_RULE")
	if err := os.Symlink("absent.md", filepath.Join(root, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	doc, err := app.projectDocAt(dir)
	if err != nil {
		t.Fatal(err)
	}
	budget := (len(doc.Content) + 48) * 4 / 3
	remaining := budget
	var out strings.Builder
	app.writeProjectInstructionsAt(&out, app.config.Get(), dir, &remaining)
	if !strings.Contains(out.String(), "KEEP_CHILD_RULE") || !strings.Contains(out.String(), "unavailable") || out.Len()+remaining != budget {
		t.Fatalf("warning displaced a readable child rule: %q", out.String())
	}
}

func TestReadFileEndOffsetAtBufferBoundary(t *testing.T) {
	app, root := searchApp(t, nil)
	for _, tc := range []struct{ body, end string }{
		{strings.Repeat("x", 256), "offset=1,"},
		{"a\n" + strings.Repeat("x", 512), "offset=2,"},
		{strings.Repeat("x", 255) + "\n", "offset=1,"},
	} {
		writeTreeFixture(t, root, "edge.txt", tc.body)
		_, out, err := app.readFileWindow(t.Context(), ReadFileInput{Path: "edge.txt", Offset: 3, MaxBytes: 256})
		if err != nil || !strings.Contains(out.Output, tc.end) {
			t.Errorf("%d bytes: %q, %v", len(tc.body), out.Output, err)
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
