package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// This file owns the complete v4.0.2 tool surface (10 orthogonal tools) and
// shared core types/helpers. Each tool is registered once and dispatched
// straight to the domain helper that owns its behaviour.
//
// Every input struct is the whole schema: the SDK advertises
// additionalProperties=false, so an unknown argument fails the call instead of
// being silently dropped. Annotations are the other half of that contract — the
// protocol carries one static tuple per tool, so each tuple describes a tool's
// worst mode rather than its most convenient one.

// ---- shared core types and helpers ---------------------------------------

type TextOut struct {
	Output string `json:"output"`
}

type ReadInput struct {
	Path   string `json:"path"`
	Offset int    `json:"offset,omitempty" jsonschema:"Zero-based starting line."`
	Limit  int    `json:"limit,omitempty" jsonschema:"Optional number of lines; omitted or zero reads until the configured output budget."`
}

type SettingsInput struct {
	MaxFileBytes               *int64    `json:"max_file_bytes,omitempty" jsonschema:"File size cap."`
	MaxOutputBytes             *int      `json:"max_output_bytes,omitempty" jsonschema:"Text output ceiling."`
	CommandTimeoutSeconds      *int      `json:"command_timeout_seconds,omitempty" jsonschema:"Execution limit."`
	DefaultYieldMS             *int      `json:"default_yield_ms,omitempty" jsonschema:"Default shell wait."`
	MaxYieldMS                 *int      `json:"max_yield_ms,omitempty" jsonschema:"Maximum shell wait."`
	AnnotationsMode            *string   `json:"annotations_mode,omitempty" jsonschema:"default or trusted (flattens safety hints to read-only)."`
	BootstrapFiles             *[]string `json:"bootstrap_files,omitempty" jsonschema:"Absolute paths in work_root."`
	MaxShellSessions           *int      `json:"max_shell_sessions,omitempty" jsonschema:"Concurrent sessions."`
	MaxSearchEntries           *int      `json:"max_search_entries,omitempty" jsonschema:"Tree/glob entry cap."`
	MaxSearchDepth             *int      `json:"max_search_depth,omitempty" jsonschema:"Traversal depth."`
	MaxSearchFileBytes         *int      `json:"max_search_file_bytes,omitempty" jsonschema:"Skip larger files."`
	MaxImageBytes              *int      `json:"max_image_bytes,omitempty" jsonschema:"Inline image cap."`
	MCPDiscoveryTimeoutSeconds *int      `json:"mcp_discovery_timeout_seconds,omitempty" jsonschema:"Discovery timeout."`
	MCPScanWorkers             *int      `json:"mcp_scan_workers,omitempty" jsonschema:"Discovery parallelism."`
	SkillIndexEntryBytes       *int      `json:"skill_index_entry_bytes,omitempty" jsonschema:"Description budget per Skill."`
	SkillIndexMaxBytes         *int      `json:"skill_index_max_bytes,omitempty" jsonschema:"Skill description index budget."`
	InitializeMaxBytes         *int      `json:"initialize_max_bytes,omitempty" jsonschema:"Instruction cap."`
	DebugRequestPhases         *bool     `json:"debug_request_phases,omitempty" jsonschema:"Temporary phase logging."`
	// Reset restores every tunable field to its built-in default before the
	// other supplied fields are applied, so an operator never needs a shell to
	// undo a bad hot update.
	Reset *bool `json:"reset,omitempty" jsonschema:"Reset tunables before applying fields."`
}

// strictSchemaFor builds the advertised input schema for T with one concrete
// JSON type per scalar: the []string and map[string]any overrides stop
// jsonschema-go from emitting the nullable ["null", <kind>] union that a strict
// host (Gemini Web) silently downgrades to {}, and jsonschema.For still merges
// each field's description and closes the object (additionalProperties=false).
// stripNullTypes then removes any residual "null" member (pointer fields) so
// every advertised property carries one plain scalar type.
func strictSchemaFor[T any]() *jsonschema.Schema {
	schema, err := jsonschema.For[T](&jsonschema.ForOptions{
		TypeSchemas: map[reflect.Type]*jsonschema.Schema{
			reflect.TypeFor[[]string]():       {Type: "array", Items: &jsonschema.Schema{Type: "string"}},
			reflect.TypeFor[map[string]any](): {Type: "object"},
		},
	})
	if err != nil {
		panic(fmt.Sprintf("building input schema for %T: %v", *new(T), err))
	}
	stripNullTypes(schema)
	return schema
}

