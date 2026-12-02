package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type RunCommandInput struct {
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
	Timeout int      `json:"timeout,omitempty"`
	Scope   string   `json:"scope,omitempty"`
	Workdir string   `json:"workdir,omitempty" jsonschema:"Optional working directory; defaults to default_workdir."`
}
type TreeInput struct {
	Path  string `json:"path,omitempty"`
	Depth int    `json:"depth,omitempty"`
}
type PlanStep struct {
	Step   string `json:"step"`
	Status string `json:"status"`
}
type PlanInput struct {
	Explanation string     `json:"explanation,omitempty"`
	Plan        []PlanStep `json:"plan"`
	Scope       string     `json:"scope,omitempty" jsonschema:"Optional task identity stable across reconnects; otherwise use the current MCP session."`
}
type ShowChangesInput struct {
	Directory    string `json:"directory,omitempty"`
	Since        string `json:"since,omitempty" jsonschema:"Baseline to diff against: project_open or last_review (default last_review). No other value is accepted."`
	Advance      *bool  `json:"advance,omitempty" jsonschema:"Advance the last-review checkpoint. Defaults to true in ChatGPT and false for generic clients."`
	IncludePatch *bool  `json:"include_patch,omitempty" jsonschema:"Include the patch in the review (default true)."`
	Scope        string `json:"scope,omitempty"`
}
type ShowChangesOutput struct {
	Output    string `json:"output"`
	Truncated bool   `json:"truncated"`
}
type ProjectDocFile struct {
	Path      string `json:"path"`
	Truncated bool   `json:"truncated"`
}
type ProjectDocOut struct {
	Content string           `json:"content"`
	Files   []ProjectDocFile `json:"files"`
}
type ProjectDocInput struct {
	Directory string `json:"directory,omitempty" jsonschema:"Project directory whose AGENTS.md rules you need; absolute, or relative to the configured default working directory. Defaults to the default working directory."`
}

func (a *App) parityRunCommand(ctx context.Context, in RunCommandInput) (CommandOutput, bool, error) {
	c := a.config.Get()
	if in.Command == "" || in.Command == "." || in.Command == ".." || strings.ContainsAny(in.Command, "/\\ \t\r\n") {
		return CommandOutput{}, false, errors.New("binary must be a single executable name")
	}
	if in.Timeout < 0 {
		return CommandOutput{}, false, errors.New("timeout must be nonnegative")
	}
	if int64(in.Timeout) > int64(c.CommandTimeoutSec)*1000 {
		return CommandOutput{}, false, errors.New("timeout exceeds config maximum")
	}
	timeout := time.Duration(in.Timeout) * time.Millisecond
	if in.Timeout == 0 {
		timeout = time.Duration(c.CommandTimeoutSec) * time.Second
	}
	childCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	binary, err := executionBinary(c, in.Command)
	if err != nil {
		return CommandOutput{}, false, err
	}
	workdir, err := resolveConfigPath(c, in.Workdir)
	if err != nil {
		return CommandOutput{}, false, err
	}
	info, err := os.Stat(workdir)
	if err != nil {
		return CommandOutput{}, false, err
	}
	if !info.IsDir() {
		return CommandOutput{}, false, fmt.Errorf("workdir is not a directory: %s", workdir)
	}
	if err := verifyDirWithinRoot(c.WorkRoot, workdir); err != nil {
		return CommandOutput{}, false, err
	}
	cmd := executionCommand(childCtx, binary, in.Args...)
	cmd.Dir = workdir
	cmd.Env = executionEnvironment(c)
	b := &boundedBuffer{limit: c.MaxOutputBytes}
	cmd.Stdout = b
	cmd.Stderr = b
	started := time.Now()
	err = runExecution(cmd)
	if err != nil && cmd.ProcessState == nil && childCtx.Err() == nil {
		return CommandOutput{}, true, err
	}
	output, truncated := b.Snapshot()
	if truncated {
		output += "\n[truncated]"
	}
	exitCode := -1
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	output += fmt.Sprintf("\n\nexit code: %d", exitCode)
	errMsg := ""
	if childCtx.Err() != nil {
		errMsg = childCtx.Err().Error()
		output += fmt.Sprintf("\ncontext=%v", childCtx.Err())
	}
	return CommandOutput{
		Output:             output,
		Finished:           true,
		ExitCode:           exitCode,
		Truncated:          truncated,
		Error:              errMsg,
		OriginalTokenCount: (len(output) + 3) / 4,
		WallTimeSeconds:    time.Since(started).Seconds(),
	}, err != nil, nil
}

