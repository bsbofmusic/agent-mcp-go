package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type TextOut struct {
	Output string `json:"output"`
}
type PathInput struct {
	Path string `json:"path,omitempty" jsonschema:"Optional path; absolute, or relative to the configured default working directory. Defaults to the default working directory."`
}
type ReadInput struct {
	Path   string `json:"path"`
	Offset int    `json:"offset,omitempty" jsonschema:"Zero-based starting line."`
	Limit  int    `json:"limit,omitempty" jsonschema:"Optional number of lines; omitted or zero reads until the configured output budget."`
}
type WriteInput struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Scope   string `json:"scope,omitempty" jsonschema:"Stable task scope for review and reconnection continuity."`
}
type SkillFilter struct {
	Search string `json:"search,omitempty"`
	// Limit and Compact keep the default listing small: without them the full
	// catalogue is about 63 KB of text (and 182 KB structured) on every call.
	Limit   int  `json:"limit,omitempty" jsonschema:"Return at most this many Skills; 0 returns all."`
	Compact bool `json:"compact,omitempty" jsonschema:"Return names only, without descriptions."`
}
type SkillReadInput struct {
	Name     string `json:"name"`
	Resource string `json:"resource,omitempty" jsonschema:"Skill-relative support document; default SKILL.md."`
	Offset   int    `json:"offset,omitempty"`
	Limit    int    `json:"limit,omitempty"`
}
type NoteInput struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Scope string `json:"scope,omitempty" jsonschema:"Optional task identifier for durable continuity across reconnects."`
}
type RecallInput struct {
	Scope  string `json:"scope,omitempty"`
	Key    string `json:"key,omitempty" jsonschema:"Exact note key to return."`
	Prefix string `json:"prefix,omitempty" jsonschema:"Note key prefix to match."`
}
type SessionInput struct {
	SessionID       int64  `json:"session_id"`
	Chars           string `json:"chars,omitempty"`
	YieldTimeMS     int    `json:"yield_time_ms,omitempty"`
	MaxOutputTokens int    `json:"max_output_tokens,omitempty"`
}
type SettingsInput struct {
	MaxFileBytes                 *int64    `json:"max_file_bytes,omitempty"`
	MaxOutputBytes               *int      `json:"max_output_bytes,omitempty"`
	CommandTimeoutSeconds        *int      `json:"command_timeout_seconds,omitempty"`
	DefaultYieldMS               *int      `json:"default_yield_ms,omitempty"`
	MaxYieldMS                   *int      `json:"max_yield_ms,omitempty"`
	AnnotationsMode              *string   `json:"annotations_mode,omitempty"`
	BootstrapFiles               *[]string `json:"bootstrap_files,omitempty"`
	MaxShellSessions             *int      `json:"max_shell_sessions,omitempty"`
	MaxSearchEntries             *int      `json:"max_search_entries,omitempty"`
	MaxSearchDepth               *int      `json:"max_search_depth,omitempty"`
	MaxSearchFileBytes           *int      `json:"max_search_file_bytes,omitempty"`
	MaxImageBytes                *int      `json:"max_image_bytes,omitempty"`
	MCPDiscoveryTimeoutSeconds   *int      `json:"mcp_discovery_timeout_seconds,omitempty"`
	MCPScanWorkers               *int      `json:"mcp_scan_workers,omitempty"`
	ReviewBaselineTimeoutSeconds *int      `json:"review_baseline_timeout_seconds,omitempty"`
	ReviewBaselineSkipPaths      *[]string `json:"review_baseline_skip_paths,omitempty"`
	SkillIndexEntryBytes         *int      `json:"skill_index_entry_bytes,omitempty"`
	SkillIndexMaxBytes           *int      `json:"skill_index_max_bytes,omitempty"`
	InitializeMaxBytes           *int      `json:"initialize_max_bytes,omitempty"`
	ToolProfile                  *string   `json:"tool_profile,omitempty"`
	ToolDescriptionProfile       *string   `json:"tool_description_profile,omitempty"`
	DebugRequestPhases           *bool     `json:"debug_request_phases,omitempty"`
	ReviewBaselineEnabled        *bool     `json:"review_baseline_enabled,omitempty"`
	// Reset restores every tunable field to its built-in default before the
	// other supplied fields are applied, so an operator never needs a shell to
	// undo a bad hot update.
	Reset *bool `json:"reset,omitempty"`
}

