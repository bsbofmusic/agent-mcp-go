package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type boundedBuffer struct {
	mu        sync.Mutex
	b         bytes.Buffer
	total     int64 // Raw bytes since the last drain, including discarded output.
	limit     int
	truncated bool
	keepTail  bool // Shell only. Search diagnostics retain just the prefix.
	tailStart int
}

func newShellBuffer(global, tokens int) *boundedBuffer {
	limit := min(global, 32<<10)
	if tokens > 0 {
		limit = global
		if tokens <= global/4 { // Check before multiplying to avoid overflow.
			limit = min(global, max(256, tokens*4))
		}
	}
	return &boundedBuffer{limit: limit, keepTail: true}
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	b.total += int64(n)
	left := min(n, max(0, b.limit-b.b.Len()))
	b.b.Write(p[:left])
	if left == n {
		return n, nil
	}
	b.truncated = true
	if b.keepTail && b.limit > 0 {
		// Once full, keep the first fifth fixed and overwrite the rest in a ring.
		tail := b.b.Bytes()[b.limit/5:]
		p = p[max(left, n-len(tail)):]
		written := copy(tail[b.tailStart:], p)
		copy(tail, p[written:])
		b.tailStart = (b.tailStart + len(p)) % len(tail)
	}
	return n, nil
}

func (b *boundedBuffer) textLocked() string {
	if !b.keepTail || !b.truncated || b.limit == 0 {
		return b.b.String()
	}
	marker := "\n[... omitted ...]\n"
	if b.limit < 2*len(marker) {
		marker = "…"
	}
	if b.limit < len(marker) {
		return ""
	}
	data := b.b.Bytes()
	available := b.limit - len(marker)
	h := available / 5
	tailBytes := available - h
	// Trim partial runes at both sides of the gap, not at write boundaries.
	for h > 0 && !utf8.RuneStart(data[h]) {
		h--
	}
	tail := data[b.limit/5:]
	start := (b.tailStart + len(tail) - tailBytes) % len(tail)
	for start != b.tailStart && !utf8.RuneStart(tail[start]) {
		start = (start + 1) % len(tail)
	}
	var out strings.Builder
	out.Grow(b.limit)
	out.Write(data[:h])
	out.WriteString(marker)
	if start > b.tailStart {
		out.Write(tail[start:])
		start = 0
	}
	out.Write(tail[start:b.tailStart])
	return out.String()
}

func (b *boundedBuffer) Snapshot() (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.textLocked(), b.truncated
}

// Resident-command polls drain output incrementally. Resetting the bounded
// backing buffer on drain releases consumed bytes so long-lived sessions do not
// fill to limit and drop subsequent output.
func (b *boundedBuffer) Drain() (string, bool, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	text := b.textLocked()
	truncated := b.truncated
	tokens := int((b.total + 3) / 4)
	b.b.Reset()
	b.total = 0
	b.tailStart = 0
	b.truncated = false
	return text, truncated, tokens
}

type Session struct {
	ID           int64
	owner        string
	started      time.Time
	mu           sync.Mutex
	command      *execution
	stdin        *os.File
	inputGate    chan struct{}
	cancel       context.CancelFunc
	output       *boundedBuffer
	done         chan struct{}
	exitCode     int
	errorMessage string
	finished     time.Time
	manager      *SessionManager
}

type SessionManager struct {
	mu             sync.Mutex
	sessions       map[int64]*Session
	stopping       bool
	defaultYieldMS int
	maxYieldMS     int
	// Set before publishing the manager. Each wait takes one live snapshot.
	yieldBounds func() (int, int)
}
type CommandInput struct {
	Cmd             string `json:"cmd" jsonschema:"Shell command."`
	Workdir         string `json:"workdir,omitempty" jsonschema:"Working directory; absolute, or relative to the configured default working directory. Defaults to the default working directory."`
	YieldTimeMS     int    `json:"yield_time_ms,omitempty" jsonschema:"Wait up to configured max_yield_ms (default configured default_yield_ms, minimum 250ms), then return a session ID if still running."`
	TimeoutSeconds  int    `json:"timeout_seconds,omitempty" jsonschema:"Override timeout in seconds, maximum configured timeout."`
	Shell           string `json:"shell,omitempty"`
	MaxOutputTokens int    `json:"max_output_tokens,omitempty"`
}
type CommandOutput struct {
	Output             string  `json:"output"`
	SessionID          int64   `json:"session_id,omitempty"`
	Finished           bool    `json:"finished"`
	ExitCode           int     `json:"exit_code"`
	Error              string  `json:"error,omitempty"`
	Truncated          bool    `json:"truncated,omitempty"`
	OriginalTokenCount int     `json:"original_token_count"`
	WallTimeSeconds    float64 `json:"wall_time_seconds"`
	ChunkID            string  `json:"chunk_id,omitempty"`
}

func NewSessionManager() *SessionManager { return &SessionManager{sessions: map[int64]*Session{}} }
func randomID() (string, error) {
	b := make([]byte, 20)
	if _, e := rand.Read(b); e != nil {
		return "", e
	}
	return hex.EncodeToString(b), nil
}

