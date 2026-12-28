package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func boolPtr(v bool) *bool { return &v }

func TestGlobRootRelativeSemantics(t *testing.T) {
	app, root := searchApp(t, nil)
	for _, f := range []string{"main.go", "util.go", "readme.md", "src/a.go", "src/sub/b.go", "src/sub/c.md", "资料/报告中.txt", "资料/报告英.md", "资料/报告日.txt", "{a,b}.txt", "filea.txt", "filex.txt"} {
		writeTreeFixture(t, root, f, "x")
	}
	for _, tc := range []struct{ pattern, want string }{
		{"*.go", "main.go\nutil.go\n"},                            // one level only
		{"**/*.go", "main.go\nsrc/a.go\nsrc/sub/b.go\nutil.go\n"}, // any depth, including the root
		{"src/**/*.go", "src/a.go\nsrc/sub/b.go\n"},               // anchored
		{"src/*.go", "src/a.go\n"},                                // slash anchors to the root
		{"*.{go,md}", "main.go\nreadme.md\nutil.go\n"},            // braces
		{"资料/报告{中,英}.{txt,md}", "资料/报告中.txt\n资料/报告英.md\n"},        // unicode literals and braces
		{"资料/报告*.txt", "资料/报告中.txt\n资料/报告日.txt\n"},                // * spans multi-byte characters
		{`\{a,b\}.txt`, "{a,b}.txt\n"},                            // escapes
		{"file[!x].txt", "filea.txt\n"},                           // negated class
		{"**", ""},                                                // everything (checked separately)
		{"nothing/**/*.zz", "No files found matching pattern."},
	} {
		got := glob(t, app, GlobInput{Pattern: tc.pattern})
		if tc.pattern == "**" {
			if n := strings.Count(got, "\n"); n != 12 {
				t.Errorf("** lists %d files: %q", n, got)
			}
			continue
		}
		if got != tc.want {
			t.Errorf("glob %q: got %q want %q", tc.pattern, got, tc.want)
		}
	}
	// Results are relative to the selected path.
	if got := glob(t, app, GlobInput{Path: "src", Pattern: "**/*.go"}); got != "a.go\nsub/b.go\n" {
		t.Fatalf("scoped glob: %q", got)
	}
	// A pattern is not matched against the part of the path above the root.
	if got := glob(t, app, GlobInput{Path: "src", Pattern: "src/*.go"}); got != "No files found matching pattern." {
		t.Fatalf("pattern must be relative to path: %q", got)
	}
	// A leading "!" or "#" is part of the file name, not a negation or comment.
	writeTreeFixture(t, root, "#note.txt", "x")
	writeTreeFixture(t, root, "!bang.txt", "x")
	if got := glob(t, app, GlobInput{Pattern: "#note.txt"}); got != "#note.txt\n" {
		t.Fatalf("hash pattern: %q", got)
	}
	if got := glob(t, app, GlobInput{Pattern: "!bang.txt"}); got != "!bang.txt\n" {
		t.Fatalf("bang pattern: %q", got)
	}
}

func TestGlobInvalidPatternIsAnError(t *testing.T) {
	app, root := searchApp(t, nil)
	writeTreeFixture(t, root, "a.go", "x")
	for _, pattern := range []string{"[", "src/[unclosed", "a{b", "**/*.[z-a]"} {
		out, err := app.globFiles(context.Background(), GlobInput{Pattern: pattern})
		if err == nil {
			t.Fatalf("invalid glob %q accepted: %q", pattern, out.Output)
		}
		if !strings.Contains(err.Error(), "invalid glob pattern "+strconv.Quote(pattern)+":") {
			t.Fatalf("invalid glob %q error wording: %v", pattern, err)
		}
		if strings.Contains(out.Output, "No files found") {
			t.Fatalf("invalid glob %q reported as no match", pattern)
		}
	}
	if _, err := app.globFiles(context.Background(), GlobInput{Pattern: strings.Repeat("a", maxGlobPatternBytes+1)}); err == nil {
		t.Fatal("over-long glob accepted")
	}
	// Deeply nested alternates stay cheap: ripgrep compiles them linearly.
	if got := glob(t, app, GlobInput{Pattern: strings.Repeat("{a,b}", 800)}); !strings.Contains(got, "No files found") {
		t.Fatalf("alternate-heavy glob: %q", got)
	}
}

