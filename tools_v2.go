package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// This file is the whole tool surface. Each tool is registered once
// and dispatched straight to the core helpers that already own the behaviour.
// There is no legacy registry, no projection layer and no second profile: the
// rollback for a deployment is the previous binary, not a runtime switch.
//
// Every input struct is the whole schema: the SDK advertises
// additionalProperties=false, so an unknown argument fails the call instead of
// being silently dropped, and a caller never believes it configured something
// it did not. Annotations are the other half of that contract — the protocol
// carries one static tuple per tool, so each tuple describes a tool's worst
// mode rather than its most convenient one.

// ---- shell ---------------------------------------------------------------

type ShellInput struct {
	Action          string   `json:"action" jsonschema:"exec, stdin, stop or argv."`
	Mode            string   `json:"mode,omitempty" jsonschema:"exec only: shell (default) or argv."`
	Cmd             string   `json:"cmd,omitempty" jsonschema:"POSIX shell command for action=exec, mode=shell."`
	Command         string   `json:"command,omitempty" jsonschema:"Single executable name for action=argv."`
	Args            []string `json:"args,omitempty" jsonschema:"Argument vector for action=argv."`
	SessionID       int64    `json:"session_id,omitempty" jsonschema:"Session handle for action=stdin or stop."`
	Chars           string   `json:"chars,omitempty" jsonschema:"Bytes for stdin; a lone ETX interrupts the process group."`
	Workdir         string   `json:"workdir,omitempty" jsonschema:"Working directory; absolute or relative to the default working directory."`
	YieldTimeMS     int      `json:"yield_time_ms,omitempty" jsonschema:"Wait before returning a session handle; capped by max_yield_ms."`
	TimeoutSeconds  int      `json:"timeout_seconds,omitempty" jsonschema:"Command timeout override in seconds."`
	ShellBinary     string   `json:"shell,omitempty" jsonschema:"Shell binary override for mode=shell."`
	MaxOutputTokens int      `json:"max_output_tokens,omitempty" jsonschema:"Bound returned output tokens for action=exec."`
	Scope           string   `json:"scope,omitempty" jsonschema:"Stable task scope for review and continuity."`
}