// Keep the original numeric session_id schema but stop handing out trivially
// guessable process handles across clients sharing the same Bearer principal.
// 46 bits stay below 1e14, so the handle is always 13-14 decimal digits and
// never reaches the 15-digit range where float64 clients (and %.15g) lose
// precision or switch to scientific notation.
func randomNumericSessionID() (int64, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return 0, err
	}
	v := binary.BigEndian.Uint64(raw[:]) & ((uint64(1) << 46) - 1)
	if v < (uint64(1) << 40) {
		// Force the high bit so the handle still carries 40+ bits of entropy
		// and can never collide with a small sequential-looking integer.
		v |= uint64(1) << 40
	}
	return int64(v), nil
}

func (m *SessionManager) currentYieldBounds() (int, int) {
	var defaultMS, maxMS int
	if m != nil {
		if m.yieldBounds != nil {
			defaultMS, maxMS = m.yieldBounds()
		} else {
			m.mu.Lock()
			defaultMS, maxMS = m.defaultYieldMS, m.maxYieldMS
			m.mu.Unlock()
		}
	}
	if defaultMS <= 0 {
		defaultMS = 10000
	}
	if maxMS <= 0 {
		maxMS = 30000
	}
	return defaultMS, maxMS
}

func (s *Session) isFinished() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.finished.IsZero()
}

// Called with m.mu held. Never acquire m.mu while holding a session or buffer lock.
func (m *SessionManager) pruneFinishedLocked(now time.Time) (live int) {
	type retained struct {
		id       int64
		finished time.Time
		bytes    int
	}
	var completed []retained
	total := 0
	for id, s := range m.sessions {
		s.mu.Lock()
		finished := s.finished
		s.mu.Unlock()
		switch {
		case finished.IsZero():
			live++
		case now.Sub(finished) > 30*time.Minute:
			delete(m.sessions, id)
		default:
			s.output.mu.Lock()
			size := s.output.b.Cap() // Reset retains the backing array.
			s.output.mu.Unlock()
			completed = append(completed, retained{id, finished, size})
			total += size
		}
	}
	const maxCount, maxBytes = 64, 16 << 20
	if len(completed) > maxCount || total > maxBytes {
		slices.SortFunc(completed, func(a, b retained) int { return a.finished.Compare(b.finished) })
		for len(completed) > maxCount || total > maxBytes {
			oldest := completed[0]
			delete(m.sessions, oldest.id)
			total -= oldest.bytes
			completed = completed[1:]
		}
	}
	return live
}

func (m *SessionManager) startForOwner(c Config, in CommandInput, owner string) (*Session, error) {
	if in.Cmd == "" {
		return nil, errors.New("cmd is required")
	}
	path, err := resolveConfigPath(c, in.Workdir)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(path)
	if err != nil || !fi.IsDir() {
		return nil, errors.New("workdir is not an accessible directory")
	}
	if err := verifyDirWithinRoot(c.WorkRoot, path); err != nil {
		return nil, err
	}
	timeout := c.CommandTimeoutSec
	if in.TimeoutSeconds > 0 {
		if in.TimeoutSeconds > timeout {
			return nil, errors.New("requested timeout exceeds current maximum")
		}
		timeout = in.TimeoutSeconds
	}
	m.mu.Lock()
	if m.stopping {
		m.mu.Unlock()
		return nil, errors.New("shell sessions are shutting down")
	}
	live := m.pruneFinishedLocked(time.Now())
	if live >= c.withTuningDefaults().MaxShellSessions {
		m.mu.Unlock()
		return nil, errors.New("too many active shell sessions")
	}
	var id int64
	for attempts := 0; attempts < 8; attempts++ {
		id, err = randomNumericSessionID()
		if err != nil {
			m.mu.Unlock()
			return nil, err
		}
		if id >= 1<<40 && m.sessions[id] == nil {
			break
		}
		id = 0
	}
	if id == 0 {
		m.mu.Unlock()
		return nil, errors.New("could not allocate a unique shell session ID")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	cmd, err := shellExecutionCommand(ctx, in.Shell, in.Cmd)
	if err != nil {
		cancel()
		m.mu.Unlock()
		return nil, err
	}
	cmd.Dir = path
	cmd.Env = executionEnvironment(c)
	writer := newShellBuffer(c.MaxOutputBytes, in.MaxOutputTokens)
	cmd.Stdout = writer
	cmd.Stderr = writer
	stdin, err := cmd.sessionStdinPipe()
	if err != nil {
		cancel()
		m.mu.Unlock()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		cancel()
		stdin.Close()
		m.mu.Unlock()
		return nil, err
	}
	s := &Session{ID: id, owner: owner, started: time.Now(), command: cmd, stdin: stdin, inputGate: make(chan struct{}, 1), cancel: cancel, output: writer, done: make(chan struct{}), manager: m}
	if m.yieldBounds == nil {
		m.defaultYieldMS, m.maxYieldMS = c.DefaultYieldMS, c.MaxYieldMS
	}
	m.sessions[id] = s
	m.mu.Unlock()
	go func() {
		e := cmd.Wait()
		s.mu.Lock()
		if e != nil {
			s.errorMessage = e.Error()
			if x, ok := e.(*exec.ExitError); ok {
				s.exitCode = x.ExitCode()
			} else {
				s.exitCode = -1
			}
		}
		s.finished = time.Now()
		s.mu.Unlock()
		stdin.Close()
		cancel()
		m.mu.Lock()
		m.pruneFinishedLocked(time.Now())
		m.mu.Unlock()
		close(s.done)
	}()
	return s, nil
}

func (m *SessionManager) get(id int64) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[id]
	if s == nil {
		return nil, errors.New("unknown or expired session ID")
	}
	return s, nil
}