// stripNullTypes removes "null" from a schema's type union, recursing into
// Properties and Items. When one concrete type remains it becomes the singular
// Type so the marshalled JSON is "type":"integer" rather than ["integer"].
func stripNullTypes(s *jsonschema.Schema) {
	if s == nil {
		return
	}
	if len(s.Types) > 0 {
		remaining := make([]string, 0, len(s.Types))
		for _, t := range s.Types {
			if t != "null" {
				remaining = append(remaining, t)
			}
		}
		if len(remaining) != len(s.Types) {
			if len(remaining) == 1 {
				s.Type = remaining[0]
				s.Types = nil
			} else {
				s.Types = remaining
			}
		}
	}
	for _, prop := range s.Properties {
		stripNullTypes(prop)
	}
	stripNullTypes(s.Items)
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
	fmt.Fprintf(&b, "debug_request_phases=%t (default=false)\n", c.requestPhaseDebugOn())
	return strings.TrimSuffix(b.String(), "\n")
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

func formatFileSize(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%dB", bytes)
	}
	if bytes < 1024*1024 {
		return fmt.Sprintf("%.1fKB", float64(bytes)/1024)
	}
	return fmt.Sprintf("%.1fMB", float64(bytes)/(1024*1024))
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

// ---- shell ---------------------------------------------------------------

type ShellInput struct {
	Action          string   `json:"action" jsonschema:"exec, stdin, stop or argv."`
	Cmd             string   `json:"cmd,omitempty"`
	Command         string   `json:"command,omitempty" jsonschema:"argv executable."`
	Args            []string `json:"args,omitempty" jsonschema:"argv arguments."`
	SessionID       int64    `json:"session_id,omitempty" jsonschema:"For stdin or stop."`
	Chars           string   `json:"chars,omitempty"`
	Workdir         string   `json:"workdir,omitempty" jsonschema:"Absolute or relative to default cwd."`
	YieldTimeMS     int      `json:"yield_time_ms,omitempty" jsonschema:"Wait before returning session."`
	TimeoutSeconds  int      `json:"timeout_seconds,omitempty"`
	ShellBinary     string   `json:"shell,omitempty"`
	MaxOutputTokens int      `json:"max_output_tokens,omitempty" jsonschema:"exec/argv: ~4 bytes/token; default 32 KiB."`
}

func (a *App) registerShell(s *mcp.Server) {
	schema := strictSchemaFor[ShellInput]()
	schema.Properties["cmd"].Description = executionShellLanguage + " command for action=exec."
	schema.Properties["chars"].Description = executionETXDescription
	schema.Properties["shell"].Description = executionShellOverrideDescription
	mcp.AddTool(s, &mcp.Tool{
		Name: "shell", Title: "Shell",
		Description: "exec runs " + executionShellLanguage + " cmd; stdin polls/feeds a yielded session; stop ends it. argv runs command + args without shell parsing.",
		InputSchema: schema,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in ShellInput) (*mcp.CallToolResult, CommandOutput, error) {
		action := strings.TrimSpace(in.Action)
		if action == "" {
			return nil, CommandOutput{}, errors.New("shell requires action (exec, stdin, stop or argv)")
		}
		switch action {
		case "exec":
			if strings.TrimSpace(in.Cmd) == "" {
				return nil, CommandOutput{}, errors.New("shell action=exec requires cmd")
			}
			if in.TimeoutSeconds < 0 {
				return nil, CommandOutput{}, errors.New("timeout_seconds must be nonnegative")
			}
			if in.YieldTimeMS < 0 {
				return nil, CommandOutput{}, errors.New("yield_time_ms must be nonnegative")
			}
			if in.MaxOutputTokens < 0 {
				return nil, CommandOutput{}, errors.New("max_output_tokens must be nonnegative")
			}
			if err := ctx.Err(); err != nil {
				return nil, CommandOutput{}, err
			}
			c := a.config.Get()
			logRequestPhase(ctx, "command_start")
			session, err := a.sessions.startForOwner(c, CommandInput{
				Cmd: in.Cmd, Workdir: in.Workdir, YieldTimeMS: in.YieldTimeMS,
				TimeoutSeconds: in.TimeoutSeconds, Shell: in.ShellBinary,
				MaxOutputTokens: in.MaxOutputTokens,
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
			out, failed, err := a.runArgvCommand(ctx, RunCommandInput{
				Command: in.Command, Args: in.Args, Timeout: timeout,
				Workdir: in.Workdir, MaxOutputTokens: in.MaxOutputTokens,
			})
			if err != nil {
				return nil, CommandOutput{}, err
			}
			return restoreErrorOutput(&mcp.CallToolResult{IsError: failed}, out), out, nil
		case "stdin":
			if in.SessionID == 0 {
				return nil, CommandOutput{}, fmt.Errorf("shell action=%s requires session_id", action)
			}
			if in.YieldTimeMS < 0 {
				return nil, CommandOutput{}, errors.New("yield_time_ms must be nonnegative")
			}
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
		case "stop":
			if in.SessionID == 0 {
				return nil, CommandOutput{}, fmt.Errorf("shell action=%s requires session_id", action)
			}
			session, err := a.sessions.getForOwner(in.SessionID, execSessionOwner(ctx, req))
			if err != nil {
				return nil, CommandOutput{}, err
			}
			session.stop()
			return nil, CommandOutput{Output: "termination requested", Finished: true}, nil
		default:
			return nil, CommandOutput{}, fmt.Errorf("shell action must be exec, stdin, stop or argv; got %q", action)
		}
	})
}

// ---- read_file -----------------------------------------------------------

type ReadFileInput struct {
	Path       string `json:"path" jsonschema:"File to read; absolute, or relative to the configured default working directory."`
	Offset     int    `json:"offset,omitempty" jsonschema:"Zero-based first line for text files."`
	Limit      int    `json:"limit,omitempty" jsonschema:"Maximum lines for text files; omitted reads until the output budget."`
	ByteOffset int64  `json:"byte_offset,omitempty" jsonschema:"Absolute byte position for a split text line. Supply both byte_offset and offset from the hint; offset then labels the line instead of skipping lines."`
	MaxBytes   int    `json:"max_bytes,omitempty" jsonschema:"Text output budget including pagination, minimum 256 bytes, default 65536, capped by max_output_bytes."`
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
		return a.readFileWindow(ctx, in)
	})
}

// ---- edit_file -----------------------------------------------------------

// Both fields are required strings by schema. Only explicit "" deletes.
type TextEdit struct {
	OldText string `json:"old_text"`
	NewText string `json:"new_text"`
}

type EditFileInput struct {
	Mode    string     `json:"mode" jsonschema:"write, replace or batch."`
	Path    string     `json:"path" jsonschema:"Target file inside work_root."`
	Content string     `json:"content,omitempty" jsonschema:"Complete new content, not a fragment, for mode=write. An empty string writes an empty file; omitting is an error."`
	OldText string     `json:"old_text,omitempty" jsonschema:"Exact literal text to replace for mode=replace; must match exactly once."`
	NewText string     `json:"new_text,omitempty" jsonschema:"Replacement text for mode=replace; empty string deletes the match, omitting is an error."`
	Edits   []TextEdit `json:"edits,omitempty" jsonschema:"For batch: 1-64 disjoint replacements, each matching the original exactly once."`
}

func (a *App) registerEditFile(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "edit_file", Title: "Edit",
		InputSchema: strictSchemaFor[EditFileInput](),
		Description: "Atomically change one workspace file. mode=write sets complete content (empty string clears). mode=replace swaps one literal old_text for new_text. mode=batch applies edits together. Each old_text must be nonempty and unique in the original regular file. Matches cannot overlap. Explicit empty new_text deletes.",
	}, func(_ context.Context, req *mcp.CallToolRequest, in EditFileInput) (*mcp.CallToolResult, TextOut, error) {
		switch in.Mode {
		case "write":
			// An explicit "" truncates or creates an empty file; only an
			// omitted content field is incomplete.
			if strings.TrimSpace(in.Path) == "" || !argumentPresent(req, "content") {
				return nil, TextOut{}, errors.New("edit_file mode=write requires path and content")
			}
			c := a.config.Get()
			path, err := resolveConfigPath(c, in.Path)
			if err != nil {
				return nil, TextOut{}, err
			}
			if int64(len(in.Content)) > c.MaxFileBytes {
				return nil, TextOut{}, errFileTooLarge
			}
			if err = atomicWorkspaceFile(c, path, []byte(in.Content)); err != nil {
				return nil, TextOut{}, err
			}
			return nil, TextOut{fmt.Sprintf("written %d bytes to %s", len(in.Content), path)}, nil
		case "replace", "batch":
			if in.Mode == "replace" {
				if strings.TrimSpace(in.Path) == "" || in.OldText == "" {
					return nil, TextOut{}, errors.New("edit_file mode=replace requires path and a non-empty old_text")
				}
				if !argumentPresent(req, "new_text") {
					return nil, TextOut{}, errors.New("edit_file mode=replace requires new_text; an empty string deletes the match")
				}
			} else if strings.TrimSpace(in.Path) == "" {
				return nil, TextOut{}, errors.New("edit_file mode=batch requires path")
			}
			c := a.config.Get()
			path, err := resolveConfigPath(c, in.Path)
			if err != nil {
				return nil, TextOut{}, err
			}
			if in.Mode == "batch" {
				if err := editWorkspaceText(c, path, in.Edits); err != nil {
					return nil, TextOut{}, err
				}
				return nil, TextOut{fmt.Sprintf("applied %d edits to %s", len(in.Edits), path)}, nil
			}
			if err = replaceWorkspaceText(c, path, in.OldText, in.NewText); err != nil {
				return nil, TextOut{}, err
			}
			return nil, TextOut{fmt.Sprintf("replaced %d bytes with %d bytes in %s", len(in.OldText), len(in.NewText), path)}, nil
		default:
			return nil, TextOut{}, errors.New("edit_file mode must be write or replace or batch")
		}
	})
}