func (a *App) registerShell(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "shell", Title: "Shell",
		Description: "Run, resume, feed or stop a remote command. action=exec spawns a POSIX shell command and returns a session handle if it outlives yield_time_ms; action=stdin polls or writes to that session; action=stop terminates it; action=argv runs one binary with an argument vector and no shell parsing.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in ShellInput) (*mcp.CallToolResult, CommandOutput, error) {
		action := strings.TrimSpace(in.Action)
		if action == "" {
			return nil, CommandOutput{}, errors.New("shell requires action (exec, stdin, stop or argv)")
		}
		mode := strings.TrimSpace(in.Mode)
		if mode != "" && mode != "shell" && mode != "argv" {
			return nil, CommandOutput{}, fmt.Errorf("shell mode must be shell or argv; got %q", mode)
		}
		switch action {
		case "exec":
			if mode == "argv" {
				action = "argv"
			}
		case "argv":
			if mode == "shell" {
				return nil, CommandOutput{}, errors.New("shell action=argv cannot use mode=shell")
			}
		case "stdin", "stop":
			if mode != "" {
				return nil, CommandOutput{}, fmt.Errorf("shell action=%s does not accept mode", action)
			}
			if in.SessionID == 0 {
				return nil, CommandOutput{}, fmt.Errorf("shell action=%s requires session_id", action)
			}
		default:
			return nil, CommandOutput{}, fmt.Errorf("shell action must be exec, stdin, stop or argv; got %q", action)
		}
		switch action {
		case "exec":
			if strings.TrimSpace(in.Cmd) == "" {
				return nil, CommandOutput{}, errors.New("shell action=exec requires cmd")
			}
			if in.TimeoutSeconds < 0 {
				return nil, CommandOutput{}, errors.New("timeout_seconds must be nonnegative")
			}
			if err := ctx.Err(); err != nil {
				return nil, CommandOutput{}, err
			}
			logRequestPhase(ctx, "command_start")
			session, err := a.sessions.startForOwner(a.config.Get(), CommandInput{
				Cmd: in.Cmd, Workdir: in.Workdir, YieldTimeMS: in.YieldTimeMS,
				TimeoutSeconds: in.TimeoutSeconds, Shell: in.ShellBinary,
				MaxOutputTokens: in.MaxOutputTokens, Scope: in.Scope,
			}, execSessionOwner(ctx, req))
			if err != nil {
				return nil, CommandOutput{}, err
			}
			logRequestPhase(ctx, "command_wait")
			out, err := session.waitContext(ctx, in.YieldTimeMS)
			if err != nil {
				return nil, CommandOutput{}, fmt.Errorf("session_id=%d; command started, output retained; do not replay automatically: %w", session.ID, err)
			}
			return restoreErrorOutput(&mcp.CallToolResult{IsError: out.Finished && out.ExitCode != 0}, out), out, nil
		case "argv":
			if strings.TrimSpace(in.Command) == "" {
				return nil, CommandOutput{}, errors.New("shell action=argv requires command")
			}
			if in.TimeoutSeconds < 0 {
				return nil, CommandOutput{}, errors.New("timeout_seconds must be nonnegative")
			}
			c := a.config.Get()
			if in.TimeoutSeconds > c.CommandTimeoutSec {
				return nil, CommandOutput{}, errors.New("requested timeout exceeds current maximum")
			}
			timeout := 0
			if in.TimeoutSeconds > 0 {
				timeout = in.TimeoutSeconds * 1000
			}
			out, failed, err := a.parityRunCommand(ctx, RunCommandInput{
				Command: in.Command, Args: in.Args, Timeout: timeout,
				Scope: in.Scope, Workdir: in.Workdir,
			})
			if err != nil {
				return nil, CommandOutput{}, err
			}
			return restoreErrorOutput(&mcp.CallToolResult{IsError: failed}, out), out, nil
		case "stdin":
			session, err := a.sessions.getForOwner(in.SessionID, execSessionOwner(ctx, req))
			if err != nil {
				return nil, CommandOutput{}, err
			}
			if err := ctx.Err(); err != nil {
				return nil, CommandOutput{}, err
			}
			if in.Chars == "\x03" {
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
			return restoreErrorOutput(&mcp.CallToolResult{IsError: out.Finished && out.ExitCode != 0}, out), out, nil
		default: // stop
			session, err := a.sessions.getForOwner(in.SessionID, execSessionOwner(ctx, req))
			if err != nil {
				return nil, CommandOutput{}, err
			}
			session.stop()
			return nil, CommandOutput{Output: "termination requested", Finished: true}, nil
		}
	})
}

// ---- read_file -----------------------------------------------------------

type ReadFileInput struct {
	Path   string `json:"path" jsonschema:"File to read; absolute, or relative to the configured default working directory."`
	Offset int    `json:"offset,omitempty" jsonschema:"Zero-based first line for text files."`
	Limit  int    `json:"limit,omitempty" jsonschema:"Maximum lines for text files; omitted reads until the output budget."`
}

func (a *App) registerReadFile(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "read_file", Title: "Read",
		Description: "Read a text file as numbered lines, or an image as a native MCP image block. The kind is chosen from the file extension.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ReadFileInput) (*mcp.CallToolResult, TextOut, error) {
		if strings.TrimSpace(in.Path) == "" {
			return nil, TextOut{}, errors.New("read_file requires path")
		}
		if isImagePath(in.Path) {
			result, err := a.viewImage(ctx, in.Path)
			return result, TextOut{}, err
		}
		return a.readFileWindow(ctx, ReadInput{Path: in.Path, Offset: in.Offset, Limit: in.Limit})
	})
}

// ---- edit_file -----------------------------------------------------------

