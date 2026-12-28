package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---- ignore config -------------------------------------------------------

// IgnoreConfig is the public "ignore" config block. Since v2.2.0 it is only
// translated into ripgrep arguments (see ripgrepIgnoreArgs); there is no Go
// ignore engine any more.
type IgnoreConfig struct {
	UseGitignore       *bool    `json:"use_gitignore,omitempty"`
	UseDefaultPatterns *bool    `json:"use_default_patterns,omitempty"`
	CustomPatterns     []string `json:"custom_patterns,omitempty"`
}

// defaultIgnoredDirNames are pruned unless use_default_patterns is false.
// .git and node_modules are pruned in every configuration.
var defaultIgnoredDirNames = []string{
	"node_modules", ".git", "dist", "build", "out", ".next", ".nuxt",
	".svelte-kit", ".turbo", "coverage", "__pycache__", ".venv", "venv", ".cache",
}

const (
	maxCustomIgnorePatterns = 4096
	maxCustomIgnoreBytes    = 1 << 20
)

// validate keeps the count/size bounds of custom_patterns and rejects the
// gitignore re-include form, which ripgrep's override globs cannot express:
// "-g '!x'" excludes, and a positive "-g x" would turn every search into a
// whitelist instead of re-including a path.
func (i *IgnoreConfig) validate() error {
	if i == nil {
		return nil
	}
	if len(i.CustomPatterns) > maxCustomIgnorePatterns {
		return errors.New("too many custom ignore patterns")
	}
	bytes := 0
	for _, pattern := range i.CustomPatterns {
		bytes += len(pattern)
		if strings.ContainsRune(pattern, '\x00') {
			return errors.New("custom ignore patterns must not contain NUL")
		}
		if strings.ContainsAny(pattern, "\r\n") {
			return errors.New("custom ignore patterns must be one line without control characters")
		}
		trimmed := strings.TrimSpace(pattern)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "!") {
			return errors.New("custom ignore patterns do not support the negated (!pattern) re-include form; ripgrep override globs can only exclude")
		}
		if err := validateIgnoreGlobSyntax(trimmed); err != nil {
			return fmt.Errorf("invalid custom ignore pattern %q: %w", trimmed, err)
		}
	}
	if bytes > maxCustomIgnoreBytes {
		return errors.New("custom ignore patterns exceed 1 MiB")
	}
	return nil
}

// validateIgnoreGlobSyntax catches malformed glob syntax in custom ignore
// patterns early during config validation so bad patterns cannot silently
// poison or fail searches later.
func validateIgnoreGlobSyntax(pattern string) error {
	inClass := false
	classAtStart := false      // true right after '[' so leading '!' or '^' can negate
	classLiteralClose := false // true right after '[', '[!', or '[^' so ']' is literal
	braceDepth := 0

	for i := 0; i < len(pattern); i++ {
		ch := pattern[i]
		if ch == '\\' {
			if i+1 >= len(pattern) {
				return errors.New("trailing backslash")
			}
			i++
			classAtStart = false
			classLiteralClose = false
			continue
		}
		if inClass {
			if classAtStart && (ch == '!' || ch == '^') {
				classAtStart = false
				continue
			}
			classAtStart = false
			if ch == ']' {
				if classLiteralClose {
					classLiteralClose = false
					continue
				}
				inClass = false
				continue
			}
			classLiteralClose = false
			continue
		}
		switch ch {
		case '[':
			inClass = true
			classAtStart = true
			classLiteralClose = true
		case '{':
			braceDepth++
		case '}':
			if braceDepth == 0 {
				return errors.New("unmatched '}'")
			}
			braceDepth--
		}
	}
	if inClass {
		return errors.New("unclosed '['")
	}
	if braceDepth > 0 {
		return errors.New("unclosed '{'")
	}
	return nil
}

// ripgrepIgnoreArgs maps the ignore config to ripgrep flags. The "--glob=!x"
// exclusions it returns must come after any include glob on the command line:
// ripgrep gives later globs precedence, so excludes then win over an include.
// Defaults come first and custom patterns last, so custom patterns have the
// highest precedence. Global git excludes are never read (hermetic result).
func (c Config) ripgrepIgnoreArgs() []string {
	ig := c.Ignore
	args := []string{"--no-ignore-global"}
	if ig != nil && ig.UseGitignore != nil && !*ig.UseGitignore {
		args = append(args, "--no-ignore-vcs")
	}
	args = append(args, "--glob=!.git", "--glob=!node_modules/")
	if ig == nil || ig.UseDefaultPatterns == nil || *ig.UseDefaultPatterns {
		for _, name := range defaultIgnoredDirNames {
			if name == ".git" || name == "node_modules" {
				continue
			}
			args = append(args, "--glob=!"+name+"/")
		}
	}
	if ig != nil {
		for _, pattern := range ig.CustomPatterns {
			pattern = strings.TrimSpace(pattern)
			if pattern == "" || strings.HasPrefix(pattern, "#") {
				continue
			}
			args = append(args, "--glob=!"+pattern)
		}
	}
	return args
}