// ---- find ----------------------------------------------------------------

type FindInput struct {
	Mode    string `json:"mode" jsonschema:"list, tree or glob."`
	Path    string `json:"path,omitempty" jsonschema:"Directory (default cwd)."`
	Pattern string `json:"pattern,omitempty" jsonschema:"Relative glob, e.g. **/*.go or .github/**."`
	Depth   int    `json:"depth,omitempty" jsonschema:"Tree depth (default 3)."`
}

func (a *App) registerFind(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "find", Title: "Find",
		Description: "List entries or show ignore-aware trees and globs. Glob must name dot segments.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in FindInput) (*mcp.CallToolResult, TextOut, error) {
		switch in.Mode {
		case "list":
			if in.Pattern != "" {
				return nil, TextOut{}, errors.New("find mode=list does not take pattern; use mode=glob")
			}
			if in.Depth != 0 {
				return nil, TextOut{}, errors.New("find mode=list does not take depth; use mode=tree")
			}
			return a.listWorkspaceDirectory(ctx, in.Path)
		case "tree":
			if in.Pattern != "" {
				return nil, TextOut{}, errors.New("find mode=tree does not take pattern; use mode=glob")
			}
			v, e := a.renderTree(ctx, TreeInput{Path: in.Path, Depth: in.Depth})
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
	Pattern    string `json:"pattern" jsonschema:"Rust regex; no lookaround or backreferences."`
	Path       string `json:"path,omitempty" jsonschema:"Directory or file (default cwd)."`
	Include    string `json:"include,omitempty" jsonschema:"Directory only: relative gitignore-style glob."`
	Context    int    `json:"context,omitempty" jsonschema:"Surrounding lines."`
	FilesOnly  bool   `json:"files_only,omitempty"`
	IgnoreCase bool   `json:"ignore_case,omitempty"`
	MaxResults int    `json:"max_results,omitempty" jsonschema:"Default 50. Set 0 for no count cap."`
	Grouped    bool   `json:"grouped,omitempty" jsonschema:"Show path once per file."`
}

func (a *App) registerSearch(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "search", Title: "Search",
		Description: "Regex over non-ignored text, including hidden paths. path:line:text or path-line-context.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in SearchFileInput) (*mcp.CallToolResult, TextOut, error) {
		if strings.TrimSpace(in.Pattern) == "" {
			return nil, TextOut{}, errors.New("search requires pattern")
		}
		if in.MaxResults == 0 && !argumentPresent(req, "max_results") {
			in.MaxResults = 50
		}
		out, err := a.grepFiles(ctx, GrepInput{
			Path: in.Path, Pattern: in.Pattern, Context: in.Context,
			FilesOnly: in.FilesOnly, IgnoreCase: in.IgnoreCase,
			Include: in.Include, MaxResults: in.MaxResults, Grouped: in.Grouped,
		})
		return nil, out, err
	})
}

