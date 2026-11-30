package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func reviewRef(state, repo, pathspec string) string {
	key := sha256.Sum256([]byte(state + "\x00" + repo + "\x00" + pathspec))
	return fmt.Sprintf("refs/amg/review/%x/", key[:16])
}

// reviewBaselineCooldownDefault is how long one repository stays on the cheap
// HEAD-only baseline path after a full snapshot timed out or was skipped.
const reviewBaselineCooldownDefault = 10 * time.Minute

// reviewBaselineCooldownState tracks repositories whose full review snapshot
// recently failed or was skipped. It is process-local on purpose: a restart may
// retry once, and the baseline ref itself stays authoritative afterwards.
type reviewBaselineCooldownState struct {
	mu    sync.Mutex
	repos map[string]time.Time
}

func (s *reviewBaselineCooldownState) active(repo string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	until, ok := s.repos[repo]
	if !ok {
		return false
	}
	if time.Now().Before(until) {
		return true
	}
	delete(s.repos, repo)
	return false
}

func (s *reviewBaselineCooldownState) mark(repo string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.repos == nil {
		s.repos = make(map[string]time.Time)
	}
	s.repos[repo] = time.Now().Add(reviewBaselineCooldownDefault)
}

// reviewBaselineSkipped reports whether repo falls under one of the configured
// absolute prefixes that opt out of full snapshots.
func reviewBaselineSkipped(cfg Config, repo string) bool {
	for _, prefix := range cfg.ReviewBaselineSkipPaths {
		if repo == prefix || strings.HasPrefix(repo, prefix+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

// reviewSnapshotFailureReason classifies a failed workspace snapshot so the
// diagnostic log distinguishes a deadline from any other Git failure.
func reviewSnapshotFailureReason(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "snapshot"
}

// Capture the actual dirty workspace before the first mutating tool. These
// checkpoints are internal Git refs; the real index and branch are untouched.
//
// The snapshot is best effort. A large repository, an expired deadline or a
// configured skip path degrades the baseline to HEAD^{tree} and records a
// repository cooldown instead of blocking the mutation: a bounded tool call
// must never wait on an expensive `git add -A`.
func (a *App) captureProjectBaseline(ctx context.Context, req *mcp.CallToolRequest, scope, directory string) error {
	state, err := a.existingScopeStatePathCtx(ctx, req, scope, "last-review.json")
	if err != nil {
		if err == errTaskScopeRequired {
			return nil
		}
		return err
	}
	cfg := a.config.Get()
	root := cfg.WorkRoot
	dir, err := resolveConfigPath(cfg, directory)
	if err != nil {
		return err
	}
	for {
		info, statErr := os.Stat(dir)
		if statErr == nil && info.IsDir() {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir || dir == root {
			return nil
		}
		dir = parent
	}
	top, err := a.parityGit(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil
	} // Non-Git workspaces still support file tools.
	repo := strings.TrimSpace(top.Output)
	if _, err := resolveConfigPath(cfg, repo); err != nil {
		return err
	}
	ref := reviewRef(state, repo, ".") + "project-open"
	existing := ""
	if out, err := a.parityGit(ctx, repo, "rev-parse", "--verify", "--quiet", ref+"^{tree}"); err == nil {
		existing = strings.TrimSpace(out.Output)
	}
	head, headErr := a.parityGit(ctx, repo, "rev-parse", "--verify", "HEAD^{tree}")
	if headErr != nil {
		head = TextOut{}
	}
	headTree := strings.TrimSpace(head.Output)

	// degrade records the cheap HEAD/empty-tree baseline and starts the
	// cooldown. Failures here only log: the pending mutation still proceeds.
	degrade := func(reason string, cause error) error {
		// Skip-path degradation is not a failure: marking it would re-arm a
		// cooldown and keep re-extending it on every call.
		if reason != "skip_paths" {
			a.reviewBaselineCooldown.mark(repo)
		}
		a.logReviewBaseline(repo, reason, cause)
		tree := headTree
		if tree == "" {
			tmp, tempErr := os.MkdirTemp("", "amg-review-empty-")
			if tempErr != nil {
				a.logReviewBaseline(repo, "empty_tree", tempErr)
				return nil
			}
			defer os.RemoveAll(tmp)
			env := []string{"GIT_INDEX_FILE=" + filepath.Join(tmp, "index")}
			if _, treeErr := a.gitWithEnv(ctx, repo, env, "read-tree", "--empty"); treeErr != nil {
				a.logReviewBaseline(repo, "empty_tree", treeErr)
				return nil
			}
			written, treeErr := a.gitWithEnv(ctx, repo, env, "write-tree")
			if treeErr != nil {
				a.logReviewBaseline(repo, "empty_tree", treeErr)
				return nil
			}
			tree = strings.TrimSpace(written.Output)
		}
		if tree == "" {
			return nil
		}
		// Only write a cheap baseline when none exists; never overwrite a real
		// snapshot with a degraded one.
		if existing != "" {
			return nil
		}
		if _, refErr := a.parityGit(ctx, repo, "update-ref", ref, tree, strings.Repeat("0", len(tree))); refErr != nil {
			a.logReviewBaseline(repo, "update_ref", refErr)
		}
		return nil
	}

	// A degraded baseline is a HEAD-only tree written when a full snapshot was
	// skipped or failed. It must stay eligible for an upgrade: returning early
	// on any existing ref would pin the repository to HEAD forever, and every
	// later review would report "no changes" against the current commit.
	degraded := existing != "" && existing == headTree

	// An existing tree is authoritative only when it came from a real
	// snapshot. Skipped paths never take one, so their cheap baseline is fine
	// and final.
	if existing != "" && !degraded {
		return nil
	}
	if reviewBaselineSkipped(cfg, repo) {
		if existing != "" {
			return nil
		}
		return degrade("skip_paths", nil)
	}
	if a.reviewBaselineCooldown.active(repo) {
		if existing != "" {
			return nil
		}
		return degrade("cooldown", nil)
	}
	tmp, err := os.MkdirTemp("", "amg-review-baseline-")
	if err != nil {
		return degrade("temp_dir", err)
	}
	defer os.RemoveAll(tmp)
	snapshotCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.ReviewBaselineTimeoutSec)*time.Second)
	defer cancel()
	logRequestPhase(ctx, "review_snapshot")
	tree, err := a.reviewSnapshot(snapshotCtx, repo, headTree, ".", []string{"GIT_INDEX_FILE=" + filepath.Join(tmp, "index")})
	if err != nil {
		// os/exec reports a child killed by the deadline as an exit error rather
		// than context.DeadlineExceeded, so consult the snapshot context before
		// classifying; the wrapped cause keeps the deadline visible in the log.
		reason := reviewSnapshotFailureReason(err)
		if reason != "timeout" && errors.Is(snapshotCtx.Err(), context.DeadlineExceeded) {
			reason = "timeout"
		}
		if reason == "timeout" {
			return degrade(reason, fmt.Errorf("deadline exceeded after %ds: %w", cfg.ReviewBaselineTimeoutSec, err))
		}
		return degrade(reason, err)
	}
	// The upgrade path replaces a degraded ref in place (expected old value =
	// the tree it is replacing), so a successful full snapshot is recorded
	// even when a HEAD-only baseline already existed.
	if _, err := a.parityGit(ctx, repo, "update-ref", ref, tree, existing); err != nil {
		if existing == "" {
			return degrade("update_ref", err)
		}
		a.logReviewBaseline(repo, "update_ref", err)
		return nil
	}
	return nil
}

// logReviewBaseline emits one structured, path-safe diagnostic line. A nil
// request logger keeps tests and embedded use quiet.
func (a *App) logReviewBaseline(repo, reason string, cause error) {
	if a.requestLogger == nil {
		return
	}
	entry := struct {
		Event  string `json:"event"`
		Repo   string `json:"repo"`
		Reason string `json:"reason"`
		Error  string `json:"error,omitempty"`
	}{"amg_review_baseline", repo, reason, ""}
	if cause != nil {
		entry.Error = cause.Error()
	}
	encoded, err := json.Marshal(entry)
	if err != nil {
		return
	}
	a.requestLogger.Print(string(encoded))
}

func (a *App) reviewLockKey(ctx context.Context, directory string) (string, error) {
	cfg := a.config.Get()
	dir, err := resolveConfigPath(cfg, directory)
	if err != nil {
		return "", err
	}
	for {
		if info, statErr := os.Stat(dir); statErr == nil && info.IsDir() {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if top, err := a.parityGit(ctx, dir, "rev-parse", "--show-toplevel"); err == nil {
		repo := strings.TrimSpace(top.Output)
		return resolveConfigPath(cfg, repo)
	}
	return dir, nil
}

// reviewToolTargets maps a mutating tool call to the directories whose review
// baseline must be captured, and reports whether the call is long-running.
// Shell calls yield for up to max_yield_ms and then keep running detached, so
// holding the repository lock across them serializes every sibling call behind
// a command that no longer needs protection. Short writers keep the lock for
// the whole call so a second baseline cannot observe a half-applied change.
func reviewToolTargets(tool string, args map[string]any) (directories []string, longRunning bool) {
	text := func(key string) string { s, _ := args[key].(string); return s }
	switch tool {
	case "edit_file":
		switch text("mode") {
		case "write":
			if text("path") != "" {
				directories = []string{filepath.Dir(text("path"))}
			}
		case "patch", "":
			if ops, err := readCodexPatch(text("patch")); err == nil {
				for _, op := range ops {
					directories = append(directories, filepath.Dir(op.path))
					if op.moveTo != "" {
						directories = append(directories, filepath.Dir(op.moveTo))
					}
				}
			}
		}
	case "file_transfer":
		switch text("action") {
		case "prepare":
			if text("direction") == "upload" && text("path") != "" {
				directories = []string{filepath.Dir(text("path"))}
			}
		case "export", "import":
			// export is read-only toward the file and import always writes a
			// new path, so only import needs a baseline ahead of time.
			if text("action") == "import" && text("path") != "" {
				directories = []string{filepath.Dir(text("path"))}
			}
		}
	case "import_attachment":
		if text("path") != "" {
			directories = []string{filepath.Dir(text("path"))}
		}
	case "shell":
		// exec and argv both mutate whatever the command touches; the merged
		// tool's action names the mode, so both map to a long-running call.
		switch text("action") {
		case "exec", "argv":
			directories, longRunning = []string{text("workdir")}, true
		}
	}
	// show_changes advances a checkpoint ref, task_state writes scope-local
	// scratch, and settings rewrites the server config: none of them changes a
	// project file, so none of them needs a baseline captured ahead of it.
	return directories, longRunning
}

// reviewLifecycleMiddleware binds every mutating tool call to a project-wide
// review baseline captured before its first change. Two cheap skips keep it
// from becoming pure overhead on sessionless hosts: a call with no resolvable
// task scope has no baseline to record, and a stateless client (Gemini Web)
// never sends one, so it pays only for the lock-free fast path.
func (a *App) reviewLifecycleMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
		if method != "tools/call" {
			return next(ctx, method, request)
		}
		req, ok := request.(*mcp.CallToolRequest)
		if !ok || req.Params == nil {
			return next(ctx, method, request)
		}
		var args map[string]any
		if json.Unmarshal(req.Params.Arguments, &args) != nil {
			return next(ctx, method, request)
		}
		directories, longRunning := reviewToolTargets(req.Params.Name, args)
		if len(directories) == 0 {
			return next(ctx, method, request)
		}
		if !a.config.Get().reviewBaselineOn() {
			return next(ctx, method, request)
		}
		scope, _ := args["scope"].(string)
		if _, _, err := resolveScopeKey(req, scope); err != nil {
			// No ChatGPT conversation, no stateful session and no explicit
			// scope: there is no last-review file to seed, so the baseline
			// would be written nowhere. Skip the lock entirely.
			return next(ctx, method, request)
		}
		logRequestPhase(ctx, "review_locate")
		var keys []string
		for _, directory := range directories {
			key, err := a.reviewLockKey(ctx, directory)
			if err != nil {
				return nil, err
			}
			keys = append(keys, key)
		}
		logRequestPhase(ctx, "review_lock")
		release, err := a.projectGuards.acquire(ctx, keys)
		if err != nil {
			return nil, err
		}
		// Long-running calls release as soon as their baseline exists; the
		// deferred release then covers the short writers only.
		if longRunning {
			if err := ctx.Err(); err != nil {
				release()
				return nil, err
			}
			logRequestPhase(ctx, "review_baseline")
			for _, dir := range directories {
				if err := a.captureProjectBaseline(ctx, req, scope, dir); err != nil {
					release()
					return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "Refusing mutation because the review baseline could not be captured: " + err.Error()}}}, nil
				}
			}
			release()
			return next(ctx, method, request)
		}
		defer release()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		logRequestPhase(ctx, "review_baseline")
		for _, dir := range directories {
			if err := a.captureProjectBaseline(ctx, req, scope, dir); err != nil {
				return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "Refusing mutation because the review baseline could not be captured: " + err.Error()}}}, nil
			}
		}
		return next(ctx, method, request)
	}
}