func tuningText(c Config) string {
	var b strings.Builder
	defaults := (Config{}).withTuningDefaults().tuningRanges()
	for i, t := range c.tuningRanges() {
		var bound string
		switch t.name {
		case "default_yield_ms":
			bound = ", <=max_yield_ms"
		case "max_yield_ms":
			bound = ", >=default_yield_ms"
		}
		fmt.Fprintf(&b, "%s=%d (default=%d, range=%d..%d%s)\n", t.name, t.value, defaults[i].value, t.low, t.high, bound)
	}
	mode := c.AnnotationsMode
	if mode == "" {
		mode = "default"
	}
	fmt.Fprintf(&b, "annotations_mode=%s (default=default, allowed=default|trusted)\n", mode)
	fmt.Fprintf(&b, "bootstrap_files=%d paths=%v (default=[], work_root-contained absolute paths)\n", len(c.BootstrapFiles), c.BootstrapFiles)
	fmt.Fprintf(&b, "review_baseline_skip_paths=%d paths=%v (default=[], work_root-contained absolute prefixes)\n", len(c.ReviewBaselineSkipPaths), c.ReviewBaselineSkipPaths)
	fmt.Fprintf(&b, "tool_profile=%s (default=v2, allowed=v2|legacy)\n", c.ToolProfile)
	fmt.Fprintf(&b, "tool_description_profile=%s (default=full, allowed=full|compact)\n", c.ToolDescriptionProfile)
	fmt.Fprintf(&b, "debug_request_phases=%t (default=true)\n", c.requestPhaseDebugOn())
	fmt.Fprintf(&b, "review_baseline_enabled=%t (default=true)\n", c.reviewBaselineOn())
	return strings.TrimSuffix(b.String(), "\n")
}

type GitInput struct {
	Directory string `json:"directory,omitempty" jsonschema:"Existing Git checkout path; absolute, or relative to the configured default working directory. Defaults to the default working directory."`
}
type GitLogInput struct {
	Directory string `json:"directory,omitempty"`
	Count     int    `json:"count,omitempty"`
	Oneline   bool   `json:"oneline,omitempty"`
}

func execSessionOwner(ctx context.Context, req *mcp.CallToolRequest) string {
	if mode, _ := ctx.Value(mcpHTTPModeKey{}).(string); mode == "stateless" {
		// Official Go SDK creates a fresh transport session for every
		// Stateless HTTP POST. Continuity in that mode relies on the
		// unpredictable, 46-bit numeric capability handle.
		return ""
	}
	if req != nil && req.Session != nil {
		return req.Session.ID()
	}
	return ""
}

func resolveWorkPath(root, requested string) (string, error) {
	if requested == "" {
		requested = root
	}
	var p string
	if filepath.IsAbs(requested) {
		p = filepath.Clean(requested)
	} else {
		p = filepath.Join(root, requested)
	}
	r, err := filepath.Rel(filepath.Clean(root), p)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(os.PathSeparator)) {
		return "", errors.New("path escapes configured work_root")
	}
	return p, nil
}

// resolveConfigPath resolves a caller-supplied path against the configured
// default working directory. Empty paths and relative paths are anchored at
// Config.defaultWorkdir(); absolute paths are honoured as-is. WorkRoot stays
// the security confinement boundary in every case.
func resolveConfigPath(c Config, requested string) (string, error) {
	base := c.defaultWorkdir()
	if strings.TrimSpace(requested) == "" {
		requested = base
	} else if !filepath.IsAbs(requested) {
		requested = filepath.Join(base, requested)
	}
	return resolveWorkPath(c.WorkRoot, requested)
}

// Same 1024-based compact sizes as CodexFree's list_directory.
func codexSize(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%dB", bytes)
	}
	if bytes < 1024*1024 {
		return fmt.Sprintf("%.1fKB", float64(bytes)/1024)
	}
	return fmt.Sprintf("%.1fMB", float64(bytes)/(1024*1024))
}

