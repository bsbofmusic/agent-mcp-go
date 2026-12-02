package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// Search inputs intentionally retain CodexFree's names and optional defaults.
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
}

const (
	// A glob longer than this is rejected before ripgrep is started.
	maxGlobPatternBytes = 4096
	// Longest single path record read from `rg --files --null`.
	rgPathRecordMax = 1 << 20
)

// ---- shared file listing (find glob / find tree) -------------------------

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
	if opt.include != "" {
		includeArgs, cleanup, err := includeFilterArgs(opt.globLabel, opt.userGlob, opt.include)
		if err != nil {
			return out, err
		}
		defer cleanup()
		args = append(args, includeArgs...)
	}
	args = append(args, c.ripgrepIgnoreArgs()...)
	if !opt.hidden {
		// Last glob wins: keep dot paths out even when include would match them.
		args = append(args, "--glob=!.*")
	}
	args = append(args, "--", ".")
	var buf bytes.Buffer
	res, err := runRipgrep(ctx, c, target, args, func(r *bufio.Reader) (bool, error) {
		for {
			rec, tooLong, err := readRecord(r, 0, rgPathRecordMax, &buf)
			if err == io.EOF {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			if tooLong {
				return true, nil
			}
			p := rgDisplayPath(string(rec))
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
			if gerr, ok := rgGlobError(res, opt.globLabel, opt.userGlob, "!"+includeFilterProbePrefix+opt.include); ok {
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
		if strings.HasPrefix(segment, ".") {
			return true
		}
	}
	return false
}

// globDepth is the deepest level a pattern can match, or 0 when it is unbounded
// or cannot be proven cheaply. A bound lets rg stop descending early.
func globDepth(pattern string) int {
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
	paths := listing.paths[:0:0]
	for _, p := range listing.paths {
		if strings.Count(p, "/") >= c.MaxSearchDepth {
			limitReached = true // deeper than max_search_depth
			continue
		}
		paths = append(paths, p)
	}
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
	display     string // fixed display name for single-file search

	out     strings.Builder
	pending strings.Builder // current file's lines, committed on a text `end`
	path    string

	matches     int // committed + pending match count (files in files_only)
	fileMatches int
	lastMatch   int
	capped      bool // max_results reached, collecting trailing context
	overflow    bool // output budget exhausted
	summary     bool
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
	return g.path + sep + strconv.Itoa(m.Data.LineNumber) + sep + text + "\n"
}

func (g *grepCollector) handle(m *rgMessage) (stop bool) {
	switch m.Type {
	case "begin":
		g.path = g.display
		if g.path == "" {
			g.path = rgDisplayPath(m.Data.Path.String())
		}
		g.pending.Reset()
		g.fileMatches, g.lastMatch = 0, 0
	case "match":
		if g.capped || g.overflow {
			return false
		}
		line := g.path + "\n"
		if !g.filesOnly {
			line = g.format(":", m)
		}
		if !g.add(line) {
			return false
		}
		g.matches++
		g.fileMatches++
		g.lastMatch = m.Data.LineNumber
		if g.maxResults > 0 && g.matches >= g.maxResults {
			g.capped = true
		}
	case "context":
		if g.overflow {
			return false
		}
		if g.capped {
			// Only the trailing context of the last allowed match is kept.
			n := m.Data.LineNumber
			if n <= g.lastMatch || n-g.lastMatch > g.context {
				return false
			}
		}
		g.add(g.format("-", m))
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
		g.flush()
		g.fileMatches = 0
		if g.capped || g.overflow {
			return true
		}
	case "summary":
		g.summary = true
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
		return TextOut{}, errors.New("maxResults must be nonnegative")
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
	include := ""
	if in.Include != "" {
		include = globArgument(in.Include)
		includeArgs, cleanup, err := includeFilterArgs("include glob", in.Include, include)
		if err != nil {
			return TextOut{}, err
		}
		defer cleanup()
		args = append(args, includeArgs...)
	}
	args = append(args, c.ripgrepIgnoreArgs()...)
	if single {
		args = append(args, "--", "/proc/self/fd/3")
	} else {
		args = append(args, "--", ".")
	}

	limitNote := "[search limit reached]\n"
	tNote := timeoutNote(c)
	noteReserve := len(limitNote) + len(tNote)
	if noteReserve >= c.MaxOutputBytes {
		noteReserve = max(0, c.MaxOutputBytes)
	}
	g := &grepCollector{
		maxBytes: c.MaxOutputBytes, noteReserve: noteReserve,
		maxResults: in.MaxResults, context: in.Context, filesOnly: in.FilesOnly,
	}
	if single {
		g.display = target.name
	}
	// A JSON record of this size cannot fit the output budget even if it is
	// all escaped text, so reading it any further would only waste memory.
	recordMax := 6*c.MaxOutputBytes + 64<<10
	var buf bytes.Buffer
	res, err := runRipgrep(ctx, c, target, args, func(r *bufio.Reader) (bool, error) {
		for {
			rec, tooLong, err := readRecord(r, '\n', recordMax, &buf)
			if err == io.EOF {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			if tooLong {
				g.pending.Reset()
				g.overflow = true
				return true, nil
			}
			var m rgMessage
			if err := json.Unmarshal(rec, &m); err != nil {
				return false, fmt.Errorf("unreadable ripgrep output: %w", err)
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
			if gerr, ok := rgGlobError(res, "include glob", in.Include, "!"+includeFilterProbePrefix+include); ok {
				return TextOut{}, gerr
			}
		}
		return TextOut{}, rgFailure(res)
	}
	limit := g.capped || g.overflow
	out := g.out.String()
	if out == "" && !limit && !res.timedOut {
		return TextOut{Output: "No matches found."}, nil
	}
	if limit && len(out)+len(limitNote) <= c.MaxOutputBytes {
		out += limitNote
	}
	if res.timedOut && len(out)+len(tNote) <= c.MaxOutputBytes {
		out += tNote
	}
	return TextOut{Output: out}, nil
}