type EditFileInput struct {
	Mode    string `json:"mode" jsonschema:"write (whole file) or patch."`
	Path    string `json:"path,omitempty" jsonschema:"Target file for mode=write."`
	Content string `json:"content,omitempty" jsonschema:"Complete new content, not a fragment, for mode=write. An empty string writes an empty file; omitting the field is an error."`
	Patch   string `json:"patch,omitempty" jsonschema:"Patch text from *** Begin Patch through *** End Patch for mode=patch."`
	DryRun  bool   `json:"dry_run,omitempty" jsonschema:"For mode=patch only: preflight and report the plan without writing."`
	Scope   string `json:"scope,omitempty" jsonschema:"Stable task scope for review continuity."`
}

func (a *App) registerEditFile(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "edit_file", Title: "Edit",
		Description: "Change files. mode=write replaces one file atomically and takes complete content. mode=patch applies a *** Begin Patch block (add, delete, update, move) with preflight and best-effort rollback; dry_run reports the plan without writing.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in EditFileInput) (*mcp.CallToolResult, TextOut, error) {
		switch in.Mode {
		case "write":
			// An explicit "" truncates or creates an empty file; only an
			// omitted content field is incomplete.
			if strings.TrimSpace(in.Path) == "" || !argumentPresent(req, "content") {
				return nil, TextOut{}, errors.New("edit_file mode=write requires path and content")
			}
			if in.DryRun {
				return nil, TextOut{}, errors.New("edit_file dry_run applies to mode=patch only; a whole-file write has no preflight")
			}
			c := a.config.Get()
			path, err := resolveConfigPath(c, in.Path)
			if err != nil {
				return nil, TextOut{}, err
			}
			if int64(len(in.Content)) > c.MaxFileBytes {
				return nil, TextOut{}, errors.New("file too large: use file_transfer(action=prepare) for large binary files")
			}
			if err = atomicWorkspaceFile(c, path, []byte(in.Content)); err != nil {
				return nil, TextOut{}, err
			}
			return nil, TextOut{fmt.Sprintf("written %d bytes to %s", len(in.Content), path)}, nil
		case "patch":
			if strings.TrimSpace(in.Patch) == "" {
				return nil, TextOut{}, errors.New("edit_file mode=patch requires patch")
			}
			if in.DryRun {
				out, err := a.applyCodexPatchDryRun(ctx, in.Patch)
				return nil, out, err
			}
			out, err := a.applyCodexPatch(ctx, in.Patch)
			return nil, out, err
		default:
			return nil, TextOut{}, errors.New("edit_file mode must be write or patch")
		}
	})
}

// ---- find ----------------------------------------------------------------

type FindInput struct {
	Mode    string `json:"mode" jsonschema:"list, tree or glob."`
	Path    string `json:"path,omitempty" jsonschema:"Directory to list or search; defaults to the default working directory."`
	Pattern string `json:"pattern,omitempty" jsonschema:"Glob pattern for mode=glob, relative to path, e.g. **/*.go. An invalid glob is an error."`
	Depth   int    `json:"depth,omitempty" jsonschema:"Maximum depth for mode=tree; omitted or 0 uses the default (3), a negative value is an error."`
}

func (a *App) registerFind(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "find", Title: "Find",
		Description: "Locate files. mode=list lists one directory as-is (sizes, no ignore filtering). mode=tree renders a bounded ASCII tree and mode=glob matches a glob below the path; both run on ripgrep, skip .gitignore'd and generated directories (node_modules, dist, build, ...) and never follow symlinks. The tree shows a directory only if it holds at least one non-ignored file, so empty directories are omitted. A glob is relative to the path: *.go matches one level, **/*.go any depth, {a,b} alternates; dot files and directories are reached only by a pattern that names the dot segment (e.g. .github/**).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in FindInput) (*mcp.CallToolResult, TextOut, error) {
		switch in.Mode {
		case "list":
			if in.Depth != 0 {
				return nil, TextOut{}, errors.New("find mode=list does not take depth; use mode=tree")
			}
			return a.listWorkspaceDirectory(ctx, PathInput{Path: in.Path})
		case "tree":
			if in.Pattern != "" {
				return nil, TextOut{}, errors.New("find mode=tree does not take pattern; use mode=glob")
			}
			v, e := a.parityTree(ctx, TreeInput{Path: in.Path, Depth: in.Depth})
			return nil, v, e
		case "glob":
			if strings.TrimSpace(in.Pattern) == "" {
				return nil, TextOut{}, errors.New("find mode=glob requires pattern")
			}
			if in.Depth != 0 {
				return nil, TextOut{}, errors.New("find mode=glob does not take depth")
			}
			out, e := a.globFiles(ctx, GlobInput{Path: in.Path, Pattern: in.Pattern})
			return nil, out, e
		default:
			return nil, TextOut{}, errors.New("find mode must be list, tree or glob")
		}
	})
}