func TestGlobHiddenFilesNeedAnExplicitDotSegment(t *testing.T) {
	app, root := searchApp(t, nil)
	writeTreeFixture(t, root, "visible.go", "x")
	writeTreeFixture(t, root, ".hidden.go", "x")
	writeTreeFixture(t, root, ".dotdir/inner.go", "x")
	writeTreeFixture(t, root, "sub/.hid.go", "x")
	writeTreeFixture(t, root, ".github/workflows/ci.yml", "x")
	writeTreeFixture(t, root, ".git/config", "x")

	for _, tc := range []struct{ pattern, want string }{
		{"*.go", "visible.go\n"},
		{"**/*.go", "visible.go\n"},
		{"**", "visible.go\n"},
		{".*.go", ".hidden.go\n"},
		{".dotdir/*.go", ".dotdir/inner.go\n"},
		{".github/**/*.yml", ".github/workflows/ci.yml\n"},
		{"**/.hid.go", "sub/.hid.go\n"},
		{".git/**", "No files found matching pattern."}, // .git is always pruned
	} {
		if got := glob(t, app, GlobInput{Pattern: tc.pattern}); got != tc.want {
			t.Errorf("glob %q: got %q want %q", tc.pattern, got, tc.want)
		}
	}
}

func TestGlobIsSortedAndBounded(t *testing.T) {
	app, root := searchApp(t, func(c *Config) { c.MaxOutputBytes = 1500 })
	for i := 0; i < 200; i++ {
		writeTreeFixture(t, root, "file-"+strconv.Itoa(i)+".txt", "x")
	}
	out := glob(t, app, GlobInput{Pattern: "*.txt"})
	if len(out) > 1500 || !strings.HasSuffix(out, "[search limit reached]\n") {
		t.Fatalf("output must be capped with a marker, len=%d", len(out))
	}
	ls := lines(out)
	for i := 1; i < len(ls)-1; i++ {
		if ls[i-1] >= ls[i] {
			t.Fatalf("unsorted output at %d: %q then %q", i, ls[i-1], ls[i])
		}
	}

	few, root2 := searchApp(t, func(c *Config) { c.MaxSearchEntries = 3 })
	for i := 0; i < 10; i++ {
		writeTreeFixture(t, root2, "budget-"+strconv.Itoa(i)+".txt", "x")
	}
	out = glob(t, few, GlobInput{Pattern: "budget-*.txt"})
	if !strings.HasSuffix(out, "[search limit reached]\n") || strings.Count(out, "budget-") != 3 {
		t.Fatalf("max_search_entries must cap the listing: %q", out)
	}
	// The same cap yields the same files every time (rg --sort=path).
	if again := glob(t, few, GlobInput{Pattern: "budget-*.txt"}); again != out {
		t.Fatalf("capped listing is not deterministic: %q vs %q", out, again)
	}

	deep, root3 := searchApp(t, func(c *Config) { c.MaxSearchDepth = 2 })
	writeTreeFixture(t, root3, "a/top.go", "x")
	writeTreeFixture(t, root3, "a/b/deep.go", "x")
	if got := glob(t, deep, GlobInput{Pattern: "**/*.go"}); got != "a/top.go\n[search limit reached]\n" {
		t.Fatalf("max_search_depth must cap the walk and say so: %q", got)
	}
}

func TestIgnoreRulesAreRipgrepNative(t *testing.T) {
	app, root := searchApp(t, nil)
	gitInit(t, root)
	writeTreeFixture(t, root, ".gitignore", "secret.txt\nignored.txt\nlogs/\n")
	writeTreeFixture(t, root, "src/main.go", "package p // marker")
	writeTreeFixture(t, root, "secret.txt", "marker")
	writeTreeFixture(t, root, "ignored.txt", "marker")
	writeTreeFixture(t, root, "logs/today.log", "marker")
	writeTreeFixture(t, root, "node_modules/pkg/index.js", "marker")
	writeTreeFixture(t, root, "src/nested/.gitignore", "hidden.go\n")
	writeTreeFixture(t, root, "src/nested/hidden.go", "marker")
	writeTreeFixture(t, root, "src/nested/visible.go", "marker")

	for name, got := range map[string]string{
		"search": grep(t, app, GrepInput{Pattern: "marker", FilesOnly: true}),
		"tree":   tree(t, app, TreeInput{Depth: 5}),
	} {
		for _, ignored := range []string{"secret.txt", "today.log", "logs", "node_modules", "hidden.go"} {
			if strings.Contains(got, ignored) {
				t.Errorf("%s surfaced ignored path %q:\n%s", name, ignored, got)
			}
		}
		for _, want := range []string{"main.go", "visible.go"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s lost %q:\n%s", name, want, got)
			}
		}
	}
	// A caller glob can never re-include a .gitignore'd file or re-enter
	// an ignored directory in the returned results.
	if got := glob(t, app, GlobInput{Pattern: "**/*.log"}); got != "No files found matching pattern." {
		t.Fatalf("a glob must not enter ignored directories: %q", got)
	}
	if got := glob(t, app, GlobInput{Pattern: "**/*.js"}); got != "No files found matching pattern." {
		t.Fatalf("a glob must not enter node_modules: %q", got)
	}
	if got := glob(t, app, GlobInput{Pattern: "*.txt"}); got != "No files found matching pattern." {
		t.Fatalf(".gitignore'd names must stay ignored under an explicit glob: %q", got)
	}
	if got := glob(t, app, GlobInput{Pattern: "src/**/*.go"}); got != "src/main.go\nsrc/nested/visible.go\n" {
		t.Fatalf("a nested .gitignore must stay effective under an explicit glob: %q", got)
	}

	// Native ripgrep semantics: .gitignore only applies inside a git repository.
	plain, plainRoot := searchApp(t, nil)
	writeTreeFixture(t, plainRoot, ".gitignore", "secret.txt\n")
	writeTreeFixture(t, plainRoot, "secret.txt", "marker")
	if got := grep(t, plain, GrepInput{Pattern: "marker", FilesOnly: true}); got != "secret.txt\n" {
		t.Fatalf(".gitignore outside a git repository must not apply: %q", got)
	}
}

