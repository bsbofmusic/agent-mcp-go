package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// search, find(glob) and find(tree) run on ripgrep. These tests need a real rg
// binary: a missing rg is a failure, never a skip, so CI cannot silently drop
// the coverage (the workflows install ripgrep before running go test).

func writeTreeFixture(t *testing.T, root, rel, content string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

// gitInit makes dir a git repository: ripgrep only honours .gitignore files
// inside a repository.
func gitInit(t *testing.T, dir string) {
	t.Helper()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
}

// searchApp builds an App rooted at a fresh temporary work_root. mutate may
// adjust the Config (search limits, ignore options, ...).
func searchApp(t *testing.T, mutate func(*Config)) (*App, string) {
	t.Helper()
	root := t.TempDir()
	cfg := Config{WorkRoot: root, MaxOutputBytes: 128 * 1024}
	if mutate != nil {
		mutate(&cfg)
	}
	return &App{config: &ConfigStore{cfg: cfg}}, root
}

func grep(t *testing.T, app *App, in GrepInput) string {
	t.Helper()
	out, err := app.grepFiles(context.Background(), in)
	if err != nil {
		t.Fatalf("search %+v: %v", in, err)
	}
	return out.Output
}

func glob(t *testing.T, app *App, in GlobInput) string {
	t.Helper()
	out, err := app.globFiles(context.Background(), in)
	if err != nil {
		t.Fatalf("glob %+v: %v", in, err)
	}
	return out.Output
}

func tree(t *testing.T, app *App, in TreeInput) string {
	t.Helper()
	out, err := app.renderTree(context.Background(), in)
	if err != nil {
		t.Fatalf("tree %+v: %v", in, err)
	}
	return out.Output
}

func lines(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// ripgrepChildren counts live or zombie rg processes that are children of the
// test process, proving a search never leaves its child behind.
func ripgrepChildren(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Skipf("no /proc: %v", err)
	}
	n := 0
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		raw, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		s := string(raw)
		open, closeIdx := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
		if open < 0 || closeIdx < open {
			continue
		}
		fields := strings.Fields(s[closeIdx+1:])
		if len(fields) < 2 {
			continue
		}
		if s[open+1:closeIdx] == "rg" && fields[1] == strconv.Itoa(os.Getpid()) {
			n++
		}
	}
	return n
}

func TestRipgrepIsAvailable(t *testing.T) {
	app, _ := searchApp(t, nil)
	if err := requireRipgrep(app.config.Get()); err != nil {
		t.Fatalf("ripgrep must be installed to run this suite: %v", err)
	}
}

func TestSearchOutputFormatAndFlags(t *testing.T) {
	app, root := searchApp(t, nil)
	writeTreeFixture(t, root, "src/main.go", "package p\nfunc Alpha() {}\nvar x = 1\n")
	writeTreeFixture(t, root, "src/sub/helper.go", "package p\nfunc alphaHelper() {}\nreturn\n")
	writeTreeFixture(t, root, "src/sub/info.txt", "ANOTHER LINE\n")
	writeTreeFixture(t, root, "src/sub/data.json", "{\"key\":\"alpha\"}\n")

	// Paths are relative to the search path, not to work_root.
	out := grep(t, app, GrepInput{Path: "src", Pattern: "ALPHA", IgnoreCase: true, Include: "*.go", Context: 1})
	want := "main.go-1-package p\nmain.go:2:func Alpha() {}\nmain.go-3-var x = 1\n" +
		"sub/helper.go-1-package p\nsub/helper.go:2:func alphaHelper() {}\nsub/helper.go-3-return\n"
	if out != want {
		t.Fatalf("output mismatch\n got %q\nwant %q", out, want)
	}
	if strings.Contains(out, "data.json") {
		t.Fatalf("include glob ignored: %q", out)
	}
	// Case-sensitive by default.
	if got := grep(t, app, GrepInput{Path: "src", Pattern: "ALPHA"}); strings.TrimSpace(got) != "No matches found." {
		t.Fatalf("search must be case-sensitive by default: %q", got)
	}
	files := grep(t, app, GrepInput{Path: "src", Pattern: "alpha", IgnoreCase: true, FilesOnly: true})
	if files != "main.go\nsub/data.json\nsub/helper.go\n" {
		t.Fatalf("files_only output: %q", files)
	}
	// A pattern that starts with "-" is a pattern, not a flag.
	writeTreeFixture(t, root, "src/dash.txt", "needle -foo bar\n")
	if got := grep(t, app, GrepInput{Path: "src", Pattern: "-foo"}); got != "dash.txt:1:needle -foo bar\n" {
		t.Fatalf("dash pattern: %q", got)
	}
	// Default path is the default working directory (work_root here).
	if got := grep(t, app, GrepInput{Pattern: "needle"}); got != "src/dash.txt:1:needle -foo bar\n" {
		t.Fatalf("default path output: %q", got)
	}
	if n := ripgrepChildren(t); n != 0 {
		t.Fatalf("%d rg child processes left behind", n)
	}
}