// ---- search --------------------------------------------------------------

type SearchFileInput struct {
	Pattern    string `json:"pattern" jsonschema:"Regular expression in Rust regex syntax (RE2 family: no lookaround or backreferences). An invalid regex is an error."`
	Path       string `json:"path,omitempty" jsonschema:"Directory or file to search; defaults to the default working directory."`
	Include    string `json:"include,omitempty" jsonschema:"Only search files matching this gitignore-style glob, relative to the search path (a pattern without / matches a file name at any depth). Not allowed when path is a single file."`
	Context    int    `json:"context,omitempty" jsonschema:"Lines of context around each match."`
	FilesOnly  bool   `json:"files_only,omitempty" jsonschema:"Return matching file names only."`
	IgnoreCase bool   `json:"ignore_case,omitempty" jsonschema:"Case-insensitive matching."`
	MaxResults int    `json:"max_results,omitempty" jsonschema:"Bound the number of returned matches."`
}

func (a *App) registerSearch(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "search", Title: "Search",
		Description: "Regex search of file contents, run by ripgrep, with bounded results. Output is path:line:text for matches and path-line-text for context, with paths relative to the search path. Optional include glob, case folding, context lines and files-only mode. Skips binary files (NUL detection), .gitignore'd and generated directories, files larger than max_search_file_bytes, and never follows symlinks; a single file can be searched directly.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in SearchFileInput) (*mcp.CallToolResult, TextOut, error) {
		if strings.TrimSpace(in.Pattern) == "" {
			return nil, TextOut{}, errors.New("search requires pattern")
		}
		out, err := a.grepFiles(ctx, GrepInput{
			Path: in.Path, Pattern: in.Pattern, Context: in.Context,
			FilesOnly: in.FilesOnly, IgnoreCase: in.IgnoreCase,
			Include: in.Include, MaxResults: in.MaxResults,
		})
		return nil, out, err
	})
}

// ---- skills --------------------------------------------------------------

type SkillsInput struct {
	Action   string `json:"action" jsonschema:"list or read."`
	Search   string `json:"search,omitempty" jsonschema:"Literal filter of names and descriptions for action=list."`
	Limit    int    `json:"limit,omitempty" jsonschema:"Return at most this many Skills for action=list; 0 returns all."`
	Compact  bool   `json:"compact,omitempty" jsonschema:"Return names only for action=list."`
	Name     string `json:"name,omitempty" jsonschema:"Skill name for action=read."`
	Resource string `json:"resource,omitempty" jsonschema:"Skill-relative support document; default SKILL.md."`
	Offset   int    `json:"offset,omitempty" jsonschema:"Line offset in the Skill body."`
	MaxLines int    `json:"max_lines,omitempty" jsonschema:"Maximum lines to return."`
}

func (a *App) registerSkills(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "skills", Title: "Skills",
		Description: "Search and read the canonical Skills library. action=list filters by name and description with an optional limit and a names-only mode; action=read returns one Skill body or one of its support documents.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in SkillsInput) (*mcp.CallToolResult, TextOut, error) {
		switch in.Action {
		case "list":
			v, err := a.listCanonicalSkillsPage(in.Search, in.Limit, in.Compact)
			if err != nil {
				return nil, TextOut{}, err
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: v.Content}}}, TextOut{v.Content}, nil
		case "read":
			if strings.TrimSpace(in.Name) == "" {
				return nil, TextOut{}, errors.New("skills action=read requires name")
			}
			v, err := a.readCanonicalSkill(SkillReadInput{
				Name: in.Name, Resource: in.Resource, Offset: in.Offset, Limit: in.MaxLines,
			})
			return nil, TextOut{v.Content}, err
		default:
			return nil, TextOut{}, errors.New("skills action must be list or read")
		}
	})
}