// ---- ripgrep execution ---------------------------------------------------

// search and find(mode=glob|tree) run on ripgrep. This section owns everything
// that touches the rg process: locating the binary, proving the target is
// inside work_root, starting the child under a process group with a deadline,
// and reading its streamed output with bounded memory.

const ripgrepName = "rg"

// requireRipgrep lets startup diagnose the missing search dependency once.
func requireRipgrep(c Config) error {
	_, err := ripgrepBinary(c)
	return err
}

func ripgrepBinary(c Config) (string, error) {
	path, err := executionBinary(c, ripgrepName)
	if err != nil {
		return "", fmt.Errorf("ripgrep (%s) is required by search and find tree/glob: install it on the server PATH or set executable_dirs: %w", ripgrepName, err)
	}
	return path, nil
}

// rgTarget holds the directory and optional file opened through os.Root.
// Pass the verified descriptors to ripgrep without reopening the paths.
type rgTarget struct {
	dir  *os.File
	file *os.File
	name string // base name of the single file, used for display
	size int64
}

func (t *rgTarget) Close() {
	if t == nil {
		return
	}
	if t.dir != nil {
		t.dir.Close()
		t.dir = nil
	}
	if t.file != nil {
		t.file.Close()
		t.file = nil
	}
}

// openRgTarget resolves requested against work_root with the same helpers the
// other file tools use and returns an open handle to the directory (or, when
// allowFile is set, regular file). A path whose final component is a symlink
// is only accepted for directories that os.Root can resolve inside work_root.
func openRgTarget(c Config, requested string, allowFile bool) (*rgTarget, error) {
	abs, err := resolveConfigPath(c, requested)
	if err != nil {
		return nil, err
	}
	workspace, rel, err := openWorkspaceRoot(c, abs)
	if err != nil {
		return nil, err
	}
	defer workspace.Close()
	info, err := workspace.Stat(rel)
	if err != nil {
		return nil, workspacePathError(abs, err)
	}
	if info.IsDir() {
		dir, err := workspace.OpenFile(rel, os.O_RDONLY|nonblockReadFlag, 0)
		if err != nil {
			return nil, workspacePathError(abs, err)
		}
		opened, err := dir.Stat()
		if err != nil || !opened.IsDir() || !os.SameFile(info, opened) {
			dir.Close()
			return nil, errors.New("search path changed while it was being opened")
		}
		return &rgTarget{dir: dir}, nil
	}
	if !allowFile {
		return nil, errors.New("search path is not a directory")
	}
	// A single file is reached without following a symlink as its last
	// component, then opened through the Root and re-validated on the
	// descriptor, exactly like directory-mode reads.
	linfo, err := workspace.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if !linfo.Mode().IsRegular() || rel == "." {
		return nil, errors.New("search path is not a directory or regular file")
	}
	file, opened, err := openRootRegularFile(workspace, rel, linfo)
	if err != nil {
		return nil, err
	}
	parent, err := workspace.OpenFile(filepath.Dir(rel), os.O_RDONLY|nonblockReadFlag, 0)
	if err != nil {
		file.Close()
		return nil, err
	}
	if info, err := parent.Stat(); err != nil || !info.IsDir() {
		file.Close()
		parent.Close()
		return nil, errors.New("search parent directory changed while it was being opened")
	}
	return &rgTarget{dir: parent, file: file, name: linfo.Name(), size: opened.Size()}, nil
}

// rgResult describes how a ripgrep run ended.
type rgResult struct {
	stopped         bool   // the consumer stopped early and the child was killed
	timedOut        bool   // command_timeout_seconds elapsed; the child was killed
	exitCode        int    // rg exit code (-1 when killed by signal)
	stderr          string // bounded stderr text
	stderrTruncated bool   // stderr exceeded the bounded buffer
}

type rgStream struct {
	cmd    *execution
	stderr *boundedBuffer
	reader *bufio.Reader
}

func startRG(ctx context.Context, c Config, target *rgTarget, bin string, args []string, filter *os.File) (*rgStream, error) {
	cmd := ripgrepCommand(ctx, bin, target, args, filter)
	cmd.Env = executionEnvironment(c)
	stderr := &boundedBuffer{limit: 16 << 10}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &rgStream{cmd, stderr, bufio.NewReaderSize(stdout, 64<<10)}, nil
}