func (a *App) registerCore(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "exec_command", Title: "Execute shell command", Description: "Run a POSIX shell command on the VPS as the agent user. Returns combined output, exit status and a resumable session ID when the command outlives yield_time_ms."},
		func(ctx context.Context, req *mcp.CallToolRequest, in CommandInput) (*mcp.CallToolResult, CommandOutput, error) {
			if err := ctx.Err(); err != nil {
				return nil, CommandOutput{}, err
			}
			logRequestPhase(ctx, "command_start")
			session, err := a.sessions.startForOwner(a.config.Get(), in, execSessionOwner(ctx, req))
			if err != nil {
				return nil, CommandOutput{}, err
			}
			logRequestPhase(ctx, "command_wait")
			out, err := session.waitContext(ctx, in.YieldTimeMS)
			if err != nil {
				return nil, CommandOutput{}, fmt.Errorf("session_id=%d; command started, output retained; do not replay automatically: %w", session.ID, err)
			}
			return &mcp.CallToolResult{IsError: out.Finished && out.ExitCode != 0}, out, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "write_stdin", Title: "Write stdin", Description: "Send stdin bytes to an existing command session and return newly available output."},
		func(ctx context.Context, req *mcp.CallToolRequest, in SessionInput) (*mcp.CallToolResult, CommandOutput, error) {
			session, err := a.sessions.getForOwner(in.SessionID, execSessionOwner(ctx, req))
			if err != nil {
				return nil, CommandOutput{}, err
			}
			if err := ctx.Err(); err != nil {
				return nil, CommandOutput{}, err
			}
			if in.Chars == "\x03" {
				// CodexFree's write_stdin maps Ctrl-C to process-group
				// cancellation instead of writing ETX to a plain pipe.
				session.stop()
			} else if in.Chars != "" {
				logRequestPhase(ctx, "command_input")
				if _, err = session.writeContext(ctx, in.Chars); err != nil {
					return nil, CommandOutput{}, fmt.Errorf("session_id=%d: %w", session.ID, err)
				}
			}
			logRequestPhase(ctx, "command_wait")
			out, err := session.waitContext(ctx, in.YieldTimeMS)
			if err != nil {
				return nil, CommandOutput{}, fmt.Errorf("session_id=%d; output retained, prior input may have been consumed; do not replay automatically: %w", session.ID, err)
			}
			return &mcp.CallToolResult{IsError: out.Finished && out.ExitCode != 0}, out, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "stop_command", Title: "Stop command", Description: "Stop a running shell session and its process group."},
		func(ctx context.Context, req *mcp.CallToolRequest, in SessionInput) (*mcp.CallToolResult, TextOut, error) {
			session, err := a.sessions.getForOwner(in.SessionID, execSessionOwner(ctx, req))
			if err != nil {
				return nil, TextOut{}, err
			}
			session.stop()
			return nil, TextOut{"termination requested"}, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "read_file", Title: "Read file", Description: "Read a bounded numbered window from a VPS text file."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in ReadInput) (*mcp.CallToolResult, TextOut, error) {
			c := a.config.Get()
			path, err := resolveConfigPath(c, in.Path)
			if err != nil {
				return nil, TextOut{}, err
			}
			if in.Offset < 0 {
				return nil, TextOut{}, errors.New("offset must be nonnegative")
			}
			if in.Limit < 0 {
				return nil, TextOut{}, errors.New("limit must be nonnegative")
			}
			if err := ctx.Err(); err != nil {
				return nil, TextOut{}, err
			}
			logRequestPhase(ctx, "file_open")
			f, err := openWorkspaceFile(c, path)
			if err != nil {
				return nil, TextOut{}, err
			}
			defer f.Close()
			info, err := f.Stat()
			if err != nil {
				return nil, TextOut{}, err
			}
			if !info.Mode().IsRegular() {
				return nil, TextOut{}, errors.New("read_file requires a regular file")
			}
			logRequestPhase(ctx, "file_read")
			r := bufio.NewScanner(f)
			r.Buffer(make([]byte, 4096), 4*1024*1024)
			var b strings.Builder
			last := in.Offset
			more := false
			for n := 0; ; n++ {
				if err := ctx.Err(); err != nil {
					return nil, TextOut{}, err
				}
				if !r.Scan() {
					break
				}
				if n < in.Offset {
					continue
				}
				if in.Limit > 0 && n-in.Offset >= in.Limit {
					more = true
					break
				}
				line := r.Text()
				if b.Len()+len(line)+128 > c.MaxOutputBytes {
					more = true
					if last == in.Offset {
						return nil, TextOut{}, errors.New("line exceeds max_output_bytes; raise the budget or use byte-oriented shell/transfer")
					}
					break
				}
				fmt.Fprintf(&b, "%d	%s\n", n+1, line)
				last = n + 1
			}
			if err = r.Err(); err != nil {
				return nil, TextOut{}, err
			}
			if more {
				fmt.Fprintf(&b, "\n(showing lines %d-%d; request offset=%d for more)\n", in.Offset+1, last, last)
			}
			return nil, TextOut{b.String()}, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "write_file", Title: "Write file", Description: "Atomically write a text file in the permitted workspace."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in WriteInput) (*mcp.CallToolResult, TextOut, error) {
			c := a.config.Get()
			path, err := resolveConfigPath(c, in.Path)
			if err != nil {
				return nil, TextOut{}, err
			}
			if int64(len(in.Content)) > c.MaxFileBytes {
				return nil, TextOut{}, errors.New("file too large: use transfer_prepare for large binary files")
			}
			if err = atomicWorkspaceFile(c, path, []byte(in.Content)); err != nil {
				return nil, TextOut{}, err
			}
			return nil, TextOut{fmt.Sprintf("written %d bytes to %s", len(in.Content), path)}, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "list_directory", Title: "List directory", Description: "List filtered directory entries with type, human-readable size and name; skips generated and vendor directories."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in PathInput) (*mcp.CallToolResult, TextOut, error) {
			c := a.config.Get()
			p, e := resolveConfigPath(c, in.Path)
			if e != nil {
				return nil, TextOut{}, e
			}
			entries, e := readWorkspaceDirectory(c, p)
			if e != nil {
				return nil, TextOut{}, e
			}
			matcher := NewIgnoreMatcher(projectIgnoreRoot(c.WorkRoot, p), c.ignoreOptions())
			targetIgnored := matcher.IsIgnored(p, true)
			visible := make([]os.DirEntry, 0, len(entries))
			for _, ent := range entries {
				if targetIgnored || !matcher.IsIgnored(filepath.Join(p, ent.Name()), ent.IsDir()) {
					visible = append(visible, ent)
				}
			}
			if len(visible) == 0 {
				return nil, TextOut{"Directory is empty."}, nil
			}
			var b strings.Builder
			shown := 0
			for _, x := range visible {
				line := ""
				if x.IsDir() {
					line = fmt.Sprintf("dir\t-\t%s/\n", x.Name())
				} else {
					entryPath := filepath.Join(p, x.Name())
					if fi, err := statWorkspacePath(c, entryPath); err == nil {
						if fi.IsDir() {
							line = fmt.Sprintf("dir\t-\t%s/\n", x.Name())
						} else {
							line = fmt.Sprintf("file\t%s\t%s\n", codexSize(fi.Size()), x.Name())
						}
					} else if lfi, lerr := lstatWorkspacePath(c, entryPath); lerr == nil && lfi.Mode()&os.ModeSymlink != 0 {
						// Absolute or dangling symlinks (such as NixOS ~/.nix-profile) are
						// rejected by os.Root.Stat(RESOLVE_BENEATH); degrade that single entry
						// to symlink metadata rather than failing the whole directory listing.
						line = fmt.Sprintf("symlink\t-\t%s\n", x.Name())
					} else {
						return nil, TextOut{}, err
					}
				}
				if b.Len()+len(line)+128 > c.MaxOutputBytes {
					break
				}
				b.WriteString(line)
				shown++
			}
			if shown < len(visible) {
				fmt.Fprintf(&b, "\n(showing %d of %d entries; use glob for a filtered view)", shown, len(visible))
			}
			return nil, TextOut{strings.TrimSuffix(b.String(), "\n")}, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "git_status", Title: "Git status", Description: "Get current git status in a selected checkout."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in GitInput) (*mcp.CallToolResult, TextOut, error) {
			out, err := a.gitOp(ctx, in.Directory, "status", "--long")
			return nil, TextOut{out}, err
		})
	mcp.AddTool(s, &mcp.Tool{Name: "git_log", Title: "Git log", Description: "Read latest Git commits; optional count and oneline output, directory defaults to the default working directory."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in GitLogInput) (*mcp.CallToolResult, TextOut, error) {
			if in.Count <= 0 {
				in.Count = 10
			}
			args := []string{"log", fmt.Sprintf("-%d", in.Count)}
			if in.Oneline {
				args = append(args, "--oneline")
			}
			out, err := a.gitOp(ctx, in.Directory, args...)
			return nil, TextOut{out}, err
		})
	mcp.AddTool(s, &mcp.Tool{Name: "skills_list", Title: "List skills", Description: "Dynamically list the canonical Skills Manager Skills with name, description, path and scope; optional case-insensitive literal search of names and catalog descriptions."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in SkillFilter) (*mcp.CallToolResult, SkillListOut, error) {
			v, err := a.listCanonicalSkillsPage(in.Search, in.Limit, in.Compact)
			if err != nil {
				return nil, v, err
			}
			// Return the compact summary text explicitly. With a nil result the
			// SDK would serialize the whole SkillListOut (skills array plus
			// content text) into one TextContent, duplicating every entry. The
			// structured output still carries both fields unchanged.
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: v.Content}}}, v, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "skills_read", Title: "Read skill", Description: "Read a canonical Skill or one of its support files on demand."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in SkillReadInput) (*mcp.CallToolResult, SkillReadOut, error) {
			v, err := a.readCanonicalSkill(in)
			return nil, v, err
		})
	mcp.AddTool(s, &mcp.Tool{Name: "remember", Title: "Save note", Description: "Save bounded task-local notes. An empty value deletes the key. These notes are scratch state and are not long-term memory."},
		func(ctx context.Context, req *mcp.CallToolRequest, in NoteInput) (*mcp.CallToolResult, TextOut, error) {
			v, err := a.rememberNote(ctx, req, in)
			return nil, v, err
		})
	mcp.AddTool(s, &mcp.Tool{Name: "recall", Title: "Read notes", Description: "Read task-local saved notes by key or key prefix for the current task."},
		func(ctx context.Context, req *mcp.CallToolRequest, in RecallInput) (*mcp.CallToolResult, TextOut, error) {
			v, err := a.recallNotes(ctx, req, in)
			return nil, v, err
		})
	mcp.AddTool(s, &mcp.Tool{Name: "settings_get", Title: "Get settings", Description: "Read active tunable settings and permitted ranges (no credentials)."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, TextOut, error) {
			c := a.config.Get()
			return nil, TextOut{tuningText(c)}, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "settings_update", Title: "Update settings", Description: "Atomically update the supplied tunable resource settings; omitted fields keep their current value."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in SettingsInput) (*mcp.CallToolResult, TextOut, error) {
			c, err := a.config.Update(in)
			if err != nil {
				return nil, TextOut{}, err
			}
			return nil, TextOut{"saved and active:\n" + tuningText(c)}, nil
		})
}