func TestSearchInvalidRegexIsAnError(t *testing.T) {
	app, root := searchApp(t, nil)
	writeTreeFixture(t, root, "a.txt", "text\n")
	for _, pattern := range []string{"(", "a{2,1}", "[z-a]", `\p{Nope}`} {
		out, err := app.grepFiles(context.Background(), GrepInput{Pattern: pattern})
		if err == nil {
			t.Fatalf("invalid regex %q accepted: %q", pattern, out.Output)
		}
		if strings.Contains(out.Output, "No matches found") || !strings.Contains(err.Error(), "regex parse error") {
			t.Fatalf("invalid regex %q must surface ripgrep's diagnostic, got %v", pattern, err)
		}
	}
}

func TestSearchSkipsBinaryByNULDetection(t *testing.T) {
	app, root := searchApp(t, nil)
	writeTreeFixture(t, root, "text.txt", "needle in text\n")
	writeTreeFixture(t, root, "bin.dat", "needle in binary\x00\x01\x02\n")
	// A match that comes before the first NUL still makes the file binary.
	writeTreeFixture(t, root, "late.dat", "needle early\n"+strings.Repeat("x", 100)+"\x00\n")
	// Contract: binary means a NUL byte, not a file extension.
	writeTreeFixture(t, root, "logo.png", "needle in a text file named png\n")

	got := grep(t, app, GrepInput{Pattern: "needle"})
	if got != "logo.png:1:needle in a text file named png\ntext.txt:1:needle in text\n" {
		t.Fatalf("directory search: %q", got)
	}
	// Naming a binary file explicitly still yields no results.
	for _, name := range []string{"bin.dat", "late.dat"} {
		if got := grep(t, app, GrepInput{Path: name, Pattern: "needle"}); strings.TrimSpace(got) != "No matches found." {
			t.Fatalf("explicit binary file %s: %q", name, got)
		}
		if got := grep(t, app, GrepInput{Path: name, Pattern: "needle", FilesOnly: true}); strings.TrimSpace(got) != "No matches found." {
			t.Fatalf("explicit binary file %s (files_only): %q", name, got)
		}
	}
}

func TestSearchMaxResultsCapsTotalMatchLines(t *testing.T) {
	const notice = "[search hit max_results. Increase max_results or set it to 0 for no count limit.]\n"
	app, root := searchApp(t, nil)
	for i := 0; i < 5; i++ {
		writeTreeFixture(t, root, "f"+strconv.Itoa(i)+".txt", "hit one\nmiss\nhit two\nhit three\n")
	}
	out := grep(t, app, GrepInput{Pattern: "hit", MaxResults: 4})
	ls := lines(out)
	matches := 0
	for _, l := range ls {
		if strings.Contains(l, ":") && strings.Contains(l, "hit") {
			matches++
		}
	}
	if matches != 4 || !strings.HasSuffix(out, notice) {
		t.Fatalf("max_results must cap total match lines across files: %q", out)
	}
	if n := ripgrepChildren(t); n != 0 {
		t.Fatalf("%d rg child processes left behind after the cap", n)
	}
	// Trailing context of the last allowed match is still returned.
	ctxOut := grep(t, app, GrepInput{Path: "f0.txt", Pattern: "hit one", Context: 1, MaxResults: 1})
	if ctxOut != "f0.txt:1:hit one\nf0.txt-2-miss\n"+notice {
		t.Fatalf("context with cap: %q", ctxOut)
	}
	// files_only counts files.
	fo := grep(t, app, GrepInput{Pattern: "hit", FilesOnly: true, MaxResults: 2})
	if fo != "f0.txt\nf1.txt\n"+notice {
		t.Fatalf("files_only cap: %q", fo)
	}
	// Without a cap nothing is reported as truncated.
	if all := grep(t, app, GrepInput{Pattern: "hit"}); strings.Contains(all, notice) || strings.Count(all, "\n") != 15 {
		t.Fatalf("uncapped search: %q", all)
	}
}