func (s *rgStream) wait() rgResult {
	_ = s.cmd.Wait()
	msg, truncated := s.stderr.Snapshot()
	return rgResult{exitCode: s.cmd.ProcessState.ExitCode(), stderr: strings.TrimSpace(msg), stderrTruncated: truncated}
}

// Both walks start in the same open directory and share one deadline. Only the
// normal, ignore-aware walk may read file contents. The optional second walk
// supplies matching names, never explicit paths to open.
func runRipgrep(ctx context.Context, c Config, target *rgTarget, args []string, pathGlob string, consume func(*bufio.Reader, *rgSelection) (bool, error)) (rgResult, error) {
	var res rgResult
	bin, err := ripgrepBinary(c)
	if err != nil {
		return res, err
	}
	timeout := time.Duration(c.CommandTimeoutSec) * time.Second
	timeoutCtx, cancelTimeout := context.WithTimeout(ctx, timeout)
	defer cancelTimeout()
	runCtx, cancelRun := context.WithCancel(timeoutCtx)
	defer cancelRun()

	var filter *os.File
	var selection *rgSelection
	if pathGlob != "" {
		// The extra ignore file reduces work, but repository exceptions can
		// override it. Intersect with rg's own full-path glob before any cap.
		filter, err = openRgFilter("*\n!*/\n!" + pathGlob + "\n")
		if err != nil {
			return res, err
		}
		names := []string{"--no-config", "--files", "--null", "--sort=path", "--hidden", "--glob=" + pathGlob}
		for _, arg := range args {
			if strings.HasPrefix(arg, "--max-depth=") || arg == "--glob=!.*" {
				names = append(names, arg)
			}
		}
		names = append(names, c.ripgrepIgnoreArgs()...)
		stream, err := startRG(runCtx, c, target, bin, append(names, "--", "."), nil)
		if err != nil {
			filter.Close()
			return res, err
		}
		selection = &rgSelection{stream: stream}
		defer func() {
			// Early stop, failed startup or a diagnostic on the main walk.
			if selection.stream != nil {
				cancelRun()
				selection.stream.wait()
			}
		}()
	}
	cmd, err := startRG(runCtx, c, target, bin, args, filter)
	target.Close()
	if filter != nil {
		filter.Close()
	}
	if err != nil {
		return res, err
	}

	stop, consumeErr := consume(cmd.reader, selection)
	if stop || consumeErr != nil {
		cancelRun()
	}
	res = cmd.wait()
	res.stopped = stop
	if selection != nil && selection.stream != nil && !stop && consumeErr == nil && !rgFatal(res) {
		// Even with zero matches the concurrent names walk can fail. Drain
		// unused names before Wait so a full pipe cannot deadlock the child.
		if _, consumeErr = io.Copy(io.Discard, selection.stream.reader); consumeErr == nil {
			consumeErr = selection.finish()
		}
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if timeoutCtx.Err() != nil {
		res.timedOut = true
		return res, nil
	}
	return res, consumeErr
}

// rgFatal reports whether the run failed rather than merely meeting unreadable
// paths. ripgrep exits 2 for both: a bad regex or glob prints a diagnostic that
// is not an I/O error, while unreadable entries print "(os error N)" lines and
// still leave valid results behind.
func rgFatal(res rgResult) bool {
	switch res.exitCode {
	case 0, 1:
		return false
	case 2:
		if res.stderr == "" {
			return true
		}
		lines := strings.Split(res.stderr, "\n")
		if res.stderrTruncated && len(lines) > 1 {
			lines = lines[:len(lines)-1]
		}
		for _, line := range lines {
			if strings.TrimSpace(line) != "" && !strings.Contains(line, "(os error ") {
				return true
			}
		}
		return false
	}
	return true
}

// rgFailure turns a failed run into an error carrying rg's own diagnostic
// (regex syntax errors, bad globs, ...).
func rgFailure(res rgResult) error {
	msg := strings.TrimSpace(strings.TrimPrefix(res.stderr, "rg: "))
	if msg == "" {
		msg = fmt.Sprintf("ripgrep exited with status %d", res.exitCode)
	}
	if strings.HasPrefix(msg, "regex parse error:") {
		if detail, _, ok := strings.Cut(msg, "\n\nConsider enabling PCRE2"); ok {
			msg = detail + "\nsearch uses Rust regex. Rewrite without lookaround or backreferences."
		}
	}
	return errors.New(msg)
}

// rgGlobError maps ripgrep's "error parsing glob" diagnostic to the stable
// "invalid <label> %q: ..." wording. Errors about globs the operator put in the
// ignore config are reported as such rather than blamed on the caller.
func rgGlobError(res rgResult, label, userPattern, passed string) (error, bool) {
	const marker = "error parsing glob '"
	i := strings.Index(res.stderr, marker)
	if i < 0 {
		return nil, false
	}
	rest := res.stderr[i+len(marker):]
	j := strings.Index(rest, "': ")
	if j < 0 {
		return nil, false
	}
	bad, reason := rest[:j], strings.TrimSpace(rest[j+3:])
	if k := strings.IndexByte(reason, '\n'); k >= 0 {
		reason = reason[:k]
	}
	if bad == passed {
		return fmt.Errorf("invalid %s %q: %s", label, userPattern, reason), true
	}
	return fmt.Errorf("invalid ignore pattern %q in config: %s", strings.TrimPrefix(bad, "!"), reason), true
}

// includeFilterProbePrefix makes the probe copy of a caller glob unmatchable:
// every path ripgrep emits is relative to the search root, so none contains a
// literal ".." segment.
const includeFilterProbePrefix = "../"

// A file type narrows even explicitly re-included files. rg checks types
// against basenames only. A colon is reserved in --type-add definitions.
func includeFilterArgs(args []string, label, userGlob, includeGlob string) ([]string, string, string, error) {
	if strings.ContainsAny(includeGlob, "\n\r\x00") {
		return nil, "", "", fmt.Errorf("invalid %s %q: must be one line without control characters", label, userGlob)
	}
	if includeGlob == "/" {
		return nil, "", "", fmt.Errorf("invalid %s %q: expected a file glob", label, userGlob)
	}
	base := strings.TrimPrefix(userGlob, "**/")
	if base != "" && !strings.ContainsAny(base, "/:") {
		return append(args, "--type-clear=amg", "--type-add=amg:"+base, "--type=amg"), "", base, nil
	}
	// Invalid patterns in an ignore file may be silent. Parse a nonmatching
	// override on the main command as well, even if it produces no records.
	probe := "!" + includeFilterProbePrefix + includeGlob
	return append(args, "--glob="+probe), includeGlob, probe, nil
}

// --sort=path walks sorted directory entries depth first. Comparing components
// (a/child before a.txt) lets us merge the two streams with one path of lookahead.
type rgSelection struct {
	stream *rgStream // nil after EOF and Wait
	buf    bytes.Buffer
	key    string
}

func (s *rgSelection) finish() error {
	res := s.stream.wait()
	s.stream = nil
	if rgFatal(res) {
		return rgFailure(res)
	}
	return nil
}

func (s *rgSelection) accepts(path string) (bool, error) {
	if s == nil {
		return true, nil
	}
	if s.stream == nil {
		return false, nil
	}
	want := strings.ReplaceAll(path, "/", "\x00")
	for s.key < want {
		rec, tooLong, err := readRecord(s.stream.reader, 0, rgPathRecordMax, &s.buf)
		if err == io.EOF {
			return false, s.finish()
		}
		if err != nil {
			return false, err
		}
		if tooLong {
			return false, errors.New("ripgrep path exceeds the record limit")
		}
		s.key = strings.ReplaceAll(rgDisplayPath(string(rec)), "/", "\x00")
	}
	return s.key == want, nil
}

func openRgFilter(rules string) (*os.File, error) {
	f, err := os.CreateTemp("", "agent-mcp-go-include-*.ignore")
	if err != nil {
		return nil, fmt.Errorf("cannot create the temporary include filter: %w", err)
	}
	if err := os.Remove(f.Name()); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("cannot unlink the temporary include filter: %w", err)
	}
	if _, err := io.WriteString(f, rules); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("cannot write the temporary include filter: %w", err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("cannot rewind the temporary include filter: %w", err)
	}
	return f, nil
}