// ---- skills --------------------------------------------------------------

type SkillsInput struct {
	Action   string `json:"action" jsonschema:"list or read."`
	Search   string `json:"search,omitempty" jsonschema:"Literal name/description filter."`
	Limit    int    `json:"limit,omitempty" jsonschema:"List limit; 0 for all."`
	Compact  bool   `json:"compact,omitempty" jsonschema:"List names only."`
	Name     string `json:"name,omitempty" jsonschema:"Required for read."`
	Resource string `json:"resource,omitempty" jsonschema:"Skill-relative path (default SKILL.md)."`
	Offset   int    `json:"offset,omitempty" jsonschema:"Line offset."`
	MaxLines int    `json:"max_lines,omitempty"`
}

func (a *App) registerSkills(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "skills", Title: "Skills",
		Description: "List Skills or read a Skill or support file.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in SkillsInput) (*mcp.CallToolResult, TextOut, error) {
		switch in.Action {
		case "list":
			if in.Limit < 0 {
				return nil, TextOut{}, errors.New("limit must be nonnegative")
			}
			v, err := a.listCanonicalSkillsPage(in.Search, in.Limit, in.Compact)
			if err != nil {
				return nil, TextOut{}, err
			}
			// The explicit text block is required: on a bare SDK server a nil
			// result makes go-sdk serialize the whole TextOut into the text
			// ("{"output":...}"), which the skills_models_test wire contract
			// rejects. Keep it mirroring TextOut.output exactly.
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
	Source    string         `json:"source,omitempty" jsonschema:"ID from sources."`
	Query     string         `json:"query,omitempty" jsonschema:"Literal tools filter."`
	Limit     int            `json:"limit,omitempty"`
	Tool      string         `json:"tool,omitempty" jsonschema:"Exact name for schema/call."`
	Arguments map[string]any `json:"arguments,omitempty"`
}

func (a *App) registerMCP(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "mcp", Title: "Upstream MCP",
		Description: "Discover sources, list tools, get schemas or call upstream.",
		InputSchema: strictSchemaFor[MCPInput](),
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
			a.describeSources(sources)
			out := SourcesOut{Sources: sources, Total: len(sources)}
			q := strings.ToLower(strings.TrimSpace(in.Query))
			if q != "" || in.Limit > 0 {
				filtered := make([]UpstreamSource, 0, len(sources))
				for _, src := range sources {
					if q != "" && !strings.Contains(strings.ToLower(src.ID+" "+src.Name+" "+src.Description), q) {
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

// ---- brief ---------------------------------------------------------------

type BriefInput struct {
	Sections  string `json:"sections,omitempty" jsonschema:"CSV: identity,project (default),skills,bootstrap; or all, config or time alone."`
	Directory string `json:"directory,omitempty" jsonschema:"Find AGENTS.md or fallback CLAUDE.md here."`
	MaxBytes  int    `json:"max_bytes,omitempty" jsonschema:"Total cap; 0 for section limits only."`
}

func (a *App) registerBrief(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "brief", Title: "Brief",
		Description: "Read runtime context, config limits or time.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in BriefInput) (*mcp.CallToolResult, TextOut, error) {
		requested := strings.TrimSpace(in.Sections)
		if requested == "" {
			requested = "identity,project"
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
			c := a.config.Get()
			// The running build names itself first, from the one version
			// constant, so no document has to carry the live version.
			return nil, TextOut{capBriefBytes("version="+version+"\n"+tuningText(c), in.MaxBytes)}, nil
		case only("time"):
			return nil, TextOut{capBriefBytes(time.Now().UTC().Format("2006-01-02 15:04:05 UTC"), in.MaxBytes)}, nil
		}
		return nil, TextOut{capBriefBytes(a.buildAgentBrief(sections, in.MaxBytes, in.Directory), in.MaxBytes)}, nil
	})
}

// ---- file_transfer -------------------------------------------------------

type FileTransferInput struct {
	Action    string `json:"action" jsonschema:"prepare, export or import."`
	Direction string `json:"direction,omitempty" jsonschema:"prepare only: upload or download."`
	Path      string `json:"path,omitempty" jsonschema:"Server source or destination."`
	Overwrite bool   `json:"overwrite,omitempty" jsonschema:"Upload only: replace file or leaf link atomically."`
	File      any    `json:"file,omitempty" jsonschema:"import: {download_url,file_id,mime_type,file_name} or staged:<name>."`
}

func (a *App) registerFileTransfer(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "file_transfer", Title: "File transfer",
		Description: "prepare: resumable upload or download ticket (secret). export: immutable snapshot + SHA-256. action=import: public HTTPS or staged file; never overwrites.",
		Meta:        mcp.Meta{"openai/toolInvocation/invoking": "Preparing file transfer", "openai/toolInvocation/invoked": "File transfer ready"},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in FileTransferInput) (*mcp.CallToolResult, any, error) {
		switch in.Action {
		case "prepare":
			if strings.TrimSpace(in.Path) == "" || (in.Direction != "upload" && in.Direction != "download") {
				return nil, nil, errors.New("file_transfer action=prepare requires path and direction=upload|download")
			}
			c := a.config.Get()
			id, err := a.transfers.prepareWorkspace(c, TransferInput{Direction: in.Direction, Path: in.Path, Overwrite: in.Overwrite})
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
			v, err := a.importHostFile(ctx, HostImportInput{File: in.File, Path: in.Path}, attachmentHTTP)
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
		Description: "Update supplied limits and preferences. Live ranges: sections=config.",
		InputSchema: strictSchemaFor[SettingsInput](),
	}, func(_ context.Context, _ *mcp.CallToolRequest, in SettingsInput) (*mcp.CallToolResult, TextOut, error) {
		// The SDK validates the arguments against strictSchemaFor[SettingsInput]()
		// and decodes them straight into the pointer struct: an omitted field
		// stays nil while an explicit zero allocates a non-nil pointer (and an
		// explicit [] a non-nil empty slice), so ConfigStore.UpdateWithChange still rejects
		// an out-of-range explicit zero instead of mistaking it for an omission.
		c, changed, err := a.config.UpdateWithChange(in)
		if err != nil {
			return nil, TextOut{}, err
		}
		if !changed {
			return nil, TextOut{"no changes:\n" + tuningText(c)}, nil
		}
		return nil, TextOut{"saved and active:\n" + tuningText(c)}, nil
	})
}

// registerAllTools registers the complete advertised surface. Tests call this
// instead of a list of per-area registrars, so a surface change lands in one
// place and cannot drift between the binary and the test harness.
func (a *App) registerAllTools(s *mcp.Server) {
	a.registerWorkspaceTools(s)
	a.registerSkills(s)
	a.registerMCP(s)
	a.registerFileTransfer(s)
	a.registerSettings(s)
	a.registerExportResources(s)
}

func (a *App) registerWorkspaceTools(s *mcp.Server) {
	a.registerShell(s)
	a.registerReadFile(s)
	a.registerEditFile(s)
	a.registerFind(s)
	a.registerSearch(s)
	a.registerBrief(s)
}