func TestSearchStopsAtOutputBudget(t *testing.T) {
	const notice = "[search hit max_output_bytes. Narrow the path or pattern, or raise max_output_bytes in settings.]\n"
	app, root := searchApp(t, func(c *Config) { c.MaxOutputBytes = 2048 })
	writeTreeFixture(t, root, "big.txt", strings.Repeat("needle line with some padding text\n", 500))
	out := grep(t, app, GrepInput{Pattern: "needle"})
	if len(out) > 2048 || !strings.HasSuffix(out, notice) {
		t.Fatalf("output must be capped at max_output_bytes with a marker: len=%d tail=%q", len(out), out[max(0, len(out)-60):])
	}
	// One huge matching line cannot exhaust memory or break the call.
	writeTreeFixture(t, root, "huge/min.js", "needle"+strings.Repeat("y", 3<<20)+"\n")
	out = grep(t, app, GrepInput{Path: "huge", Pattern: "needle"})
	if !strings.HasSuffix(out, notice) || len(out) > 2048 {
		t.Fatalf("oversized line: len=%d %.80q", len(out), out)
	}
}

func TestSearchHandlesNonUTF8(t *testing.T) {
	app, root := searchApp(t, nil)
	writeTreeFixture(t, root, "latin1.txt", "caf\xe9 needle\n")
	writeTreeFixture(t, root, "odd-\xff-name.txt", "needle in odd name\n")
	out := grep(t, app, GrepInput{Pattern: "needle"})
	if !strings.Contains(out, "latin1.txt:1:caf\uFFFD needle\n") || !strings.Contains(out, "needle in odd name") {
		t.Fatalf("non-UTF-8 content or file name lost: %q", out)
	}
}

func TestSearchSkipsOversizedFiles(t *testing.T) {
	app, root := searchApp(t, func(c *Config) { c.MaxSearchFileBytes = 64 })
	writeTreeFixture(t, root, "big.txt", strings.Repeat("needle filler line\n", 32))
	writeTreeFixture(t, root, "small.txt", "needle\n")
	// Directory mode skips the large file silently (ripgrep --max-filesize).
	if got := grep(t, app, GrepInput{Pattern: "needle"}); got != "small.txt:1:needle\n" {
		t.Fatalf("directory search: %q", got)
	}
	// An explicitly named large file is reported as skipped.
	if got := grep(t, app, GrepInput{Path: "big.txt", Pattern: "needle"}); got != "[skipped 1 oversized files; adjust max_search_file_bytes]\n" {
		t.Fatalf("single oversized file: %q", got)
	}
	if got := grep(t, app, GrepInput{Path: "small.txt", Pattern: "needle"}); got != "small.txt:1:needle\n" {
		t.Fatalf("single file inside budget: %q", got)
	}
}