// TestIncludeAndGlobNeverResurrectIgnoredFiles pins the 2.2.2 contract: a
// caller's include/glob is a narrowing filter, not a ripgrep override, so
// files named by .gitignore stay invisible to search(include=...) and to
// find(mode=glob) alike.
func TestIncludeAndGlobNeverResurrectIgnoredFiles(t *testing.T) {
	app, root := searchApp(t, nil)
	gitInit(t, root)
	writeTreeFixture(t, root, ".gitignore", "secret.txt\nignored.txt\ngenerated/\n")
	for _, rel := range []string{
		"keep.txt", "notes.go", "sub/kept.txt",
		"secret.txt", "ignored.txt", "sub/secret.txt", "generated/out.txt",
	} {
		writeTreeFixture(t, root, rel, "needle\n")
	}

	if got := grep(t, app, GrepInput{Pattern: "needle", Include: "*.txt"}); got != "keep.txt:1:needle\nsub/kept.txt:1:needle\n" {
		t.Fatalf("search include must respect .gitignore: %q", got)
	}
	if got := grep(t, app, GrepInput{Pattern: "needle", Include: "**/*.txt", FilesOnly: true}); got != "keep.txt\nsub/kept.txt\n" {
		t.Fatalf("search include must respect .gitignore at depth: %q", got)
	}
	if got := glob(t, app, GlobInput{Pattern: "*.txt"}); got != "keep.txt\n" {
		t.Fatalf("find glob (*.txt, one level) must respect .gitignore: %q", got)
	}
	if got := glob(t, app, GlobInput{Pattern: "**/*.txt"}); got != "keep.txt\nsub/kept.txt\n" {
		t.Fatalf("find glob (**/*.txt) must respect .gitignore: %q", got)
	}
	if got := grep(t, app, GrepInput{Pattern: "needle", Include: "*.go"}); got != "notes.go:1:needle\n" {
		t.Fatalf("include *.go: %q", got)
	}
	// Naming an ignored file as the path is explicit and still searches it.
	if got := grep(t, app, GrepInput{Path: "secret.txt", Pattern: "needle"}); got != "secret.txt:1:needle\n" {
		t.Fatalf("an explicit single-file search must still work: %q", got)
	}
	// A malformed glob is still reported, never silently treated as no match.
	if _, err := app.grepFiles(context.Background(), GrepInput{Pattern: "needle", Include: "["}); err == nil || !strings.Contains(err.Error(), `invalid include glob "["`) {
		t.Fatalf("invalid include glob must stay an error: %v", err)
	}
	if _, err := app.globFiles(context.Background(), GlobInput{Pattern: "["}); err == nil || !strings.Contains(err.Error(), `invalid glob pattern "["`) {
		t.Fatalf("invalid find glob must stay an error: %v", err)
	}
	// A newline would inject extra filter rules, so multi-line globs are refused.
	if _, err := app.grepFiles(context.Background(), GrepInput{Pattern: "needle", Include: "*.txt\n!secret.txt"}); err == nil {
		t.Fatal("multi-line include glob accepted")
	}
	if _, err := app.globFiles(context.Background(), GlobInput{Pattern: "*.txt\n!secret.txt"}); err == nil {
		t.Fatal("multi-line find glob accepted")
	}
}

func TestIncludeFilterLeavesNoTemporaryFiles(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	app, root := searchApp(t, nil)
	writeTreeFixture(t, root, "a.txt", "needle\n")
	_ = grep(t, app, GrepInput{Pattern: "needle", Include: "src/*.txt"})
	_ = glob(t, app, GlobInput{Pattern: "src/*.txt"})
	// A malformed glob still installs the filter before ripgrep rejects it.
	if _, err := app.globFiles(context.Background(), GlobInput{Pattern: "src/["}); err == nil {
		t.Fatal("invalid glob accepted")
	}
	if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 0 {
		t.Fatalf("temporary include filters left behind: %v %v", entries, err)
	}
}