// ---- mcp -----------------------------------------------------------------

type MCPInput struct {
	Action    string         `json:"action" jsonschema:"sources, tools, schema or call."`
	Source    string         `json:"source,omitempty" jsonschema:"Module identifier from action=sources."`
	Query     string         `json:"query,omitempty" jsonschema:"Literal name/description filter for action=tools."`
	Limit     int            `json:"limit,omitempty" jsonschema:"Bound the number of returned matches."`
	Tool      string         `json:"tool,omitempty" jsonschema:"Exact upstream tool name for action=schema or call."`
	Arguments map[string]any `json:"arguments,omitempty" jsonschema:"Upstream tool arguments for action=call."`
}

func (a *App) registerMCP(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "mcp", Title: "Shared MCP",
		Description: "Work with shared AgentGateway MCP routes, which stay the only route registry. action=sources lists modules; action=tools lists one module's tool summaries or filters by a literal name; action=schema returns one tool's exact input schema; action=call invokes it.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in MCPInput) (*mcp.CallToolResult, any, error) {
		switch in.Action {
		case "sources":
			if in.Limit < 0 {
				return nil, nil, errors.New("limit must be nonnegative")
			}
			sources, err := a.listSources(ctx)
			if err != nil {
				return nil, nil, err
			}
			out := SourcesOut{Sources: sources, Total: len(sources)}
			if in.Query != "" || in.Limit > 0 {
				filtered := make([]UpstreamSource, 0, len(sources))
				for _, src := range sources {
					if in.Query != "" && !strings.Contains(strings.ToLower(src.Name+" "+src.Description), strings.ToLower(in.Query)) {
						continue
					}
					filtered = append(filtered, src)
				}
				total := len(filtered)
				if in.Limit > 0 && in.Limit < len(filtered) {
					filtered = filtered[:in.Limit]
				}
				out = SourcesOut{Sources: filtered, Total: total}
			}
			return nil, out, nil
		case "tools":
			v, err := a.searchRouteTools(ctx, SearchMCPInput{Query: in.Query, Source: in.Source, Limit: in.Limit})
			return nil, v, err
		case "schema":
			if strings.TrimSpace(in.Tool) == "" {
				return nil, nil, errors.New("mcp action=schema requires tool")
			}
			return a.mcpToolSchema(ctx, in.Source, in.Tool)
		case "call":
			if strings.TrimSpace(in.Tool) == "" {
				return nil, nil, errors.New("mcp action=call requires tool")
			}
			args := in.Arguments
			if args == nil {
				args = map[string]any{}
			}
			return a.mcpCallTool(ctx, in.Source, in.Tool, args)
		default:
			return nil, nil, errors.New("mcp action must be sources, tools, schema or call")
		}
	})
}

// ---- show_changes --------------------------------------------------------

func (a *App) registerShowChanges(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "show_changes", Title: "Review changes",
		Description: "Diff the project since its review baseline and, on MCP Apps clients, render the review card. The summary lists every changed path; include_patch adds the patch. since is project_open or last_review. Pass an explicit scope to keep a last-review checkpoint across reconnects; without one the project baseline is used and the result says so.",
		Meta:        mcp.Meta{"ui": map[string]any{"resourceUri": reviewUIURI}, "openai/outputTemplate": reviewUIURI},
		InputSchema: inputSchemaWithEnums[ShowChangesInput](map[string][]any{"since": {"project_open", "last_review"}}),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in ShowChangesInput) (*mcp.CallToolResult, ShowChangesOutput, error) {
		out, payload, err := a.reviewChanges(ctx, req, in)
		if err != nil {
			return nil, out, err
		}
		if req.Session != nil {
			if init := req.Session.InitializeParams(); init != nil && init.Capabilities != nil {
				if _, ok := init.Capabilities.Extensions[reviewExtension]; ok && payload.PatchIncluded {
					out.Output = strings.TrimSuffix(out.Output, payload.Patch)
				}
			}
		}
		return &mcp.CallToolResult{Meta: mcp.Meta{reviewMetaKey: payload}}, out, nil
	})
}