func (m *SessionManager) getForOwner(id int64, owner string) (*Session, error) {
	s, err := m.get(id)
	if err != nil {
		return nil, err
	}
	if s.owner != "" && s.owner != owner {
		// Do not reveal whether the handle exists to another client.
		return nil, errors.New("unknown or expired session ID")
	}
	return s, nil
}

// status leaves pending output for stdin, including after a stop request.
func (s *Session) status() CommandOutput {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := CommandOutput{ExitCode: s.exitCode, Finished: !s.finished.IsZero(), Error: s.errorMessage, WallTimeSeconds: time.Since(s.started).Seconds()}
	if out.Finished {
		out.WallTimeSeconds = s.finished.Sub(s.started).Seconds()
	} else {
		out.SessionID = s.ID
	}
	return out
}

func (s *Session) snapshot() CommandOutput {
	out := s.status()
	out.Output, out.Truncated, out.OriginalTokenCount = s.output.Drain()
	return out
}

func (s *Session) waitContext(ctx context.Context, ms int) (CommandOutput, error) {
	if err := ctx.Err(); err != nil {
		return CommandOutput{}, err
	}
	defaultYield, maxYield := s.manager.currentYieldBounds()
	if ms <= 0 {
		ms = defaultYield
	}
	if ms < 250 {
		ms = 250
	}
	if ms > maxYield {
		ms = maxYield
	}
	timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return CommandOutput{}, ctx.Err()
	case <-s.done:
	case <-timer.C:
	}
	// A canceled poll must not drain output that a later request can resume.
	if err := ctx.Err(); err != nil {
		return CommandOutput{}, err
	}
	return s.snapshot(), nil
}

func (s *Session) writeContext(ctx context.Context, chars string) (n int, err error) {
	defer func() {
		if err != nil {
			// These are bytes accepted by the pipe, not a command-consumption
			// acknowledgement. A failed request must never invite whole replay.
			err = fmt.Errorf("stdin wrote %d/%d bytes; input may have been consumed; do not replay automatically: %w", n, len(chars), err)
		}
	}()
	if err = ctx.Err(); err != nil {
		return 0, err
	}
	// Serialize both the write and its deadline cleanup. Waiting for a prior
	// request to release the pipe is itself request-cancelable.
	select {
	case s.inputGate <- struct{}{}:
		defer func() { <-s.inputGate }()
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-s.done:
		return 0, errors.New("session finished")
	}
	if err = ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	finished := !s.finished.IsZero()
	stdin := s.stdin
	s.mu.Unlock()
	if finished {
		return 0, errors.New("session finished")
	}
	deadline, _ := ctx.Deadline()
	if err = stdin.SetWriteDeadline(deadline); err != nil {
		return 0, err
	}
	interrupted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = stdin.SetWriteDeadline(time.Now())
		close(interrupted)
	})
	n, err = io.WriteString(stdin, chars)
	if !stop() {
		// stop does not join an already-started AfterFunc. Join it before
		// clearing the deadline or it could poison the next request's write.
		<-interrupted
	}
	clearErr := stdin.SetWriteDeadline(time.Time{})
	if ctxErr := ctx.Err(); ctxErr != nil {
		err = ctxErr
	} else if err != nil && errors.Is(err, os.ErrDeadlineExceeded) && !deadline.IsZero() && !time.Now().Before(deadline) {
		// The pipe timer can fire just before the context timer is scheduled.
		err = context.DeadlineExceeded
	} else if err == nil && clearErr != nil && !isClosedPipeErr(clearErr) && !s.isFinished() {
		err = clearErr
	}
	return n, err
}

func isClosedPipeErr(err error) bool {
	return errors.Is(err, os.ErrClosed) || strings.Contains(err.Error(), "use of closed file")
}

func (s *Session) stop() {
	if s.isFinished() {
		return
	}
	s.cancel()
}
func (m *SessionManager) shutdown() error {
	m.mu.Lock()
	m.stopping = true
	sessions := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.mu.Unlock()
	for _, s := range sessions {
		s.stop()
	}
	timer := time.NewTimer(executionShutdownTimeout)
	defer timer.Stop()
	for _, s := range sessions {
		select {
		case <-s.done:
		case <-timer.C:
			return errors.New("shell shutdown timed out waiting for processes")
		}
	}
	return nil
}