func TestDefaultIgnoredNames(t *testing.T) {
	names := []string{"node_modules", ".git", "dist", "build", "out", ".next", ".nuxt", ".svelte-kit", ".turbo", "coverage", "__pycache__", ".venv", "venv", ".cache"}
	app, root := searchApp(t, nil)
	writeTreeFixture(t, root, "keep.txt", "marker")
	for _, n := range names {
		writeTreeFixture(t, root, n+"/inner/file.txt", "marker")
		writeTreeFixture(t, root, "pkg/"+n+"/nested.txt", "marker") // at any depth
	}
	if got := grep(t, app, GrepInput{Pattern: "marker", FilesOnly: true}); got != "keep.txt\n" {
		t.Fatalf("default names must be pruned by search: %q", got)
	}
	if got := glob(t, app, GlobInput{Pattern: "**/*.txt"}); got != "keep.txt\n" {
		t.Fatalf("default names must be pruned by glob: %q", got)
	}
	if got := tree(t, app, TreeInput{Depth: 6}); got != ".\n└── keep.txt" {
		t.Fatalf("default names must be pruned by tree: %q", got)
	}
	// A *file* called like a default directory is not hidden.
	writeTreeFixture(t, root, "bin/build", "marker")
	if got := glob(t, app, GlobInput{Pattern: "bin/*"}); got != "bin/build\n" {
		t.Fatalf("a file named build must stay visible: %q", got)
	}
}

func TestIgnoreConfigKeys(t *testing.T) {
	populate := func(root string) {
		gitInit(t, root)
		writeTreeFixture(t, root, ".gitignore", "ignored.txt\n")
		writeTreeFixture(t, root, "ignored.txt", "marker")
		writeTreeFixture(t, root, "dist/out.js", "marker")
		writeTreeFixture(t, root, "node_modules/p/i.js", "marker")
		writeTreeFixture(t, root, "src/keep.txt", "marker")
		writeTreeFixture(t, root, "src/skip.log", "marker")
		writeTreeFixture(t, root, "docs/private/key.txt", "marker")
		writeTreeFixture(t, root, "docs/public/page.txt", "marker")
		writeTreeFixture(t, root, ".git/hooks/x", "marker")
	}
	search := func(t *testing.T, ig *IgnoreConfig) string {
		app, root := searchApp(t, func(c *Config) { c.Ignore = ig })
		populate(root)
		return grep(t, app, GrepInput{Pattern: "marker", FilesOnly: true})
	}
	t.Run("defaults", func(t *testing.T) {
		if got := search(t, nil); got != "docs/private/key.txt\ndocs/public/page.txt\nsrc/keep.txt\nsrc/skip.log\n" {
			t.Fatalf("%q", got)
		}
	})
	t.Run("use_gitignore=false", func(t *testing.T) {
		got := search(t, &IgnoreConfig{UseGitignore: boolPtr(false)})
		if !strings.Contains(got, "ignored.txt\n") || strings.Contains(got, "dist/") || strings.Contains(got, ".git/") {
			t.Fatalf("%q", got)
		}
	})
	t.Run("use_default_patterns=false", func(t *testing.T) {
		got := search(t, &IgnoreConfig{UseDefaultPatterns: boolPtr(false)})
		if !strings.Contains(got, "dist/out.js\n") {
			t.Fatalf("default names must be searchable again: %q", got)
		}
		if strings.Contains(got, "node_modules") || strings.Contains(got, ".git/") || strings.Contains(got, "ignored.txt") {
			t.Fatalf("node_modules and .git are always pruned, and .gitignore still applies: %q", got)
		}
	})
	t.Run("custom_patterns", func(t *testing.T) {
		got := search(t, &IgnoreConfig{CustomPatterns: []string{"# comment", "", "*.log", "docs/private/"}})
		if got != "docs/public/page.txt\nsrc/keep.txt\n" {
			t.Fatalf("%q", got)
		}
	})
	t.Run("custom patterns apply to glob and tree", func(t *testing.T) {
		app, root := searchApp(t, func(c *Config) { c.Ignore = &IgnoreConfig{CustomPatterns: []string{"*.log"}} })
		populate(root)
		if got := glob(t, app, GlobInput{Pattern: "src/*"}); got != "src/keep.txt\n" {
			t.Fatalf("glob: %q", got)
		}
		if got := tree(t, app, TreeInput{Path: "src"}); got != ".\n└── keep.txt" {
			t.Fatalf("tree: %q", got)
		}
	})
	t.Run("invalid custom pattern is reported as configuration", func(t *testing.T) {
		app, root := searchApp(t, func(c *Config) { c.Ignore = &IgnoreConfig{CustomPatterns: []string{"["}} })
		populate(root)
		_, err := app.globFiles(context.Background(), GlobInput{Pattern: "**/*.txt"})
		if err == nil || !strings.Contains(err.Error(), "in config") {
			t.Fatalf("a bad custom ignore pattern must not be blamed on the glob: %v", err)
		}
	})
	t.Run("include never overrides gitignore", func(t *testing.T) {
		// An include can only narrow the repository's visible files.
		app, root := searchApp(t, nil)
		populate(root)
		got := grep(t, app, GrepInput{Pattern: "marker", Include: "*.txt", FilesOnly: true})
		if got != "docs/private/key.txt\ndocs/public/page.txt\nsrc/keep.txt\n" {
			t.Fatalf("%q", got)
		}
	})
}