// rememberNote stores one bounded task-local note for the caller's scope.
// Writes are serialized per scope only: independent agents keep their own
// scopes parallel, and a canceled caller never blocks another agent.
func (a *App) rememberNote(ctx context.Context, req *mcp.CallToolRequest, in NoteInput) (TextOut, error) {
	if strings.TrimSpace(in.Key) == "" {
		return TextOut{}, errors.New("note key must not be blank")
	}
	var out TextOut
	err := a.withScopeState(ctx, req, in.Scope, true, func(dir string, _ bool) error {
		path := filepath.Join(dir, "notes.json")
		notes := map[string]string{}
		if b, e := os.ReadFile(path); e == nil {
			if e = json.Unmarshal(b, &notes); e != nil {
				return e
			}
		} else if !os.IsNotExist(e) {
			return e
		}
		if notes == nil {
			return errors.New("task notes must be a JSON object")
		}
		if in.Value == "" {
			delete(notes, in.Key)
		} else {
			notes[in.Key] = in.Value
		}
		b, err := json.MarshalIndent(notes, "", "  ")
		if err != nil {
			return err
		}
		if in.Value != "" && len(b) > a.config.Get().MaxOutputBytes {
			return errors.New("task notes exceed max_output_bytes; remove notes or raise the budget")
		}
		if err := atomicFile(path, b, 0600); err != nil {
			return err
		}
		out = TextOut{"task-local note stored"}
		return nil
	})
	return out, err
}