func rgIgnoreFileArgs(args []string, path string) []string {
	pos := 0
	if len(args) > 0 && args[0] == "--no-config" {
		pos = 1
	}
	out := make([]string, 0, len(args)+1)
	out = append(out, args[:pos]...)
	out = append(out, "--ignore-file="+path)
	return append(out, args[pos:]...)
}

// globArgument converts a caller glob to ripgrep's gitignore dialect. A leading
// "!" or "#" would otherwise be read as negation or comment, and trailing
// spaces would be trimmed, so they are escaped to stay literal.
func globArgument(pattern string) string {
	if strings.HasPrefix(pattern, "!") || strings.HasPrefix(pattern, "#") {
		pattern = `\` + pattern
	}
	if strings.HasSuffix(pattern, " ") {
		pattern = pattern[:len(pattern)-1] + `\ `
	}
	return pattern
}

// readRecord reads one sep-terminated record without its terminator. A record
// longer than max returns its buffered prefix and tooLong. An unterminated
// fragment is discarded even when the reader is draining an oversized record.
func readRecord(r *bufio.Reader, sep byte, max int, buf *bytes.Buffer) (rec []byte, tooLong bool, err error) {
	buf.Reset()
	for {
		chunk, err := r.ReadSlice(sep)
		if buf.Len()+len(chunk) > max+1 {
			// A skipped file may contain an oversized match. Resume at the
			// next complete record without allocating the rest of the line.
			for err == bufio.ErrBufferFull {
				_, err = r.ReadSlice(sep)
			}
			if err != nil {
				return nil, false, err
			}
			return buf.Bytes(), true, nil
		}
		buf.Write(chunk)
		switch {
		case err == nil:
			b := buf.Bytes()
			return b[:len(b)-1], false, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			return nil, false, io.EOF
		default:
			return nil, false, err
		}
	}
}

// rgText is ripgrep's JSON "arbitrary data" object: valid UTF-8 arrives as
// "text", anything else as base64 "bytes".
type rgText struct {
	Text  *string `json:"text"`
	Bytes *string `json:"bytes"`
}

func (t rgText) String() string {
	return strings.ToValidUTF8(t.raw(), "\uFFFD")
}

func (t rgText) raw() string {
	switch {
	case t.Text != nil:
		return *t.Text
	case t.Bytes != nil:
		raw, err := base64.StdEncoding.DecodeString(*t.Bytes)
		if err != nil {
			return ""
		}
		return string(raw)
	}
	return ""
}

type rgMessage struct {
	Type string `json:"type"`
	Data struct {
		Path         rgText `json:"path"`
		Lines        rgText `json:"lines"`
		LineNumber   int    `json:"line_number"`
		BinaryOffset *int64 `json:"binary_offset"`
	} `json:"data"`
}

// rgDisplayPath strips the "./" ripgrep prints in front of every path found
// under ".", leaving a path relative to the search root.
func rgDisplayPath(p string) string { return strings.TrimPrefix(filepath.ToSlash(p), "./") }

// ---- search inputs and shared file listing -------------------------------

type GlobInput struct {
	Path    string `json:"path,omitempty"`
	Pattern string `json:"pattern"`
}

type GrepInput struct {
	Path       string `json:"path,omitempty"`
	Pattern    string `json:"pattern"`
	Context    int    `json:"context,omitempty"`
	FilesOnly  bool   `json:"filesOnly,omitempty"`
	IgnoreCase bool   `json:"ignoreCase,omitempty"`
	Include    string `json:"include,omitempty"`
	MaxResults int    `json:"maxResults,omitempty"`
	Grouped    bool   `json:"grouped,omitempty"`
}

const (
	// A glob longer than this is rejected before ripgrep is started.
	maxGlobPatternBytes = 4096
	// Longest single path record read from `rg --files --null`.
	rgPathRecordMax = 1 << 20
)

type rgListOptions struct {
	// include is a ripgrep glob (already in rg dialect) that selects files.
	include string
	// hidden lists dot files and directories; otherwise dot paths are excluded
	// even when include would match them.
	hidden bool
	// maxDepth bounds the walk; reportDepth bounds reported paths without
	// letting deeper probe entries consume maxPaths; maxPaths bounds listed files.
	maxDepth    int
	reportDepth int
	maxPaths    int
	// globLabel/userGlob name the caller's glob in "invalid <label> %q" errors.
	globLabel string
	userGlob  string
}

type rgListing struct {
	paths    []string
	limited  bool // maxPaths was exceeded and rg was stopped
	timedOut bool // command_timeout_seconds elapsed; the list is partial
}

// rgListFiles runs `rg --files` below target and returns slash-separated paths
// relative to it in rg's deterministic (--sort=path) walk order.
func rgListFiles(ctx context.Context, c Config, target *rgTarget, opt rgListOptions) (rgListing, error) {
	var out rgListing
	args := []string{"--no-config", "--files", "--null", "--sort=path"}
	if opt.maxDepth > 0 {
		args = append(args, "--max-depth="+strconv.Itoa(opt.maxDepth))
	}
	if opt.hidden {
		args = append(args, "--hidden")
	}
	var pathGlob, parsedGlob string
	if opt.include != "" {
		var err error
		args, pathGlob, parsedGlob, err = includeFilterArgs(args, opt.globLabel, opt.userGlob, opt.include)
		if err != nil {
			return out, err
		}
	}
	args = append(args, c.ripgrepIgnoreArgs()...)
	if !opt.hidden {
		// Last glob wins: keep dot paths out even when include would match them.
		args = append(args, "--glob=!.*")
	}
	args = append(args, "--", ".")
	var buf bytes.Buffer
	res, err := runRipgrep(ctx, c, target, args, pathGlob, func(r *bufio.Reader, selection *rgSelection) (bool, error) {
		for {
			rec, tooLong, err := readRecord(r, 0, rgPathRecordMax, &buf)
			if err == io.EOF {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			if tooLong {
				out.limited = true
				return true, nil
			}
			p := rgDisplayPath(string(rec))
			if match, err := selection.accepts(p); err != nil {
				return false, err
			} else if !match {
				continue
			}
			if opt.reportDepth > 0 && strings.Count(p, "/") >= opt.reportDepth {
				out.limited = true
				continue
			}
			if len(out.paths) >= opt.maxPaths {
				out.limited = true
				return true, nil
			}
			out.paths = append(out.paths, p)
		}
	})
	if err != nil {
		return out, err
	}
	out.timedOut = res.timedOut
	if !res.stopped && !res.timedOut && rgFatal(res) {
		if opt.globLabel != "" {
			if gerr, ok := rgGlobError(res, opt.globLabel, opt.userGlob, parsedGlob); ok {
				return out, gerr
			}
		}
		return out, rgFailure(res)
	}
	return out, nil
}

// ---- find mode=glob ------------------------------------------------------

// globToRg converts the find-glob contract (a pattern is relative to the search
// root) to ripgrep's gitignore dialect, where a pattern without a slash would
// match a base name at any depth. Anchoring it to the root keeps "*.go" at one
// level; "**/*.go" already contains a slash and reaches every depth.
func globToRg(pattern string) string {
	if !strings.Contains(pattern, "/") {
		pattern = "/" + pattern
	}
	return globArgument(pattern)
}

// globReachesDot reports whether the pattern names a dot segment explicitly.
// Only then may it reach hidden files and directories; wildcards never do.
func globReachesDot(pattern string) bool {
	for _, segment := range strings.Split(pattern, "/") {
		if segment == "." || segment == ".." {
			continue
		}
		if strings.HasPrefix(segment, ".") {
			return true
		}
	}
	return false
}

// globDepth is the deepest level a pattern can match, or 0 when it is unbounded
// or cannot be proven cheaply. A bound lets rg stop descending early.
func globDepth(pattern string) int {
	if !strings.Contains(pattern, "/") && pattern != "**" {
		return 1
	}
	if strings.ContainsAny(pattern, "{[\\") || strings.Contains(pattern, "**") {
		return 0
	}
	return strings.Count(strings.Trim(pattern, "/"), "/") + 1
}

func (a *App) globFiles(ctx context.Context, in GlobInput) (TextOut, error) {
	if in.Pattern == "" {
		return TextOut{}, errors.New("glob pattern is required")
	}
	if len(in.Pattern) > maxGlobPatternBytes {
		return TextOut{}, fmt.Errorf("invalid glob pattern: exceeds %d bytes", maxGlobPatternBytes)
	}
	c := a.config.Get()
	target, err := openRgTarget(c, in.Path, false)
	if err != nil {
		return TextOut{}, err
	}
	defer target.Close()
	depth := c.MaxSearchDepth + 1 // one extra level reveals depth truncation
	if d := globDepth(in.Pattern); d > 0 && d < depth {
		depth = d
	}
	include := globToRg(in.Pattern)
	listing, err := rgListFiles(ctx, c, target, rgListOptions{
		include: include, hidden: globReachesDot(in.Pattern),
		maxDepth: depth, reportDepth: c.MaxSearchDepth, maxPaths: c.MaxSearchEntries,
		globLabel: "glob pattern", userGlob: in.Pattern,
	})
	if err != nil {
		return TextOut{}, err
	}
	limitReached := listing.limited || listing.timedOut
	paths := listing.paths
	sort.Strings(paths)
	if len(paths) == 0 && !limitReached {
		return TextOut{Output: "No files found matching pattern."}, nil
	}
	limitNote := "[search limit reached]\n"
	tNote := timeoutNote(c)
	noteReserve := len(limitNote) + len(tNote)
	maxBytes := c.MaxOutputBytes
	var b strings.Builder
	for _, p := range paths {
		if b.Len()+len(p)+1+noteReserve > maxBytes {
			limitReached = true
			break
		}
		fmt.Fprintln(&b, p)
	}
	if limitReached && b.Len()+len(limitNote) <= maxBytes {
		b.WriteString(limitNote)
	}
	if listing.timedOut && b.Len()+len(tNote) <= maxBytes {
		b.WriteString(tNote)
	}
	return TextOut{Output: b.String()}, nil
}

func timeoutNote(c Config) string {
	return fmt.Sprintf("[search stopped after %d seconds (command_timeout_seconds); results are partial, narrow the path or pattern]\n", c.CommandTimeoutSec)
}

// ---- search --------------------------------------------------------------

// grepCollector turns ripgrep's JSON stream into the `rel:line:text` /
// `rel-line-text` output. It buffers one file at a time so a file in which rg
// detects a NUL byte (binary) contributes nothing, and it stops the stream as
// soon as a result or output bound is reached.
type grepCollector struct {
	maxBytes    int
	noteReserve int
	maxResults  int
	context     int
	filesOnly   bool
	grouped     bool
	display     string // fixed display name for single-file search

	out     strings.Builder
	pending strings.Builder // current file's lines, committed on a text `end`
	path    string

	matches     int // committed + pending match count (files in files_only)
	fileMatches int
	trailing    int  // lines left in the last allowed match's context
	capped      bool // max_results reached, collecting trailing context
	overflow    bool // output budget exhausted
}

func (g *grepCollector) full(extra int) bool {
	return g.out.Len()+g.pending.Len()+extra > g.maxBytes-g.noteReserve
}

func (g *grepCollector) flush() {
	g.out.WriteString(g.pending.String())
	g.pending.Reset()
}

// add appends a line to the current file's buffer; false means the output
// budget is exhausted (pending stays uncommitted until the file's `end` event
// proves it is not binary).
func (g *grepCollector) add(line string) bool {
	if g.overflow {
		return false
	}
	if g.full(len(line)) {
		g.overflow = true
		return false
	}
	g.pending.WriteString(line)
	return true
}

func (g *grepCollector) format(sep string, m *rgMessage) string {
	text := strings.TrimSuffix(m.Data.Lines.String(), "\n")
	prefix := g.path + sep
	if g.grouped {
		prefix = ""
		if g.pending.Len() == 0 {
			prefix = g.path + "\n"
		}
	}
	return prefix + strconv.Itoa(m.Data.LineNumber) + sep + text + "\n"
}

// With --context, rg emits each subsequent line in order, including matches.
// A match after the cap takes a position in that window but is not displayed.
func (g *grepCollector) keepLine(match bool) bool {
	if g.filesOnly || g.overflow {
		return false
	}
	if !g.capped {
		return true
	}
	if g.trailing == 0 {
		return false
	}
	g.trailing--
	return !match
}

func (g *grepCollector) handle(m *rgMessage) (stop bool) {
	switch m.Type {
	case "begin":
		g.path = g.display
		if g.path == "" {
			g.path = rgDisplayPath(m.Data.Path.String())
		}
		g.pending.Reset()
		g.fileMatches, g.trailing = 0, 0
	case "match":
		if !g.keepLine(true) || !g.add(g.format(":", m)) {
			return false
		}
		g.matches++
		g.fileMatches++
		if g.maxResults > 0 && g.matches >= g.maxResults {
			g.capped = true
			g.trailing = g.context
		}
	case "context":
		if g.keepLine(false) {
			g.add(g.format("-", m))
		}
	case "end":
		if m.Data.BinaryOffset != nil {
			// ripgrep found a NUL byte: binary files are not search results.
			g.pending.Reset()
			g.matches -= g.fileMatches
			g.capped = false
			g.overflow = false
			g.fileMatches = 0
			return false
		}
		// rg emits begin/end only for files with matches. Keep the end
		// event's binary check even for explicitly named files.
		if g.filesOnly {
			if !g.add(g.path + "\n") {
				return true
			}
			g.matches++
			g.capped = g.maxResults > 0 && g.matches >= g.maxResults
		}
		g.flush()
		g.fileMatches = 0
		if g.capped || g.overflow {
			return true
		}
	}
	return false
}

func (a *App) grepFiles(ctx context.Context, in GrepInput) (TextOut, error) {
	if in.Pattern == "" {
		return TextOut{}, errors.New("pattern is required")
	}
	if in.Context < 0 {
		return TextOut{}, errors.New("context must be >=0")
	}
	if in.MaxResults < 0 {
		return TextOut{}, errors.New("max_results must be nonnegative")
	}
	if len(in.Include) > maxGlobPatternBytes {
		return TextOut{}, fmt.Errorf("invalid include glob: exceeds %d bytes", maxGlobPatternBytes)
	}
	c := a.config.Get()
	target, err := openRgTarget(c, in.Path, true)
	if err != nil {
		return TextOut{}, err
	}
	defer target.Close()
	single := target.file != nil
	if single && in.Include != "" {
		return TextOut{}, errors.New("include cannot be combined with a single-file path; pass a directory or omit include")
	}
	if single && target.size > int64(c.MaxSearchFileBytes) {
		return TextOut{Output: "[skipped 1 oversized files; adjust max_search_file_bytes]\n"}, nil
	}

	args := []string{"--no-config", "--json", "--sort=path", "--hidden",
		"--max-filesize=" + strconv.Itoa(c.MaxSearchFileBytes)}
	if c.MaxSearchDepth > 0 {
		args = append(args, "--max-depth="+strconv.Itoa(c.MaxSearchDepth))
	}
	if in.IgnoreCase {
		args = append(args, "--ignore-case")
	}
	if in.FilesOnly {
		args = append(args, "--max-count=1")
	} else if in.Context > 0 {
		args = append(args, "--context="+strconv.Itoa(in.Context))
	}
	args = append(args, "--regexp="+in.Pattern)
	var pathGlob, parsedGlob string
	if in.Include != "" {
		args, pathGlob, parsedGlob, err = includeFilterArgs(args, "include glob", in.Include, globArgument(in.Include))
		if err != nil {
			return TextOut{}, err
		}
	}
	args = append(args, c.ripgrepIgnoreArgs()...)
	if single {
		args = append(args, "--", rgSingleFileArg)
	} else {
		args = append(args, "--", ".")
	}

	const countNote = "[search hit max_results. Increase max_results or set it to 0 for no count limit.]\n"
	const byteNote = "[search hit max_output_bytes. Narrow the path or pattern, or raise max_output_bytes in settings.]\n"
	tNote := timeoutNote(c)
	noteReserve := max(len(countNote), len(byteNote)) + len(tNote)
	if noteReserve >= c.MaxOutputBytes {
		noteReserve = max(0, c.MaxOutputBytes)
	}
	g := &grepCollector{
		maxBytes: c.MaxOutputBytes, noteReserve: noteReserve,
		maxResults: in.MaxResults, context: in.Context, filesOnly: in.FilesOnly, grouped: in.Grouped,
	}
	if single {
		g.display = target.name
	}
	// Leave space for path-only begin/end records even with a small text
	// budget. A Linux component has at most 255 bytes, plus a separator.
	recordMax := 6*max(c.MaxOutputBytes, 256*(c.MaxSearchDepth+1)) + 64<<10
	var buf bytes.Buffer
	res, err := runRipgrep(ctx, c, target, args, pathGlob, func(r *bufio.Reader, selection *rgSelection) (bool, error) {
		skip := false
		for {
			rec, tooLong, err := readRecord(r, '\n', recordMax, &buf)
			if err == io.EOF {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			if tooLong {
				// Only line events can exceed recordMax. rg writes their type
				// first. Keep earlier lines pending until end checks for binary.
				if !skip && g.keepLine(bytes.HasPrefix(rec, []byte(`{"type":"match"`))) {
					g.overflow = true
				}
				continue
			}
			var m rgMessage
			if err := json.Unmarshal(rec, &m); err != nil {
				return false, fmt.Errorf("unreadable ripgrep output: %w", err)
			}
			if m.Type == "begin" && selection != nil {
				match, err := selection.accepts(rgDisplayPath(m.Data.Path.raw()))
				if err != nil {
					return false, err
				}
				skip = !match
			}
			if skip {
				continue
			}
			if g.handle(&m) {
				return true, nil
			}
		}
	})
	if err != nil {
		return TextOut{}, err
	}
	if !res.stopped && !res.timedOut && rgFatal(res) {
		if in.Include != "" {
			if gerr, ok := rgGlobError(res, "include glob", in.Include, parsedGlob); ok {
				return TextOut{}, gerr
			}
		}
		return TextOut{}, rgFailure(res)
	}
	var limitNote string
	if g.overflow { // Trailing context can exhaust the byte budget after the count cap.
		limitNote = byteNote
	} else if g.capped {
		limitNote = countNote
	}
	out := g.out.String()
	if out == "" && limitNote == "" && !res.timedOut {
		return TextOut{Output: "No matches found."}, nil
	}
	if limitNote != "" && len(out)+len(limitNote) <= c.MaxOutputBytes {
		out += limitNote
	}
	if res.timedOut && len(out)+len(tNote) <= c.MaxOutputBytes {
		out += tNote
	}
	return TextOut{Output: out}, nil
}