func TestIgnoreConfigArgsAndValidation(t *testing.T) {
	args := strings.Join(Config{}.ripgrepIgnoreArgs(), " ")
	for _, want := range []string{"--no-ignore-global", "--glob=!.git", "--glob=!node_modules/", "--glob=!dist/", "--glob=!.cache/"} {
		if !strings.Contains(args, want) {
			t.Errorf("default args lack %q: %s", want, args)
		}
	}
	if strings.Contains(args, "--no-ignore-vcs") {
		t.Errorf("gitignore must be on by default: %s", args)
	}
	off := Config{Ignore: &IgnoreConfig{UseGitignore: boolPtr(false), UseDefaultPatterns: boolPtr(false), CustomPatterns: []string{" *.tmp ", "#c", ""}}}
	args = strings.Join(off.ripgrepIgnoreArgs(), " ")
	if !strings.Contains(args, "--no-ignore-vcs") || strings.Contains(args, "dist/") || !strings.Contains(args, "--glob=!.git") || !strings.HasSuffix(args, "--glob=!*.tmp") {
		t.Errorf("unexpected args: %s", args)
	}

	if err := (&IgnoreConfig{CustomPatterns: []string{"!keep.txt"}}).validate(); err == nil {
		t.Error("negated custom pattern must be rejected, not silently misread")
	}
	if err := (&IgnoreConfig{CustomPatterns: make([]string, maxCustomIgnorePatterns+1)}).validate(); err == nil {
		t.Error("too many custom patterns accepted")
	}
	if err := (&IgnoreConfig{CustomPatterns: []string{strings.Repeat("a", maxCustomIgnoreBytes+1)}}).validate(); err == nil {
		t.Error("oversized custom patterns accepted")
	}
	if err := (*IgnoreConfig)(nil).validate(); err != nil {
		t.Error(err)
	}
}

func TestTreeContract(t *testing.T) {
	app, root := searchApp(t, nil)
	writeTreeFixture(t, root, "z.txt", "x")
	writeTreeFixture(t, root, "a/b/c.txt", "x")
	writeTreeFixture(t, root, "a/d.txt", "x")
	writeTreeFixture(t, root, ".hidden/h.txt", "x")
	if err := os.MkdirAll(filepath.Join(root, "emptydir", "inner"), 0700); err != nil {
		t.Fatal(err)
	}
	writeTreeFixture(t, root, "only-ignored/x.log", "x")
	writeTreeFixture(t, root, ".gitignore", "*.log\n")
	gitInit(t, root)

	// Directories first, then files, each sorted; markers and slashes as before.
	want := ".\n" +
		"├── .hidden/\n" +
		"│   └── h.txt\n" +
		"├── a/\n" +
		"│   ├── b/\n" +
		"│   │   └── c.txt\n" +
		"│   └── d.txt\n" +
		"├── .gitignore\n" +
		"└── z.txt"
	if got := tree(t, app, TreeInput{}); got != want {
		t.Fatalf("tree:\n%s\nwant:\n%s", got, want)
	}
	// Empty directories and directories holding only ignored files are omitted.
	if got := tree(t, app, TreeInput{}); strings.Contains(got, "emptydir") || strings.Contains(got, "only-ignored") {
		t.Fatalf("directories without a listed file must not appear:\n%s", got)
	}
	// depth=1 shows the top level; a directory appears because ripgrep lists a
	// file one level below it.
	if got := tree(t, app, TreeInput{Depth: 1}); got != ".\n├── .hidden/\n├── a/\n├── .gitignore\n└── z.txt" {
		t.Fatalf("depth 1:\n%s", got)
	}
	if got := tree(t, app, TreeInput{Depth: 2}); strings.Contains(got, "c.txt") || !strings.Contains(got, "│   ├── b/\n│   └── d.txt") {
		t.Fatalf("depth 2:\n%s", got)
	}
	// Deterministic: identical output across runs.
	first := tree(t, app, TreeInput{Depth: 3})
	for i := 0; i < 5; i++ {
		if again := tree(t, app, TreeInput{Depth: 3}); again != first {
			t.Fatalf("tree is not deterministic:\n%s\n--\n%s", first, again)
		}
	}
	// A directory whose only files lie deeper than depth+1 levels is not listed.
	writeTreeFixture(t, root, "deep/l1/l2/l3/f.txt", "x")
	for _, depth := range []int{2, 3} {
		if got := tree(t, app, TreeInput{Depth: depth}); strings.Contains(got, "deep/") {
			t.Fatalf("contract: a directory needs a listed file within depth+1 levels (depth=%d):\n%s", depth, got)
		}
	}
	if got := tree(t, app, TreeInput{Depth: 4}); !strings.Contains(got, "deep/\n│   └── l1/\n│       └── l2/\n│           └── l3/\n") || strings.Contains(got, "f.txt") {
		t.Fatalf("deep/ must appear at depth 4, with files shown only down to depth 4:\n%s", got)
	}
	// Selecting a subdirectory renders relative to it.
	if got := tree(t, app, TreeInput{Path: "a"}); got != ".\n├── b/\n│   └── c.txt\n└── d.txt" {
		t.Fatalf("subdirectory tree:\n%s", got)
	}
	if got := tree(t, app, TreeInput{Path: "emptydir"}); got != "." {
		t.Fatalf("empty directory tree: %q", got)
	}
}