// treeNode is one directory or file of the rendered tree.
type treeNode struct {
	name string
	dir  bool
	kids map[string]*treeNode
}

// parityTree renders the tree from `rg --files`, so a directory appears only
// when ripgrep lists at least one non-ignored file at or below it within
// depth+1 levels of the root; empty directories never appear. Entries are
// shown to `depth` levels. The listing is sorted by ripgrep and again here, so
// the output is deterministic.
func (a *App) parityTree(ctx context.Context, in TreeInput) (TextOut, error) {
	c := a.config.Get()
	if _, err := resolveConfigPath(c, in.Path); err != nil {
		return TextOut{}, err
	}
	depth := in.Depth
	if depth < 0 {
		return TextOut{}, errors.New("depth must be >= 0")
	}
	if depth == 0 {
		depth = min(3, c.MaxSearchDepth)
	}
	if depth > c.MaxSearchDepth {
		return TextOut{}, errors.New("depth exceeds max_search_depth; adjust settings or narrow the root")
	}
	target, err := openRgTarget(c, in.Path, false)
	if err != nil {
		return TextOut{}, err
	}
	defer target.Close()
	listing, err := rgListFiles(ctx, c, target, rgListOptions{
		hidden: true, maxDepth: depth + 1, maxPaths: c.MaxSearchEntries,
	})
	if err != nil {
		return TextOut{}, err
	}
	top := &treeNode{dir: true, kids: map[string]*treeNode{}}
	for _, p := range listing.paths {
		parts := strings.Split(p, "/")
		node := top
		for i, part := range parts {
			if i >= depth {
				break
			}
			isDir := i < len(parts)-1
			child := node.kids[part]
			if child == nil {
				child = &treeNode{name: part, dir: isDir}
				if isDir {
					child.kids = map[string]*treeNode{}
				}
				node.kids[part] = child
			}
			node = child
		}
	}
	nodes := 0
	stopped := false
	var b strings.Builder
	fmt.Fprintln(&b, ".")
	var render func(*treeNode, string)
	render = func(dir *treeNode, prefix string) {
		kids := make([]*treeNode, 0, len(dir.kids))
		for _, k := range dir.kids {
			kids = append(kids, k)
		}
		sort.Slice(kids, func(i, j int) bool {
			if kids[i].dir != kids[j].dir {
				return kids[i].dir
			}
			return kids[i].name < kids[j].name
		})
		for i, ent := range kids {
			if stopped {
				return
			}
			if nodes >= c.MaxSearchEntries || b.Len() >= c.MaxOutputBytes-150 {
				stopped = true
				return
			}
			marker, childPrefix := "├── ", "│   "
			if i == len(kids)-1 {
				marker, childPrefix = "└── ", "    "
			}
			name := ent.name
			if ent.dir {
				name += "/"
			}
			if b.Len()+len(prefix)+len(marker)+len(name)+151 > c.MaxOutputBytes {
				stopped = true
				return
			}
			nodes++
			fmt.Fprintln(&b, prefix+marker+name)
			if ent.dir {
				render(ent, prefix+childPrefix)
			}
		}
	}
	render(top, "")
	if stopped || listing.limited || listing.timedOut {
		fmt.Fprintf(&b, "\n(stopped at %d nodes; lower depth or select a subdirectory)\n", nodes)
	}
	return TextOut{strings.TrimSuffix(b.String(), "\n")}, nil
}