// ---- brief ---------------------------------------------------------------

type BriefInput struct {
	Sections  string `json:"sections,omitempty" jsonschema:"Comma-separated subset of identity,skills,project,bootstrap,saved (or all), or exactly one of config,notes,time. Default identity,project,saved. Any other value is an error."`
	Directory string `json:"directory,omitempty" jsonschema:"Project directory whose AGENTS.md rules the project section should render."`
	Scope     string `json:"scope,omitempty" jsonschema:"Stable task scope; required on the sessionless endpoint for saved state."`
	MaxBytes  int    `json:"max_bytes,omitempty" jsonschema:"Byte cap for the whole response, section titles included; 0 leaves it uncapped (the Skills section stays bounded by max_output_bytes)."`
	Key       string `json:"key,omitempty" jsonschema:"Note key for sections=notes."`
	Prefix    string `json:"prefix,omitempty" jsonschema:"Note key prefix for sections=notes."`
}

func (a *App) registerBrief(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "brief", Title: "Brief",
		Description: "The single read-only status entry. sections picks what to render: identity, project rules, saved task state (the default three), the Skill catalogue, bootstrap context, configuration, notes, or the current time. The full Skill catalogue is only included when asked for.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in BriefInput) (*mcp.CallToolResult, TextOut, error) {
		requested := strings.TrimSpace(in.Sections)
		if requested == "" {
			requested = "identity,project,saved"
		}
		if err := validateBriefSections(requested); err != nil {
			return nil, TextOut{}, err
		}
		if in.MaxBytes < 0 {
			return nil, TextOut{}, errors.New("brief max_bytes must be 0 (uncapped) or a positive byte count")
		}
		sections := parseBriefSections(requested)
		only := func(name string) bool { return sections[name] && countTrue(sections) == 1 }
		switch {
		case only("config"):
			// The running build names itself first, from the one version
			// constant, so no document has to carry the live version.
			return nil, TextOut{capBriefBytes("version="+version+"\n"+tuningText(a.config.Get()), in.MaxBytes)}, nil
		case only("notes"):
			v, err := a.recallNotes(ctx, req, RecallInput{Scope: in.Scope, Key: in.Key, Prefix: in.Prefix})
			v.Output = capBriefBytes(v.Output, in.MaxBytes)
			return nil, v, err
		case only("time"):
			return nil, TextOut{capBriefBytes(time.Now().UTC().Format("2006-01-02 15:04:05 UTC"), in.MaxBytes)}, nil
		}
		saved := ""
		if sections["saved"] {
			handover, err := a.taskHandover(ctx, req, in.Scope)
			if err != nil {
				if !errors.Is(err, errTaskScopeRequired) {
					return nil, TextOut{}, err
				}
				saved = "No task scope was resolved; saved plan/notes were not restored. Reuse an explicit task scope to resume."
			} else if handover != "" {
				saved = strings.TrimRight(handover, "\n")
			} else {
				saved = "No saved plan or notes exist for this task scope. Start this task fresh; do not search or import another task's state."
			}
		}
		return nil, TextOut{capBriefBytes(a.buildAgentBrief(sections, in.MaxBytes, saved, in.Directory), in.MaxBytes)}, nil
	})
}

// ---- task_state ----------------------------------------------------------

type TaskStateInput struct {
	Action      string     `json:"action" jsonschema:"plan or note."`
	Explanation string     `json:"explanation,omitempty" jsonschema:"Why the plan changed."`
	Plan        []PlanStep `json:"plan,omitempty" jsonschema:"Plan steps for action=plan; an empty list clears the saved plan."`
	Key         string     `json:"key,omitempty" jsonschema:"Note key for action=note."`
	Value       string     `json:"value,omitempty" jsonschema:"Note value; an empty string deletes the key."`
	Scope       string     `json:"scope,omitempty" jsonschema:"Stable task scope; required on the sessionless endpoint."`
}