func TestTreeBoundsAndErrors(t *testing.T) {
	app, root := searchApp(t, func(c *Config) { c.MaxSearchDepth = 4; c.MaxSearchEntries = 5 })
	for i := 0; i < 20; i++ {
		writeTreeFixture(t, root, "f"+strconv.Itoa(i)+".txt", "x")
	}
	got := tree(t, app, TreeInput{})
	if !strings.Contains(got, "(stopped at 5 nodes; lower depth or select a subdirectory)") || strings.Count(got, "──") != 5 {
		t.Fatalf("max_search_entries must stop the tree:\n%s", got)
	}
	if _, err := app.renderTree(context.Background(), TreeInput{Depth: 5}); err == nil || !strings.Contains(err.Error(), "depth exceeds max_search_depth") {
		t.Fatalf("depth above max_search_depth: %v", err)
	}
	if _, err := app.renderTree(context.Background(), TreeInput{Path: "f0.txt"}); err == nil {
		t.Fatal("tree of a file accepted")
	}
	// depth=0 (omitted) keeps the documented default; a negative depth is an
	// explicit error instead of being silently rewritten to the default.
	if got, want := tree(t, app, TreeInput{Depth: 0}), tree(t, app, TreeInput{}); got != want {
		t.Fatalf("depth 0 must use the default:\n%s\n--\n%s", got, want)
	}
	for _, depth := range []int{-1, -3} {
		if _, err := app.renderTree(context.Background(), TreeInput{Depth: depth}); err == nil || !strings.Contains(err.Error(), "depth must be >= 0") {
			t.Fatalf("depth %d: %v", depth, err)
		}
	}

	small, root2 := searchApp(t, func(c *Config) { c.MaxOutputBytes = 1024 })
	for i := 0; i < 100; i++ {
		writeTreeFixture(t, root2, "file-with-a-long-name-"+strconv.Itoa(i)+".txt", "x")
	}
	if got := tree(t, small, TreeInput{}); len(got) > 1024 || !strings.Contains(got, "(stopped at") {
		t.Fatalf("tree must respect max_output_bytes: len=%d", len(got))
	}
}

func TestListDoesNotFilterIgnoredEntries(t *testing.T) {
	app, root := searchApp(t, nil)
	gitInit(t, root)
	writeTreeFixture(t, root, ".gitignore", "secret.txt\n")
	writeTreeFixture(t, root, "secret.txt", "x")
	writeTreeFixture(t, root, "node_modules/p.js", "x")
	writeTreeFixture(t, root, "dist/o.js", "x")
	writeTreeFixture(t, root, "src/a.go", "x")
	_, out, err := app.listWorkspaceDirectory(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"dir\t-\t.git/", "dir\t-\tnode_modules/", "dir\t-\tdist/", "dir\t-\tsrc/", "file\t1B\tsecret.txt", "file\t11B\t.gitignore"} {
		if !strings.Contains(out.Output, want) {
			t.Errorf("list is verbatim and must contain %q:\n%s", want, out.Output)
		}
	}
	// Listing an "ignored" directory works too.
	if _, out, err := app.listWorkspaceDirectory(context.Background(), "node_modules"); err != nil || !strings.Contains(out.Output, "file\t1B\tp.js") {
		t.Fatalf("list inside node_modules: %v %q", err, out.Output)
	}
}

// ---- sandbox ---------------------------------------------------------------

