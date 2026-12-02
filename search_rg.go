package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// search and find(mode=glob|tree) run on ripgrep. This file owns everything
// that touches the rg process: locating the binary, proving the target is
// inside work_root, starting the child under a process group with a deadline,
// and reading its streamed output with bounded memory.

const ripgrepName = "rg"

// requireRipgrep is the start-up gate. There is no fallback engine: without rg
// the search tools cannot work, so the server refuses to start.
func requireRipgrep(c Config) error {
	_, err := ripgrepBinary(c)
	return err
}

func ripgrepBinary(c Config) (string, error) {
	path, err := executionBinary(c, ripgrepName)
	if err != nil {
		return "", fmt.Errorf("ripgrep (%s) is required by the search and find tools but was not found: put it in PATH or executable_dirs (for Nix, add pkgs.ripgrep to the service wrapper): %w", ripgrepName, err)
	}
	return path, nil
}

// rgTarget is a search root that has already been proven to live inside
// work_root. The directory (or file) is held as an open descriptor obtained
// through os.Root, so the kernel enforced containment and a later symlink swap
// on the path cannot redirect ripgrep: the child starts inside the descriptor.
type rgTarget struct {
	dir  *os.File // verified directory; becomes the child's working directory
	file *os.File // verified regular file for single-file search, child fd 3
	name string   // base name of the single file, used for display
	size int64    // size of the single file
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
		return nil, err
	}
	if info.IsDir() {
		dir, err := workspace.Open(rel)
		if err != nil {
			return nil, err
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
	parent, err := workspace.Open(filepath.Dir(rel))
	if err != nil {
		file.Close()
		return nil, err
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

// runRipgrep starts rg for target and hands its stdout to consume. The call is
// bounded by command_timeout_seconds and the caller's context. Whatever the
// reason it returns, the child and its process group have been killed and the
// child has been reaped, and stdout has been closed.
func runRipgrep(ctx context.Context, c Config, target *rgTarget, args []string, consume func(*bufio.Reader) (bool, error)) (rgResult, error) {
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

	cmd := executionCommand(runCtx, bin, args...)
	cmd.Env = executionEnvironment(c)
	cmd.Dir = fmt.Sprintf("/proc/self/fd/%d", target.dir.Fd())
	if target.file != nil {
		cmd.ExtraFiles = []*os.File{target.file}
	}
	stderr := &boundedBuffer{limit: 16 << 10}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return res, err
	}
	if err := cmd.Start(); err != nil {
		return res, err
	}
	// The child owns its own copies of the descriptors now.
	target.Close()

	stop, consumeErr := consume(bufio.NewReaderSize(stdout, 64<<10))
	if stop || consumeErr != nil {
		cancelRun() // kills the whole process group
	}
	_ = waitExecution(cmd)
	res.stopped = stop
	res.stderr, res.stderrTruncated = stderr.Snapshot()
	res.stderr = strings.TrimSpace(res.stderr)
	if cmd.ProcessState != nil {
		res.exitCode = cmd.ProcessState.ExitCode()
	} else {
		res.exitCode = -1
	}
	if !stop {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if timeoutCtx.Err() != nil {
			res.timedOut = true
			return res, nil
		}
	}
	if consumeErr != nil {
		return res, consumeErr
	}
	return res, nil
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

// includeFilterArgs turns the caller's include glob into ripgrep arguments that
// narrow a walk without overriding the repository's own ignore rules.
//
// A positive --glob is an override: ripgrep applies it above .gitignore, so
// `-g '*.txt'` resurrects a .gitignore'd secret.txt and breaks the documented
// "skip .gitignore'd" contract. An additional ignore file is applied after
// .gitignore/.ignore and at lower precedence, so a whitelist in it can only
// narrow what those files already allow and can never re-include what they
// ignore. The filter therefore ignores every path, keeps directory traversal,
// and whitelists exactly the caller's glob.
//
// ripgrep reports a malformed glob in an ignore file only as a silent exit 1,
// so the same glob is passed once more as a negated override under a literal
// ".." segment. That copy is parsed like any other glob (malformed input stays
// a loud, attributable error) and can never match. includeGlob is already in
// ripgrep's gitignore dialect; the caller runs cleanup once the child exits.
func includeFilterArgs(label, userGlob, includeGlob string) ([]string, func(), error) {
	if strings.ContainsAny(includeGlob, "\n\r\x00") {
		return nil, nil, fmt.Errorf("invalid %s %q: must be one line without control characters", label, userGlob)
	}
	f, err := os.CreateTemp("", "agent-mcp-go-include-*.ignore")
	if err != nil {
		return nil, nil, fmt.Errorf("cannot create the temporary include filter: %w", err)
	}
	name := f.Name()
	cleanup := func() { _ = os.Remove(name) }
	_, writeErr := io.WriteString(f, "*\n!*/\n!"+includeGlob+"\n")
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		cleanup()
		return nil, nil, fmt.Errorf("cannot write the temporary include filter: %w", errors.Join(writeErr, closeErr))
	}
	return []string{
		"--ignore-file=" + name,
		"--glob=!" + includeFilterProbePrefix + includeGlob,
	}, cleanup, nil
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
// longer than max reports tooLong without buffering the rest of it.
func readRecord(r *bufio.Reader, sep byte, max int, buf *bytes.Buffer) (rec []byte, tooLong bool, err error) {
	buf.Reset()
	for {
		chunk, err := r.ReadSlice(sep)
		if buf.Len()+len(chunk) > max+1 {
			return nil, true, nil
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
	switch {
	case t.Text != nil:
		return *t.Text
	case t.Bytes != nil:
		raw, err := base64.StdEncoding.DecodeString(*t.Bytes)
		if err != nil {
			return ""
		}
		return strings.ToValidUTF8(string(raw), "\uFFFD")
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
func rgDisplayPath(p string) string { return strings.TrimPrefix(p, "./") }