func (a *App) parityUpdatePlan(ctx context.Context, req *mcp.CallToolRequest, in PlanInput) (TextOut, error) {
	if in.Plan != nil && len(in.Plan) == 0 {
		// Clearing removes the record instead of saving an empty one, so the
		// next brief(sections=saved) reports no plan rather than a blank one.
		err := a.withScopeState(ctx, req, in.Scope, true, func(dir string, _ bool) error {
			if err := os.Remove(filepath.Join(dir, "plan.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return nil
		})
		if err != nil {
			return TextOut{}, err
		}
		return TextOut{"plan cleared"}, nil
	}
	for _, s := range in.Plan {
		if strings.TrimSpace(s.Step) == "" {
			return TextOut{}, errors.New("blank plan step")
		}
		switch s.Status {
		case "in_progress", "pending", "completed":
		default:
			return TextOut{}, errors.New("invalid plan status")
		}
	}
	b, e := json.MarshalIndent(in, "", "  ")
	if e != nil {
		return TextOut{}, e
	}
	if len(b) > a.config.Get().MaxOutputBytes {
		return TextOut{}, errors.New("plan exceeds max_output_bytes; raise the budget or split the task")
	}
	// Serialize writes per scope directory only: independent tasks keep
	// running in parallel, and a canceled caller never blocks another agent.
	err := a.withScopeState(ctx, req, in.Scope, true, func(dir string, _ bool) error {
		return atomicFile(filepath.Join(dir, "plan.json"), b, 0600)
	})
	if err != nil {
		return TextOut{}, err
	}
	var out strings.Builder
	for _, s := range in.Plan {
		mark := "[ ]"
		if s.Status == "completed" {
			mark = "[x]"
		} else if s.Status == "in_progress" {
			mark = "[~]"
		}
		fmt.Fprintln(&out, mark, s.Step)
	}
	return TextOut{out.String()}, nil
}

func (a *App) parityDoc() (ProjectDocOut, error) {
	return a.projectDocAt("")
}

func (a *App) projectDocAt(directory string) (ProjectDocOut, error) {
	cfg := a.config.Get()
	root := filepath.Clean(cfg.WorkRoot)
	candidates := []string{filepath.Join(root, "AGENTS.md")}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, "AGENTS.md"))
	}
	rootFD, err := os.OpenRoot(root)
	if err != nil {
		return ProjectDocOut{}, err
	}
	defer rootFD.Close()
	// Without an explicit directory the project rules start at the configured
	// default working directory, so the AGENTS.md that actually governs the
	// default scope is the first specific candidate.
	target := cfg.defaultWorkdir()
	if strings.TrimSpace(directory) != "" {
		target, err = resolveConfigPath(cfg, directory)
		if err != nil {
			return ProjectDocOut{}, err
		}
	}
	if target != root {
		rel, err := filepath.Rel(root, target)
		if err != nil {
			return ProjectDocOut{}, err
		}
		if info, err := rootFD.Stat(rel); err != nil || !info.IsDir() {
			return ProjectDocOut{}, errors.New("project directory is unavailable or outside the workspace")
		}
		var chain []string
		for dir := target; dir != root && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
			chain = append(chain, filepath.Join(dir, "AGENTS.md"))
		}
		for i := len(chain) - 1; i >= 0; i-- {
			candidates = append(candidates, chain[i])
		}
	}
	seen := map[string]bool{}
	out := ProjectDocOut{Files: []ProjectDocFile{}}
	for _, p := range candidates {
		if seen[p] {
			continue
		}
		seen[p] = true
		rel, err := filepath.Rel(root, p)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		f, e := rootFD.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if e != nil {
			continue
		}
		if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
			f.Close()
			continue
		}
		header := fmt.Sprintf("\n### %s\n", p)
		rem := max(0, cfg.MaxOutputBytes-len(out.Content)-len(header)-1)
		raw, e := io.ReadAll(io.LimitReader(f, int64(rem)+1))
		f.Close()
		if e != nil {
			return ProjectDocOut{}, e
		}
		text, truncated := truncateUTF8(string(raw), rem)
		raw = []byte(text)

		if rem > 0 {
			out.Content += header + string(raw) + "\n"
		} else {
			truncated = true
		}
		out.Files = append(out.Files, ProjectDocFile{Path: p, Truncated: truncated})
	}
	return out, nil
}

func (a *App) parityGit(ctx context.Context, dir string, args ...string) (TextOut, error) {
	return a.gitWithEnv(ctx, dir, nil, args...)
}

func (a *App) gitWithEnv(ctx context.Context, dir string, env []string, args ...string) (TextOut, error) {
	c := a.config.Get()
	p, e := resolveConfigPath(c, dir)
	if e != nil {
		return TextOut{}, e
	}
	if e := verifyDirWithinRoot(c.WorkRoot, p); e != nil {
		return TextOut{}, e
	}
	cc, cancel := context.WithTimeout(ctx, time.Duration(c.CommandTimeoutSec)*time.Second)
	defer cancel()
	binary, err := executionBinary(c, "git")
	if err != nil {
		return TextOut{}, err
	}
	cmd := executionCommand(cc, binary, append([]string{"-C", p}, args...)...)
	cmd.Env = append(executionEnvironment(c), env...)
	b := &boundedBuffer{limit: c.MaxOutputBytes}
	cmd.Stdout = b
	cmd.Stderr = b
	e = runExecution(cmd)
	str, tr := b.Snapshot()
	if tr {
		str += "\n[truncated]"
	}
	if e != nil {
		return TextOut{str}, fmt.Errorf("git: %w", e)
	}
	return TextOut{str}, nil
}