func (a *App) registerTaskState(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "task_state", Title: "Task state",
		Description: "Write task scratch state; this is not long-term memory. action=plan replaces the plan, and an empty plan list clears it. action=note saves one bounded note, and an empty value deletes the key. Read either back through the read-only status entry with sections=saved or sections=notes.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in TaskStateInput) (*mcp.CallToolResult, TextOut, error) {
		switch in.Action {
		case "plan":
			// nil is an omitted plan; an explicit [] decodes to an empty,
			// non-nil slice and clears the saved plan.
			if in.Plan == nil {
				return nil, TextOut{}, errors.New("task_state action=plan requires plan")
			}
			v, err := a.parityUpdatePlan(ctx, req, PlanInput{Explanation: in.Explanation, Plan: in.Plan, Scope: in.Scope})
			return nil, v, err
		case "note":
			if strings.TrimSpace(in.Key) == "" {
				return nil, TextOut{}, errors.New("task_state action=note requires key")
			}
			v, err := a.rememberNote(ctx, req, NoteInput{Key: in.Key, Value: in.Value, Scope: in.Scope})
			return nil, v, err
		default:
			return nil, TextOut{}, errors.New("task_state action must be plan or note")
		}
	})
}

// ---- file_transfer -------------------------------------------------------

type FileTransferInput struct {
	Action    string `json:"action" jsonschema:"prepare, export or import."`
	Direction string `json:"direction,omitempty" jsonschema:"prepare only: upload or download."`
	Path      string `json:"path,omitempty" jsonschema:"VPS path: upload target, download source, export source, or import destination."`
	Overwrite bool   `json:"overwrite,omitempty" jsonschema:"prepare upload only: allow replacing an existing file."`
	File      any    `json:"file,omitempty" jsonschema:"import only: a host file object {download_url,file_id,mime_type,file_name}, or the string \"staged:<name>\". JSON Schema cannot express a string-or-object union, so the handler validates the exact shape."`
	Scope     string `json:"scope,omitempty" jsonschema:"Stable task scope for review continuity."`
}

func (a *App) registerFileTransfer(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "file_transfer", Title: "File transfer",
		Description: "Move files that should not travel as text. action=prepare issues a resumable upload (chunks with offsets) or a download ticket. action=export publishes a VPS file with SHA-256 and, under the embed threshold, an MCP resource. action=import downloads a file object's public HTTPS download_url (private, loopback, link-local and other reserved addresses are refused, also after DNS resolution and on redirects) or a staged:<name> file to a new path without overwriting.",
		Meta:        mcp.Meta{"openai/toolInvocation/invoking": "Preparing file transfer", "openai/toolInvocation/invoked": "File transfer ready"},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in FileTransferInput) (*mcp.CallToolResult, any, error) {
		switch in.Action {
		case "prepare":
			if strings.TrimSpace(in.Path) == "" || (in.Direction != "upload" && in.Direction != "download") {
				return nil, nil, errors.New("file_transfer action=prepare requires path and direction=upload|download")
			}
			c := a.config.Get()
			id, err := a.transfers.prepareWorkspace(c, TransferInput{Direction: in.Direction, Scope: in.Scope, Path: in.Path, Overwrite: in.Overwrite})
			if err != nil {
				return nil, nil, err
			}
			method := "PUT"
			if in.Direction == "download" {
				method = "GET"
			}
			base := strings.TrimRight(c.PublicURL, "/")
			if base == "" {
				base = "http://" + c.Listen
			}
			return nil, TransferOutput{Method: method, URL: base + "/transfer/" + id, MaxBytes: c.MaxFileBytes, ExpiresMinutes: 20, Note: "Treat the ticket URL as a secret. For uploads over 16 MiB use sequential PATCH chunks of at most 16 MiB with Upload-Offset and Upload-Length; a mismatch returns 409 with the authoritative offset. The server computes SHA-256 and returns it in the receipt (no client-supplied checksum is accepted). Downloads support HTTP Range, bind to the prepared file identity and reject replacement while allowing in-place content changes. Use action=export for an immutable snapshot."}, nil
		case "export":
			if strings.TrimSpace(in.Path) == "" {
				return nil, nil, errors.New("file_transfer action=export requires path")
			}
			v, err := a.exportFile(ctx, ExportInput{Path: in.Path})
			if err != nil {
				return nil, nil, err
			}
			if v.Bytes <= maxEmbeddedResourceBytes {
				uri := "agentmcp://artifact/" + filepath.Base(v.URL)
				size := v.Bytes
				return &mcp.CallToolResult{Content: []mcp.Content{
					&mcp.TextContent{Text: fmt.Sprintf("Exported %s (%d bytes, SHA-256 %s).", v.Name, v.Bytes, v.Sha256)},
					&mcp.ResourceLink{URI: uri, Name: v.Name, MIMEType: v.MimeType, Size: &size},
				}}, v, nil
			}
			return nil, v, nil
		case "import":
			if strings.TrimSpace(in.Path) == "" || in.File == nil {
				return nil, nil, errors.New("file_transfer action=import requires path and file")
			}
			v, err := a.importHostFile(ctx, HostImportInput{File: in.File, Path: in.Path, Scope: in.Scope}, attachmentHTTP)
			if err != nil {
				return nil, nil, err
			}
			return nil, v, nil
		default:
			return nil, nil, errors.New("file_transfer action must be prepare, export or import")
		}
	})
}