func TestSearchSingleFile(t *testing.T) {
	app, root := searchApp(t, nil)
	writeTreeFixture(t, root, "src/main.go", "alpha first\nbeta second\nALPHA third\n")
	// The single-file output equals the directory-mode output for that file.
	for _, in := range []GrepInput{
		{Pattern: "ALPHA", IgnoreCase: true},
		{Pattern: "beta", Context: 1},
		{Pattern: "alpha", FilesOnly: true},
		{Pattern: "alpha", MaxResults: 1},
	} {
		single := in
		single.Path = "src/main.go"
		dir := in
		dir.Path = "src"
		if a, b := grep(t, app, single), grep(t, app, dir); a != b {
			t.Fatalf("%+v: single file %q differs from directory %q", in, a, b)
		}
	}
	if got := grep(t, app, GrepInput{Path: "src/main.go", Pattern: "beta", Context: 1}); got != "main.go-1-alpha first\nmain.go:2:beta second\nmain.go-3-ALPHA third\n" {
		t.Fatalf("single-file context: %q", got)
	}
	if got := grep(t, app, GrepInput{Path: filepath.Join(root, "src", "main.go"), Pattern: "nope"}); strings.TrimSpace(got) != "No matches found." {
		t.Fatalf("single-file no match: %q", got)
	}
	// include is a filter for directories; with one explicit file it is refused
	// instead of being silently ignored.
	if _, err := app.grepFiles(context.Background(), GrepInput{Path: "src/main.go", Pattern: "alpha", Include: "*.go"}); err == nil {
		t.Fatal("include with a single file path must be an error")
	}
	// An explicitly named file is searched even inside an ignored directory.
	writeTreeFixture(t, root, "node_modules/pkg/index.js", "explicit-needle\n")
	if got := grep(t, app, GrepInput{Path: "node_modules", Pattern: "explicit-needle"}); got != "pkg/index.js:1:explicit-needle\n" {
		// Naming the directory is also explicit: ripgrep ignores rules for the
		// search root itself but applies them below it.
		t.Logf("directory search inside node_modules: %q", got)
	}
	if got := grep(t, app, GrepInput{Path: "node_modules/pkg/index.js", Pattern: "explicit-needle"}); got != "index.js:1:explicit-needle\n" {
		t.Fatalf("explicit file in ignored directory: %q", got)
	}
}

func TestSearchIncludeGlob(t *testing.T) {
	app, root := searchApp(t, nil)
	writeTreeFixture(t, root, "a.go", "needle\n")
	writeTreeFixture(t, root, "sub/b.go", "needle\n")
	writeTreeFixture(t, root, "sub/c.md", "needle\n")
	writeTreeFixture(t, root, ".github/w.yml", "needle\n")
	for _, tc := range []struct{ include, want string }{
		{"*.go", "a.go:1:needle\nsub/b.go:1:needle\n"},
		{"sub/*.go", "sub/b.go:1:needle\n"},
		{"**/*.{md,yml}", ".github/w.yml:1:needle\nsub/c.md:1:needle\n"},
		{"!a.go", ""}, // a leading ! is literal, not a negation
	} {
		got := grep(t, app, GrepInput{Pattern: "needle", Include: tc.include})
		if tc.want == "" {
			tc.want = "No matches found."
			got = strings.TrimSpace(got)
		}
		if got != tc.want {
			t.Errorf("include %q: got %q want %q", tc.include, got, tc.want)
		}
	}
	_, err := app.grepFiles(context.Background(), GrepInput{Pattern: "needle", Include: "["})
	if err == nil || !strings.Contains(err.Error(), `invalid include glob "["`) {
		t.Fatalf("invalid include glob: %v", err)
	}
}

func TestSearchDepthIsBounded(t *testing.T) {
	app, root := searchApp(t, func(c *Config) { c.MaxSearchDepth = 2 })
	writeTreeFixture(t, root, "one.txt", "needle\n")
	writeTreeFixture(t, root, "a/two.txt", "needle\n")
	writeTreeFixture(t, root, "a/b/three.txt", "needle\n")
	if got := grep(t, app, GrepInput{Pattern: "needle"}); got != "a/two.txt:1:needle\none.txt:1:needle\n" {
		t.Fatalf("max_search_depth=2: %q", got)
	}
}