// recallNotes returns the task-local notes of the caller's scope. An optional
// exact key or key prefix narrows the result to matching notes; both empty
// returns the whole note set.
func (a *App) recallNotes(ctx context.Context, req *mcp.CallToolRequest, in RecallInput) (TextOut, error) {
	var out TextOut
	err := a.withScopeState(ctx, req, in.Scope, false, func(dir string, _ bool) error {
		b, err := os.ReadFile(filepath.Join(dir, "notes.json"))
		if os.IsNotExist(err) {
			out = TextOut{"{}"}
			return nil
		}
		if err != nil {
			return err
		}
		if in.Key == "" && in.Prefix == "" {
			out = TextOut{string(b)}
			return nil
		}
		notes := map[string]string{}
		if err := json.Unmarshal(b, &notes); err != nil {
			return err
		}
		matched := map[string]string{}
		for key, value := range notes {
			if in.Key != "" {
				// An explicit key wins over a prefix when both are supplied.
				if key == in.Key {
					matched[key] = value
				}
				continue
			}
			if strings.HasPrefix(key, in.Prefix) {
				matched[key] = value
			}
		}
		encoded, err := json.MarshalIndent(matched, "", "  ")
		if err != nil {
			return err
		}
		out = TextOut{string(encoded)}
		return nil
	})
	return out, err
}

func (a *App) gitOp(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := a.gitWithEnv(ctx, dir, nil, args...)
	return out.Output, err
}