// ---- settings ------------------------------------------------------------

func (a *App) registerSettings(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "settings", Title: "Settings",
		Description: "Hot-update tunable limits; omitted fields keep their value. Read current values through the read-only status entry with sections=config. reset restores every tunable default before applying the other fields.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in SettingsInput) (*mcp.CallToolResult, TextOut, error) {
		c, err := a.config.Update(in)
		if err != nil {
			return nil, TextOut{}, err
		}
		return nil, TextOut{"saved and active:\n" + tuningText(c)}, nil
	})
}

// registerAllTools registers the complete advertised surface. Tests call this
// instead of a list of per-area registrars, so a surface change lands in one
// place and cannot drift between the binary and the test harness.
func (a *App) registerAllTools(s *mcp.Server) {
	a.registerShell(s)
	a.registerReadFile(s)
	a.registerEditFile(s)
	a.registerFind(s)
	a.registerSearch(s)
	a.registerSkills(s)
	a.registerMCP(s)
	a.registerShowChanges(s)
	a.registerBrief(s)
	a.registerTaskState(s)
	a.registerFileTransfer(s)
	a.registerSettings(s)
	// Non-tool protocol surface: the versioned artifact resource and the
	// review-UI resource the show_changes card points at.
	a.registerExportResources(s)
	a.registerReviewUI(s)
}

// ---- shared helpers ------------------------------------------------------

// inputSchemaWithEnums infers In's input schema exactly as the SDK would and
// adds an enum to the named string properties, which a struct tag cannot
// express. A name that is not a property is a programming error and panics at
// registration, like any other invalid tool definition.
func inputSchemaWithEnums[In any](enums map[string][]any) *jsonschema.Schema {
	schema, err := jsonschema.For[In](nil)
	if err != nil {
		panic(err)
	}
	for name, values := range enums {
		property := schema.Properties[name]
		if property == nil {
			panic("enum for unknown input property " + name)
		}
		property.Enum = values
	}
	return schema
}

// argumentPresent reports whether the caller sent the named argument at all.
// A typed input cannot tell an omitted string field from an explicit "" once
// both have decoded to the zero value; the raw arguments can, and reading them
// keeps the published schema a plain string instead of a nullable one.
func argumentPresent(req *mcp.CallToolRequest, name string) bool {
	if req == nil || req.Params == nil {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(req.Params.Arguments, &fields) != nil {
		return false
	}
	_, ok := fields[name]
	return ok
}

func isImagePath(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp":
		return true
	}
	return false
}

func countTrue(set map[string]bool) int {
	n := 0
	for _, on := range set {
		if on {
			n++
		}
	}
	return n
}