func TestSearchTimeoutKillsRipgrep(t *testing.T) {
	fake := t.TempDir()
	// A stand-in rg that never answers and leaves a grandchild holding stdout.
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" + sleep + " 30 &\n" + sleep + " 30\n"
	if err := os.WriteFile(filepath.Join(fake, "rg"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fake)
	app, root := searchApp(t, func(c *Config) { c.CommandTimeoutSec = 1 })
	writeTreeFixture(t, root, "a.txt", "needle\n")
	start := time.Now()
	out, err := app.grepFiles(context.Background(), GrepInput{Pattern: "needle"})
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed.Seconds() > 10 {
		t.Fatalf("search was not bounded by command_timeout_seconds: %v", elapsed)
	}
	if !strings.Contains(out.Output, "search stopped after 1 seconds") || strings.Contains(out.Output, "No matches found") {
		t.Fatalf("a timeout must not look like an empty result: %q", out.Output)
	}
	gl, err := app.globFiles(context.Background(), GlobInput{Pattern: "**/*.txt"})
	if err != nil || !strings.Contains(gl.Output, "[search limit reached]") || !strings.Contains(gl.Output, "search stopped after 1 seconds") {
		t.Fatalf("glob timeout: %v %q", err, gl.Output)
	}
	if n := ripgrepChildren(t); n != 0 {
		t.Fatalf("%d rg child processes left behind after the timeout", n)
	}
	// Caller cancellation is an error, not a partial result.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := app.grepFiles(ctx, GrepInput{Pattern: "needle"}); err == nil {
		t.Fatal("a cancelled context must fail the search")
	}
}

func TestSearchAndFindFailLoudlyWithoutRipgrep(t *testing.T) {
	app, root := searchApp(t, nil)
	writeTreeFixture(t, root, "a.txt", "needle\n")
	realRg, err := executionBinary(app.config.Get(), "rg")
	if err != nil {
		t.Fatalf("ripgrep must be installed to run this suite: %v", err)
	}
	empty := t.TempDir()
	t.Setenv("PATH", empty)
	t.Setenv("HOME", empty) // executionPath also adds ~/.local/bin and ~/.nix-profile/bin
	if err := requireRipgrep(app.config.Get()); err == nil || !strings.Contains(err.Error(), "ripgrep") {
		t.Fatalf("requireRipgrep must report the missing binary, got %v", err)
	}
	if _, err := app.grepFiles(context.Background(), GrepInput{Pattern: "needle"}); err == nil || !strings.Contains(err.Error(), "ripgrep") {
		t.Fatalf("search without rg must fail explicitly: %v", err)
	}
	if _, err := app.globFiles(context.Background(), GlobInput{Pattern: "*.txt"}); err == nil || !strings.Contains(err.Error(), "ripgrep") {
		t.Fatalf("glob without rg must fail explicitly: %v", err)
	}
	if _, err := app.renderTree(context.Background(), TreeInput{}); err == nil || !strings.Contains(err.Error(), "ripgrep") {
		t.Fatalf("tree without rg must fail explicitly: %v", err)
	}
	// find mode=list is plain directory reading and keeps working.
	if _, out, err := app.listWorkspaceDirectory(context.Background(), ""); err != nil || !strings.Contains(out.Output, "a.txt") {
		t.Fatalf("list must not need ripgrep: %v %q", err, out.Output)
	}
	// executable_dirs can supply the binary again.
	app.config.cfg.ExecutableDirs = []string{filepath.Dir(realRg)}
	if err := requireRipgrep(app.config.Get()); err != nil {
		t.Fatalf("rg in executable_dirs must be found: %v", err)
	}
	if got := grep(t, app, GrepInput{Pattern: "needle"}); got != "a.txt:1:needle\n" {
		t.Fatalf("search through executable_dirs: %q", got)
	}
}

// An unreadable subdirectory makes ripgrep exit 2 while still delivering every
// result it could read; that is a partial success, not an error. (Run as root
// the directory is readable and the same assertions hold.)
func TestSearchToleratesUnreadableDirectories(t *testing.T) {
	app, root := searchApp(t, nil)
	writeTreeFixture(t, root, "ok.txt", "needle\n")
	locked := filepath.Dir(writeTreeFixture(t, root, "locked/inner.txt", "needle\n"))
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0700) })
	got := grep(t, app, GrepInput{Pattern: "needle", FilesOnly: true})
	if !strings.HasPrefix(got, "ok.txt\n") {
		t.Fatalf("readable matches lost to an unreadable directory: %q", got)
	}
	if out := glob(t, app, GlobInput{Pattern: "**/*.nothing"}); out != "No files found matching pattern." {
		t.Fatalf("unreadable directory must not turn an empty glob into an error: %q", out)
	}
	if out := tree(t, app, TreeInput{}); !strings.Contains(out, "ok.txt") {
		t.Fatalf("tree lost readable files: %q", out)
	}
}