func TestSearchSandbox(t *testing.T) {
	app, root := searchApp(t, nil)
	outside := t.TempDir()
	const sentinel = "OUTSIDE_SENTINEL"
	writeTreeFixture(t, outside, "secret.txt", sentinel+"\n")
	writeTreeFixture(t, outside, "sub/deep.txt", sentinel+"\n")
	writeTreeFixture(t, root, "inside.txt", "inside "+sentinel[:7]+"\n")
	symlink := func(target, name string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	symlink(outside, "escape-dir")
	symlink(filepath.Join(outside, "secret.txt"), "escape-file.txt")
	symlink("../"+filepath.Base(outside), "relative-escape")
	symlink("inside.txt", "in-tree-link.txt") // not followed either: ripgrep never follows

	ctx := context.Background()
	assertNoLeak := func(what, out string, err error) {
		t.Helper()
		if strings.Contains(out, sentinel) || strings.Contains(out, "secret.txt") || strings.Contains(out, "deep.txt") {
			t.Errorf("%s leaked outside content: %q", what, out)
		}
	}

	t.Run("search root that is a symlink outside work_root is refused", func(t *testing.T) {
		for _, p := range []string{"escape-dir", "escape-dir/sub", "relative-escape", "escape-file.txt", "escape-dir/secret.txt"} {
			g, err := app.grepFiles(ctx, GrepInput{Path: p, Pattern: sentinel})
			if err == nil {
				t.Errorf("search accepted %q: %q", p, g.Output)
			}
			assertNoLeak("search "+p, g.Output, err)
			f, err := app.globFiles(ctx, GlobInput{Path: p, Pattern: "**"})
			if err == nil {
				t.Errorf("glob accepted %q: %q", p, f.Output)
			}
			assertNoLeak("glob "+p, f.Output, err)
			tr, err := app.renderTree(ctx, TreeInput{Path: p})
			if err == nil {
				t.Errorf("tree accepted %q: %q", p, tr.Output)
			}
			assertNoLeak("tree "+p, tr.Output, err)
			_, l, err := app.listWorkspaceDirectory(ctx, p)
			if err == nil {
				t.Errorf("list accepted %q: %q", p, l.Output)
			}
		}
	})

	t.Run("symlinks inside the tree are not traversed", func(t *testing.T) {
		g := grep(t, app, GrepInput{Pattern: sentinel})
		assertNoLeak("search", g, nil)
		if g != "" && strings.TrimSpace(g) != "No matches found." {
			t.Errorf("search must not report matches through symlinks: %q", g)
		}
		if got := grep(t, app, GrepInput{Pattern: "inside"}); got != "inside.txt:1:inside OUTSIDE\n" {
			t.Errorf("in-tree symlink must not be searched twice: %q", got)
		}
		f := glob(t, app, GlobInput{Pattern: "**"})
		assertNoLeak("glob", f, nil)
		if f != "inside.txt\n" {
			t.Errorf("glob must list real files only: %q", f)
		}
		tr := tree(t, app, TreeInput{Depth: 5})
		assertNoLeak("tree", tr, nil)
		if tr != ".\n└── inside.txt" {
			t.Errorf("tree must show real entries only: %q", tr)
		}
		fo := grep(t, app, GrepInput{Pattern: sentinel, FilesOnly: true})
		assertNoLeak("search files_only", fo, nil)
	})

	t.Run("dot-dot and absolute escapes are refused", func(t *testing.T) {
		for _, p := range []string{"../" + filepath.Base(outside), "..", "sub/../../" + filepath.Base(outside), outside, filepath.Join(outside, "secret.txt"), "/etc"} {
			if g, err := app.grepFiles(ctx, GrepInput{Path: p, Pattern: sentinel}); err == nil {
				t.Errorf("search accepted %q: %q", p, g.Output)
			}
			if f, err := app.globFiles(ctx, GlobInput{Path: p, Pattern: "**"}); err == nil {
				t.Errorf("glob accepted %q: %q", p, f.Output)
			}
			if tr, err := app.renderTree(ctx, TreeInput{Path: p}); err == nil {
				t.Errorf("tree accepted %q: %q", p, tr.Output)
			}
		}
	})

	t.Run("symlinked work_root parent components do not widen the root", func(t *testing.T) {
		// A directory that is itself a symlink to another directory inside
		// work_root is allowed; one that leaves work_root is not (above).
		writeTreeFixture(t, root, "real/data.txt", "linked-needle\n")
		symlink("real", "link-to-real")
		if got, err := app.grepFiles(ctx, GrepInput{Path: "link-to-real", Pattern: "linked-needle"}); err != nil || got.Output != "data.txt:1:linked-needle\n" {
			t.Errorf("in-root directory symlink: %v %q", err, got.Output)
		}
	})
}

// TestRipgrepCommandLine records the real command line and working directory
// that reach ripgrep, using a stand-in rg: no --follow, config disabled, the
// search root passed as "." (or the pre-opened file descriptor), and the child
// started inside the verified directory.
func TestRipgrepCommandLine(t *testing.T) {
	fake, record := t.TempDir(), t.TempDir()
	script := "#!/bin/sh\n" +
		"n=$$; prefix=\n" +
		"for arg do case $arg in '--glob=src/*.txt') prefix=names-;; esac; done\n" +
		"printf '%s\\n' \"$@\" > " + record + "/${prefix}args.$n\n" +
		"pwd -P > " + record + "/${prefix}cwd.$n\n" +
		"if [ -r /proc/self/fd/3 ]; then echo yes > " + record + "/fd3.$n; fi\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(fake, "rg"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fake)
	app, root := searchApp(t, nil)
	writeTreeFixture(t, root, "sub/file.txt", "x")
	realSub, err := filepath.EvalSymlinks(filepath.Join(root, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	read := func(prefix string) []string {
		t.Helper()
		files, _ := filepath.Glob(filepath.Join(record, prefix+".*"))
		if len(files) != 1 {
			t.Fatalf("%s records: %v", prefix, files)
		}
		raw, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		os.Remove(files[0])
		return lines(string(raw))
	}
	check := func(what string, args []string, wantTail ...string) {
		t.Helper()
		for _, a := range args {
			if a == "--follow" || a == "-L" || a == "--no-ignore" {
				t.Errorf("%s: forbidden flag %q in %v", what, a, args)
			}
		}
		if len(args) == 0 || args[0] != "--no-config" {
			t.Errorf("%s: user config must be disabled first: %v", what, args)
		}
		if tail := args[len(args)-len(wantTail):]; strings.Join(tail, " ") != strings.Join(wantTail, " ") {
			t.Errorf("%s: command line must end with %v: %v", what, wantTail, args)
		}
		cwdRecord := "cwd"
		if what == "selector" {
			cwdRecord = "names-cwd"
		}
		if cwd := read(cwdRecord); len(cwd) != 1 || cwd[0] != realSub {
			t.Errorf("%s: rg must start inside the verified directory %s, got %v", what, realSub, cwd)
		}
	}
	grep(t, app, GrepInput{Path: "sub", Pattern: "x"})
	check("search", read("args"), "--", ".")
	glob(t, app, GlobInput{Path: "sub", Pattern: "*.txt"})
	args := read("args")
	check("basename glob", args, "--", ".")
	if !strings.Contains(strings.Join(args, "\n"), "--type-add=amg:*.txt\n") {
		t.Fatalf("missing native basename filter: %v", args)
	}
	glob(t, app, GlobInput{Path: "sub", Pattern: "src/*.txt"})
	check("path glob", read("args"), "--", ".")
	names := read("names-args")
	check("selector", names, "--", ".")
	if !strings.Contains(strings.Join(names, "\n"), "--files\n--null\n--sort=path\n") {
		t.Errorf("expected a sorted names-only walk: %v", names)
	}
	if fd := read("fd3"); len(fd) != 1 {
		t.Errorf("the glob include filter must arrive as descriptor 3: %v", fd)
	}
	tree(t, app, TreeInput{Path: "sub"})
	check("tree", read("args"), "--", ".")
	grep(t, app, GrepInput{Path: "sub/file.txt", Pattern: "x"})
	check("single file", read("args"), "--", "/proc/self/fd/3")
	if fd := read("fd3"); len(fd) != 1 {
		t.Errorf("the verified file must arrive as descriptor 3: %v", fd)
	}
}

// TestConfigLoadValidatesIgnorePatterns proves the ignore block is checked when
// the config file is read, not only by the helper: a negated custom pattern is
// refused at start-up instead of silently misbehaving at search time.
func TestConfigLoadValidatesIgnorePatterns(t *testing.T) {
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte(strings.Repeat("x", 48)), 0600); err != nil {
		t.Fatal(err)
	}
	load := func(ig *IgnoreConfig) error {
		b, err := json.Marshal(Config{
			Listen: "127.0.0.1:3100", WorkRoot: dir, StateDir: filepath.Join(dir, "state"),
			SkillsRoot: filepath.Join(dir, "skills"), TokenFile: token, Ignore: ig,
			MaxFileBytes: 300 * 1024 * 1024, MaxOutputBytes: 128 * 1024, CommandTimeoutSec: 60,
		})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "config.json")
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		_, err = readConfig(path)
		return err
	}
	if err := load(&IgnoreConfig{UseGitignore: boolPtr(false), CustomPatterns: []string{"*.log", "tmp/"}}); err != nil {
		t.Fatalf("valid ignore block rejected: %v", err)
	}
	if err := load(&IgnoreConfig{CustomPatterns: []string{"*.log", "!keep.log"}}); err == nil || !strings.Contains(err.Error(), "negated") {
		t.Fatalf("negated custom pattern must be rejected at load, got %v", err)
	}
	if err := load(&IgnoreConfig{CustomPatterns: make([]string, maxCustomIgnorePatterns+1)}); err == nil {
		t.Fatal("too many custom patterns accepted at load")
	}
}
