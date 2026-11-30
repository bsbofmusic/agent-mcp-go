package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The v2 surface is a projection, not a second implementation. Every v2 tool
// names one or more original tools, and this file owns the only translation
// between the two: one merged schema on tools/list, one rewritten name and
// arguments object on tools/call.
//
// Why a projection instead of a rewrite:
//   - the 40 handlers, their input structs and their tests stay intact, so the
//     23 test files that construct those structs keep compiling;
//   - one setting is the whole rollback: tool_profile="legacy" restores the
//     original names with no rebuild and no restart;
//   - the real risk of a merge is parameters and annotations, which is exactly
//     what this file owns.
//
// This is a one-shot adapter with a scheduled exit (v2.1.0 deletes the legacy
// names), never a second registry and never a second permanent surface.

// v2ToolSpec is one advertised v2 tool.
type v2ToolSpec struct {
	Name    string
	Title   string
	Summary string
	Input   map[string]any
	// legacy lists every original tool this one forwards to.
	legacy []string
}

func props(pairs ...any) map[string]any {
	out := map[string]any{}
	for i := 0; i+1 < len(pairs); i += 2 {
		out[pairs[i].(string)] = pairs[i+1]
	}
	return out
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}
func intProp(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}
func boolProp(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}
func enumProp(desc string, values ...string) map[string]any {
	all := make([]any, len(values))
	for i, v := range values {
		all[i] = v
	}
	return map[string]any{"type": "string", "enum": all, "description": desc}
}
func arrProp(desc string, item map[string]any) map[string]any {
	return map[string]any{"type": "array", "items": item, "description": desc}
}

const scopeDesc = "Stable task scope. Required on the sessionless endpoint (/mcp/stateless) for task state and review checkpoints; reuse it across reconnects."

func v2Schemas() []*v2ToolSpec {
	return []*v2ToolSpec{
		{
			Name: "shell", Title: "Shell",
			legacy:  []string{"exec_command", "write_stdin", "stop_command", "run_command"},
			Summary: "Run, resume, feed or stop a remote command. action=exec spawns a POSIX shell command and returns a session handle if it outlives yield_time_ms; action=stdin polls or writes to that session; action=stop terminates it; action=argv runs one binary with an argument vector and no shell parsing. mode=argv on action=exec is the same as action=argv.",
			Input: map[string]any{"type": "object", "properties": props(
				"action", enumProp("Command operation.", "exec", "stdin", "stop", "argv"),
				"cmd", strProp("POSIX shell command (action=exec, mode=shell)."),
				"session_id", intProp("Session handle returned by an earlier exec (action=stdin|stop)."),
				"chars", strProp("Bytes to write to stdin; a lone \\u0003 interrupts the process group (action=stdin)."),
				"command", strProp("Single executable name on PATH (action=argv)."),
				"args", arrProp("Argument vector (action=argv).", map[string]any{"type": "string"}),
				"mode", enumProp("Execution style for action=exec.", "shell", "argv"),
				"workdir", strProp("Working directory; absolute or relative to the default working directory."),
				"yield_time_ms", intProp("Wait before returning a session handle; capped by max_yield_ms."),
				"timeout_seconds", intProp("Override the command timeout; capped by configuration."),
				"shell", strProp("Shell binary override (action=exec, mode=shell)."),
				"max_output_tokens", intProp("Bound the returned output tokens."),
				"scope", strProp(scopeDesc),
			), "required": []any{"action"}, "additionalProperties": false},
		},
		{
			Name: "read_file", Title: "Read",
			legacy:  []string{"read_file", "view_image"},
			Summary: "Read a text file as numbered lines, or an image as a native MCP image block. The kind is detected from the file itself, so there is no mode to choose.",
			Input: map[string]any{"type": "object", "properties": props(
				"path", strProp("File to read; absolute or relative to the default working directory."),
				"offset", intProp("Zero-based first line for text files."),
				"limit", intProp("Maximum lines for text files; omit to use the output budget."),
			), "required": []any{"path"}, "additionalProperties": false},
		},
		{
			Name: "edit_file", Title: "Edit",
			legacy:  []string{"write_file", "apply_patch"},
			Summary: "Change files. mode=write replaces one file atomically. mode=patch applies a *** Begin Patch block (add, delete, update, move) with preflight and best-effort rollback. dry_run preflights a patch and reports the plan without touching the disk.",
			Input: map[string]any{"type": "object", "properties": props(
				"mode", enumProp("Write style.", "write", "patch"),
				"path", strProp("Target file (mode=write)."),
				"content", strProp("Complete new content, not a fragment (mode=write)."),
				"patch", strProp("Patch text from *** Begin Patch through *** End Patch (mode=patch)."),
				"dry_run", boolProp("Preflight a patch and report what would change without writing."),
				"scope", strProp(scopeDesc),
			), "required": []any{"mode"}, "additionalProperties": false},
		},
		{
			Name: "find", Title: "Find",
			legacy:  []string{"list_directory", "tree", "glob"},
			Summary: "Locate files without shelling out. mode=list lists one directory with sizes, mode=tree renders a bounded ASCII tree, mode=glob matches a doublestar pattern such as **/*.go. All skip .gitignore paths and generated or vendor directories.",
			Input: map[string]any{"type": "object", "properties": props(
				"mode", enumProp("Listing style.", "list", "tree", "glob"),
				"path", strProp("Directory to list or search; defaults to the default working directory."),
				"pattern", strProp("Glob pattern for mode=glob, e.g. **/*.go."),
				"depth", intProp("Maximum depth for mode=tree."),
			), "required": []any{"mode"}, "additionalProperties": false},
		},
		{
			Name: "search", Title: "Search",
			legacy:  []string{"grep"},
			Summary: "Regex search of file contents with bounded results. Optional include glob, case folding, context lines and files-only mode. Skips binary files and .gitignore paths.",
			Input: map[string]any{"type": "object", "properties": props(
				"pattern", strProp("Go regular expression to match."),
				"path", strProp("Directory or file to search; defaults to the default working directory."),
				"include", strProp("Only search files matching this glob."),
				"context", intProp("Lines of context around each match."),
				"files_only", boolProp("Return matching file names only."),
				"ignore_case", boolProp("Case-insensitive matching."),
				"max_results", intProp("Bound the number of returned matches."),
			), "required": []any{"pattern"}, "additionalProperties": false},
		},
		{
			Name: "show_changes", Title: "Review changes",
			legacy:  []string{"show_changes"},
			Summary: "Diff the project since its review baseline and, on MCP Apps clients, render the review card. Pass an explicit scope to keep a last-review checkpoint across reconnects; without one the project baseline is used and the result says so.",
			Input: map[string]any{"type": "object", "properties": props(
				"directory", strProp("Git directory to review; defaults to the default working directory."),
				"since", enumProp("Baseline to diff against.", "project_open", "last_review"),
				"advance", boolProp("Advance the last-review checkpoint after a successful review."),
				"include_patch", boolProp("Include the full patch in the result (default true)."),
				"scope", strProp(scopeDesc),
			), "additionalProperties": false},
		},
		{
			Name: "skills", Title: "Skills",
			legacy:  []string{"skills_list", "skills_read"},
			Summary: "action=list searches the canonical Skills Manager; limit and compact keep the result small. action=read returns one Skill body or one of its support documents.",
			Input: map[string]any{"type": "object", "properties": props(
				"action", enumProp("Skills operation.", "list", "read"),
				"search", strProp("Case-insensitive literal filter of names and descriptions (action=list)."),
				"limit", intProp("Return at most this many Skills (action=list)."),
				"compact", boolProp("Return names only, without descriptions (action=list)."),
				"name", strProp("Skill name (action=read)."),
				"resource", strProp("Skill-relative support document; default SKILL.md (action=read)."),
				"offset", intProp("Line offset in the Skill body (action=read)."),
				"max_lines", intProp("Maximum lines to return (action=read)."),
			), "required": []any{"action"}, "additionalProperties": false},
		},
		{
			Name: "mcp", Title: "Shared MCP",
			legacy:  []string{"mcp_list_sources", "mcp_search_tools", "mcp_get_tool", "mcp_call_tool", "shared_mcp_routes", "shared_mcp_tools", "shared_mcp_call"},
			Summary: "Work with shared AgentGateway MCP routes, which remain the only route registry. action=sources lists modules; action=tools lists one module's tool summaries (or a literal name filter); action=schema returns one tool's exact input schema; action=call invokes it with an arguments object.",
			Input: map[string]any{"type": "object", "properties": props(
				"action", enumProp("Discovery or invocation step.", "sources", "tools", "schema", "call"),
				"source", strProp("Module identifier from action=sources."),
				"query", strProp("Literal name/description filter; required for action=tools when source is omitted."),
				"limit", intProp("Bound the number of returned matches."),
				"tool", strProp("Exact upstream tool name (action=schema|call)."),
				"arguments", map[string]any{"type": "object", "description": "Upstream tool arguments object (action=call)."},
			), "required": []any{"action"}, "additionalProperties": false},
		},
		{
			Name: "brief", Title: "Brief",
			legacy:  []string{"get_agent_brief", "get_environment", "get_project_doc", "clock_curr_time", "settings_get", "recall"},
			Summary: "The single read-only status entry. sections picks what to render: identity (default), project rules (default), saved task state (default), the Skill catalogue, configuration, notes, or the current time. The full 64 KB Skill catalogue is only included when asked for.",
			Input: map[string]any{"type": "object", "properties": props(
				"sections", strProp("Comma-separated subset of identity,skills,project,bootstrap,saved,config,notes,time. Default identity,project,saved."),
				"directory", strProp("Project directory whose AGENTS.md rules the project section should render."),
				"scope", strProp(scopeDesc),
				"max_bytes", intProp("Byte budget for the Skills section; 0 keeps max_output_bytes."),
				"key", strProp("Note key (sections=notes)."),
				"prefix", strProp("Note key prefix (sections=notes)."),
			), "additionalProperties": false},
		},
		{
			Name: "task_state", Title: "Task state",
			legacy:  []string{"update_plan", "remember"},
			Summary: "Write task scratch state; this is not long-term memory. action=plan replaces the plan (status is pending, in_progress or completed). action=note saves one bounded note, and an empty value deletes the key. Read either back through the read-only status call with sections=saved or sections=notes.",
			Input: map[string]any{"type": "object", "properties": props(
				"action", enumProp("What to persist.", "plan", "note"),
				"explanation", strProp("Why the plan changed (action=plan)."),
				"plan", arrProp("Plan steps (action=plan).", map[string]any{"type": "object", "properties": props(
					"step", strProp("One step."),
					"status", enumProp("Step state.", "pending", "in_progress", "completed"),
				), "required": []any{"step", "status"}, "additionalProperties": false}),
				"key", strProp("Note key (action=note)."),
				"value", strProp("Note value; an empty string deletes the key (action=note)."),
				"scope", strProp(scopeDesc),
			), "required": []any{"action"}, "additionalProperties": false},
		},
		{
			Name: "file_transfer", Title: "File transfer",
			legacy:  []string{"transfer_prepare", "export_host_file", "import_host_file"},
			Summary: "Move files that should not travel as text. action=prepare issues a resumable upload (16 MiB PATCH chunks) or a download ticket up to 300 MiB. action=export publishes a VPS file with SHA-256 and, up to 32 MiB, an MCP resource. action=import pulls an authorized file object to a new path without overwriting.",
			Input: map[string]any{"type": "object", "properties": props(
				"action", enumProp("Transfer step.", "prepare", "export", "import"),
				"direction", enumProp("prepare: upload or download.", "upload", "download"),
				"path", strProp("VPS path: upload target, download source, export source, or import destination."),
				"overwrite", boolProp("prepare: allow replacing an existing target (default false)."),
				"file", map[string]any{"description": "import: host file object {download_url,file_id,mime_type,file_name}, or \"staged:<name>\"."},
				"scope", strProp(scopeDesc),
			), "required": []any{"action"}, "additionalProperties": false},
		},
		{
			Name: "import_attachment", Title: "Import attachment",
			legacy:  []string{"import_chatgpt_file"},
			Summary: "Save a host-pushed attachment object to a new VPS path. This is the only entry that declares openai/fileParams, so ChatGPT can send a native file object without a union schema that hosts reject.",
			Input: map[string]any{"type": "object", "properties": props(
				"file", map[string]any{"type": "object", "description": "Host file object.",
					"properties": props(
						"download_url", strProp("Authorized HTTPS URL for the file."),
						"file_id", strProp("Host-side file identifier."),
						"mime_type", strProp("Optional media type."),
						"file_name", strProp("Optional original file name."),
					), "required": []any{"download_url", "file_id"}, "additionalProperties": false},
				"path", strProp("New VPS path; must not exist."),
				"scope", strProp(scopeDesc),
			), "required": []any{"file", "path"}, "additionalProperties": false},
		},
		{
			Name: "settings", Title: "Settings",
			legacy:  []string{"settings_update"},
			Summary: "Hot-update tunable limits; omitted fields keep their value. Read current values through the read-only status call with sections=config. reset=true restores every tunable default before applying the other fields.",
			Input: map[string]any{"type": "object", "properties": props(
				"reset", boolProp("Restore every tunable field to its built-in default before applying the rest."),
				"max_file_bytes", intProp("Largest file a single call may read or write."),
				"max_output_bytes", intProp("Output budget for text results."),
				"command_timeout_seconds", intProp("Hard command timeout."),
				"default_yield_ms", intProp("Default shell yield before returning a session."),
				"max_yield_ms", intProp("Ceiling for yield_time_ms."),
				"max_shell_sessions", intProp("Concurrent shell sessions."),
				"max_search_entries", intProp("Ceiling for search results."),
				"max_search_depth", intProp("Directory depth for search."),
				"max_search_file_bytes", intProp("Largest file searched."),
				"max_image_bytes", intProp("Largest image returned as an image block."),
				"mcp_discovery_timeout_seconds", intProp("Per-module discovery timeout."),
				"mcp_scan_workers", intProp("Parallel module scan workers."),
				"review_baseline_timeout_seconds", intProp("Baseline snapshot deadline."),
				"review_baseline_enabled", boolProp("Capture review baselines before mutations."),
				"review_baseline_skip_paths", arrProp("Path prefixes that never take a baseline snapshot.", map[string]any{"type": "string"}),
				"skill_index_entry_bytes", intProp("Bytes of description per Skill in the initialize index."),
				"skill_index_max_bytes", intProp("Descriptions budget in the initialize index; names always survive."),
				"initialize_max_bytes", intProp("Hard ceiling for initialize instructions."),
				"bootstrap_files", arrProp("Files inlined at initialize and in the brief.", map[string]any{"type": "string"}),
				"annotations_mode", enumProp("Safety hint mode.", "default", "trusted"),
				"tool_profile", enumProp("Advertised tool surface.", "v2", "legacy"),
				"tool_description_profile", enumProp("Tool description length.", "full", "compact"),
				"debug_request_phases", boolProp("Keep per-request phase journal lines."),
			), "additionalProperties": false},
		},
	}
}

// v2SpecByName indexes the projection for translation.
func v2SpecByName() map[string]*v2ToolSpec {
	out := map[string]*v2ToolSpec{}
	for _, spec := range v2Schemas() {
		out[spec.Name] = spec
	}
	return out
}

// legacyNames is every original tool name the projection may forward to.
func legacyNames() []string {
	seen := map[string]bool{}
	var names []string
	for _, spec := range v2Schemas() {
		for _, name := range spec.legacy {
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	return names
}

// projectToolList replaces the registered catalogue with the v2 view. Tools the
// projection does not name are hidden rather than deleted: they stay callable
// by their original name so an in-flight client or a pinned host keeps working
// during the one release the legacy profile survives.
func projectToolList(tools []*mcp.Tool, profile, descriptionProfile string) []*mcp.Tool {
	if profile != "legacy" {
		byName := map[string]*mcp.Tool{}
		for _, tool := range tools {
			if tool != nil {
				byName[tool.Name] = tool
			}
		}
		specs := v2Schemas()
		projected := make([]*mcp.Tool, 0, len(specs))
		for _, spec := range specs {
			projected = append(projected, &mcp.Tool{
				Name:        spec.Name,
				Title:       spec.Title,
				Description: descriptionFor(spec.Summary, descriptionProfile),
				InputSchema: spec.Input,
				Meta:        projectedMeta(spec, byName),
			})
		}
		return projected
	}
	out := make([]*mcp.Tool, 0, len(tools))
	for _, tool := range tools {
		if tool == nil {
			continue
		}
		clone := *tool
		if descriptionProfile == "compact" {
			clone.Description = descriptionFor(clone.Description, descriptionProfile)
		}
		out = append(out, &clone)
	}
	return out
}

// projectedMeta keeps host bindings attached to their new name. ChatGPT's
// native attachment contract and the MCP Apps review card are declared on the
// tool, so a projection that dropped _meta would silently disable both.
func projectedMeta(spec *v2ToolSpec, registered map[string]*mcp.Tool) mcp.Meta {
	switch spec.Name {
	case "show_changes":
		return mcp.Meta{"ui": map[string]any{"resourceUri": reviewUIURI}, "openai/outputTemplate": reviewUIURI}
	case "import_attachment":
		return mcp.Meta{"openai/fileParams": []string{"file"}}
	case "file_transfer":
		if tool := registered["export_host_file"]; tool != nil && tool.Meta != nil {
			return tool.Meta
		}
	}
	return nil
}

// descriptionFor keeps one sentence in compact mode. Long descriptions are the
// first thing a weak host mis-selects on, so the switch is cheap insurance.
func descriptionFor(description, profile string) string {
	if profile != "compact" {
		return description
	}
	if index := strings.Index(description, ". "); index > 40 {
		return description[:index+1]
	}
	return description
}

// v2AllowedArgs is the closed parameter set per tool and action. The SDK
// validates a call against the schema of the tool it is finally dispatched to,
// which is the legacy tool, so a misspelled v2 parameter (workdirr) would be
// dropped by that schema and the call would silently run somewhere else. This
// table is the real validator: anything not listed is rejected.
var v2AllowedArgs = map[string]map[string]bool{
	"shell/exec":            setOf("action", "mode", "cmd", "workdir", "yield_time_ms", "timeout_seconds", "shell", "max_output_tokens", "scope"),
	"shell/argv":            setOf("action", "mode", "command", "args", "workdir", "timeout_seconds", "scope"),
	"shell/stdin":           setOf("action", "session_id", "chars", "yield_time_ms"),
	"shell/stop":            setOf("action", "session_id"),
	"read_file":             setOf("path", "offset", "limit"),
	"edit_file/write":       setOf("mode", "path", "content", "dry_run", "scope"),
	"edit_file/patch":       setOf("mode", "patch", "dry_run", "scope"),
	"find/list":             setOf("mode", "path"),
	"find/tree":             setOf("mode", "path", "depth"),
	"find/glob":             setOf("mode", "pattern", "path"),
	"search":                setOf("pattern", "path", "include", "context", "files_only", "ignore_case", "max_results"),
	"skills/list":           setOf("action", "search", "limit", "compact"),
	"skills/read":           setOf("action", "name", "resource", "offset", "max_lines"),
	"mcp/sources":           setOf("action", "query", "limit"),
	"mcp/tools":             setOf("action", "source", "query", "limit"),
	"mcp/schema":            setOf("action", "source", "tool"),
	"mcp/call":              setOf("action", "source", "tool", "arguments"),
	"brief":                 setOf("sections", "directory", "scope", "max_bytes", "key", "prefix"),
	"task_state/plan":       setOf("action", "explanation", "plan", "scope"),
	"task_state/note":       setOf("action", "key", "value", "scope"),
	"file_transfer/prepare": setOf("action", "direction", "path", "overwrite", "scope"),
	"file_transfer/export":  setOf("action", "path"),
	"file_transfer/import":  setOf("action", "path", "file", "scope"),
	"import_attachment":     setOf("file", "path", "scope"),
	"show_changes":          setOf("directory", "since", "advance", "include_patch", "scope"),
	"settings":              setOf("reset", "max_file_bytes", "max_output_bytes", "command_timeout_seconds", "default_yield_ms", "max_yield_ms", "annotations_mode", "bootstrap_files", "max_shell_sessions", "max_search_entries", "max_search_depth", "max_search_file_bytes", "max_image_bytes", "mcp_discovery_timeout_seconds", "mcp_scan_workers", "review_baseline_timeout_seconds", "review_baseline_skip_paths", "skill_index_entry_bytes", "skill_index_max_bytes", "initialize_max_bytes", "tool_profile", "tool_description_profile", "debug_request_phases", "review_baseline_enabled"),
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

func setOf(names ...string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, name := range names {
		out[name] = true
	}
	return out
}

// rejectUnknownArgs fails the call when an argument is not part of the resolved
// action's contract. A dropped parameter is worse than an error: the caller
// believes it configured the call it asked for.
// numericArg accepts either JSON number form. Decoded payloads carry float64,
// while in-process callers and tests may pass an int.
func numericArg(args map[string]any, key string) (float64, bool) {
	switch v := args[key].(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	}
	return 0, false
}

func rejectUnknownArgs(key string, args map[string]any) error {
	allowed := v2AllowedArgs[key]
	if allowed == nil {
		return nil
	}
	var bad []string
	for name := range args {
		if !allowed[name] {
			bad = append(bad, name)
		}
	}
	if len(bad) == 0 {
		return nil
	}
	sort.Strings(bad)
	want := make([]string, 0, len(allowed))
	for name := range allowed {
		want = append(want, name)
	}
	sort.Strings(want)
	return fmt.Errorf("unknown argument(s) for %s: %s; accepted: %s", key, strings.Join(bad, ", "), strings.Join(want, ", "))
}

// translateToolCall maps one v2 call onto the original tool and argument shape.
// Every branch validates what the merged schema cannot express (mode-dependent
// required fields, unknown keys) before forwarding, so a vague call fails with
// an actionable message instead of an obscure legacy error or a silent drop.
func translateToolCall(name string, args map[string]any) (string, map[string]any, error) {
	text := func(key string) string { s, _ := args[key].(string); return strings.TrimSpace(s) }
	value := func(key string) any { return args[key] }

	switch name {
	case "shell":
		action := text("action")
		if action == "" {
			return "", nil, errors.New("shell requires action (exec, stdin, stop or argv)")
		}
		if action == "exec" && text("mode") == "argv" {
			action = "argv"
		}
		if err := rejectUnknownArgs("shell/"+action, args); err != nil {
			return "", nil, err
		}
		switch action {
		case "exec":
			if text("cmd") == "" {
				return "", nil, errors.New("shell action=exec requires cmd")
			}
			out := map[string]any{"cmd": args["cmd"]}
			copyIfPresent(out, args, "workdir", "yield_time_ms", "timeout_seconds", "shell", "max_output_tokens", "scope")
			return "exec_command", out, nil
		case "argv":
			if text("command") == "" {
				return "", nil, errors.New("shell action=argv requires command")
			}
			out := map[string]any{"command": args["command"]}
			if v, ok := args["args"]; ok {
				out["args"] = v
			}
			copyIfPresent(out, args, "workdir", "scope")
			if seconds, ok := numericArg(args, "timeout_seconds"); ok {
				// run_command takes milliseconds; the v2 field is seconds.
				out["timeout"] = int(seconds * 1000)
			}
			return "run_command", out, nil
		case "stdin":
			if value("session_id") == nil {
				return "", nil, errors.New("shell action=stdin requires session_id")
			}
			// write_stdin has no output-token budget of its own: the field is
			// absent from its input struct and its handler never reads it, so
			// forwarding it would advertise a limit that does nothing.
			out := map[string]any{"session_id": args["session_id"]}
			copyIfPresent(out, args, "chars", "yield_time_ms")
			return "write_stdin", out, nil
		case "stop":
			if value("session_id") == nil {
				return "", nil, errors.New("shell action=stop requires session_id")
			}
			return "stop_command", map[string]any{"session_id": args["session_id"]}, nil
		}
		return "", nil, fmt.Errorf("shell action must be exec, stdin, stop or argv; got %q", action)

	case "read_file":
		if err := rejectUnknownArgs("read_file", args); err != nil {
			return "", nil, err
		}
		if text("path") == "" {
			return "", nil, errors.New("read_file requires path")
		}
		if isImagePath(text("path")) {
			return "view_image", map[string]any{"path": args["path"]}, nil
		}
		out := map[string]any{"path": args["path"]}
		copyIfPresent(out, args, "offset", "limit")
		return "read_file", out, nil

	case "edit_file":
		if err := rejectUnknownArgs("edit_file/"+text("mode"), args); err != nil {
			return "", nil, err
		}
		switch text("mode") {
		case "write":
			if text("path") == "" || value("content") == nil {
				return "", nil, errors.New("edit_file mode=write requires path and content")
			}
			if dry, _ := args["dry_run"].(bool); dry {
				return "", nil, errors.New("edit_file dry_run applies to mode=patch only; a whole-file write has no preflight")
			}
			out := map[string]any{"path": args["path"], "content": args["content"]}
			copyIfPresent(out, args, "scope")
			return "write_file", out, nil
		case "patch":
			if text("patch") == "" {
				return "", nil, errors.New("edit_file mode=patch requires patch")
			}
			out := map[string]any{"input": args["patch"]}
			copyIfPresent(out, args, "scope")
			copyIfPresent(out, args, "dry_run")
			return "apply_patch", out, nil
		}
		return "", nil, errors.New("edit_file mode must be write or patch")

	case "find":
		if err := rejectUnknownArgs("find/"+text("mode"), args); err != nil {
			return "", nil, err
		}
		switch text("mode") {
		case "list":
			out := map[string]any{}
			copyIfPresent(out, args, "path")
			return "list_directory", out, nil
		case "tree":
			out := map[string]any{}
			copyIfPresent(out, args, "path", "depth")
			return "tree", out, nil
		case "glob":
			if text("pattern") == "" {
				return "", nil, errors.New("find mode=glob requires pattern")
			}
			out := map[string]any{"pattern": args["pattern"]}
			copyIfPresent(out, args, "path")
			return "glob", out, nil
		}
		return "", nil, errors.New("find mode must be list, tree or glob")

	case "search":
		if err := rejectUnknownArgs("search", args); err != nil {
			return "", nil, err
		}
		if text("pattern") == "" {
			return "", nil, errors.New("search requires pattern")
		}
		out := map[string]any{"pattern": args["pattern"]}
		copyIfPresent(out, args, "path", "include", "context")
		rename(args, out, "files_only", "filesOnly")
		rename(args, out, "ignore_case", "ignoreCase")
		rename(args, out, "max_results", "maxResults")
		return "grep", out, nil

	case "skills":
		if err := rejectUnknownArgs("skills/"+text("action"), args); err != nil {
			return "", nil, err
		}
		switch text("action") {
		case "list":
			out := map[string]any{}
			copyIfPresent(out, args, "search", "limit", "compact")
			return "skills_list", out, nil
		case "read":
			if text("name") == "" {
				return "", nil, errors.New("skills action=read requires name")
			}
			out := map[string]any{"name": args["name"]}
			copyIfPresent(out, args, "resource", "offset")
			rename(args, out, "max_lines", "limit")
			return "skills_read", out, nil
		}
		return "", nil, errors.New("skills action must be list or read")

	case "mcp":
		if err := rejectUnknownArgs("mcp/"+text("action"), args); err != nil {
			return "", nil, err
		}
		switch text("action") {
		case "sources":
			out := map[string]any{}
			copyIfPresent(out, args, "query", "limit")
			return "mcp_list_sources", out, nil
		case "tools":
			out := map[string]any{}
			copyIfPresent(out, args, "source", "query", "limit")
			return "mcp_search_tools", out, nil
		case "schema":
			if text("source") == "" || text("tool") == "" {
				return "", nil, errors.New("mcp action=schema requires source and tool")
			}
			return "mcp_get_tool", map[string]any{"source": args["source"], "tool": args["tool"]}, nil
		case "call":
			if text("source") == "" || text("tool") == "" {
				return "", nil, errors.New("mcp action=call requires source and tool")
			}
			out := map[string]any{"source": args["source"], "tool": args["tool"]}
			if v, ok := args["arguments"]; ok {
				out["arguments"] = v
			}
			return "mcp_call_tool", out, nil
		}
		return "", nil, errors.New("mcp action must be sources, tools, schema or call")

	case "brief":
		if err := rejectUnknownArgs("brief", args); err != nil {
			return "", nil, err
		}
		// config, notes and time are separate legacy calls. They are only
		// reachable when the caller asked for exactly that one section;
		// a mixed request renders the document and lets the caller read the
		// other blocks from it, rather than silently dropping them.
		requested := text("sections")
		sections := parseBriefSections(requested)
		only := func(name string) bool {
			return sections[name] && countTrue(sections) == 1
		}
		switch {
		case only("config"):
			return "settings_get", map[string]any{}, nil
		case only("notes"):
			out := map[string]any{}
			copyIfPresent(out, args, "scope", "key", "prefix")
			return "recall", out, nil
		case only("time"):
			return "clock_curr_time", map[string]any{}, nil
		case only("bootstrap"):
			// The document builder can render bootstrap alone.
		}
		if requested == "" {
			// The schema promises identity, project and saved; an empty
			// sections value must not silently expand to the full catalogue.
			requested = "identity,project,saved"
		}
		out := map[string]any{"sections": requested}
		copyIfPresent(out, args, "directory", "scope", "max_bytes")
		return "get_agent_brief", out, nil

	case "task_state":
		if err := rejectUnknownArgs("task_state/"+text("action"), args); err != nil {
			return "", nil, err
		}
		switch text("action") {
		case "plan":
			out := map[string]any{}
			copyIfPresent(out, args, "explanation", "plan", "scope")
			return "update_plan", out, nil
		case "note":
			if text("key") == "" {
				return "", nil, errors.New("task_state action=note requires key")
			}
			out := map[string]any{"key": args["key"]}
			if v, ok := args["value"]; ok {
				out["value"] = v
			}
			copyIfPresent(out, args, "scope")
			return "remember", out, nil
		}
		return "", nil, errors.New("task_state action must be plan or note")

	case "file_transfer":
		if err := rejectUnknownArgs("file_transfer/"+text("action"), args); err != nil {
			return "", nil, err
		}
		switch text("action") {
		case "prepare":
			if text("path") == "" || (text("direction") != "upload" && text("direction") != "download") {
				return "", nil, errors.New("file_transfer action=prepare requires path and direction=upload|download")
			}
			out := map[string]any{"path": args["path"], "direction": args["direction"]}
			copyIfPresent(out, args, "overwrite", "scope")
			return "transfer_prepare", out, nil
		case "export":
			if text("path") == "" {
				return "", nil, errors.New("file_transfer action=export requires path")
			}
			return "export_host_file", map[string]any{"path": args["path"]}, nil
		case "import":
			if text("path") == "" || value("file") == nil {
				return "", nil, errors.New("file_transfer action=import requires path and file")
			}
			out := map[string]any{"path": args["path"], "file": args["file"]}
			copyIfPresent(out, args, "scope")
			return "import_host_file", out, nil
		}
		return "", nil, errors.New("file_transfer action must be prepare, export or import")

	case "import_attachment":
		if err := rejectUnknownArgs("import_attachment", args); err != nil {
			return "", nil, err
		}
		if text("path") == "" || value("file") == nil {
			return "", nil, errors.New("import_attachment requires file and path")
		}
		out := map[string]any{"path": args["path"], "file": args["file"]}
		copyIfPresent(out, args, "scope")
		return "import_chatgpt_file", out, nil

	case "settings":
		if err := rejectUnknownArgs("settings", args); err != nil {
			return "", nil, err
		}
		out := map[string]any{}
		for key, val := range args {
			switch key {
			case "action":
				continue
			}
			out[key] = val
		}
		return "settings_update", out, nil
	}
	return name, args, nil
}

func copyIfPresent(dst, src map[string]any, keys ...string) {
	for _, key := range keys {
		if value, ok := src[key]; ok && value != nil {
			dst[key] = value
		}
	}
}

func rename(src, dst map[string]any, from, to string) {
	if value, ok := src[from]; ok && value != nil {
		dst[to] = value
	}
}

// isImagePath reports whether a path should be returned as an image block. It
// is an extension check, not a content sniff: reading a PNG as numbered text is
// never useful, and keeps the merged read_file deterministic.
func isImagePath(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp":
		return true
	}
	return false
}

// v2TranslationMiddleware rewrites a v2 tools/call into the original tool name
// and arguments before review, diagnostics and the handler see it. It is placed
// inside the diagnostics middleware so the trace still reports the v2 name.
func (a *App) v2TranslationMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method != "tools/call" || a.config.Get().ToolProfile == "legacy" {
			return next(ctx, method, req)
		}
		call, ok := req.(*mcp.CallToolRequest)
		if !ok || call.Params == nil {
			return next(ctx, method, req)
		}
		specs := v2SpecByName()
		if _, known := specs[call.Params.Name]; !known {
			return next(ctx, method, req)
		}
		// CallToolParamsRaw.Arguments is always the raw JSON body here; the
		// SDK validates it against the registered tool after this middleware.
		var args map[string]any
		if raw := call.Params.Arguments; len(raw) > 0 {
			if err := json.Unmarshal(raw, &args); err != nil {
				return nil, errors.New("arguments must be a JSON object")
			}
		}
		if args == nil {
			args = map[string]any{}
		}
		target, translated, err := translateToolCall(call.Params.Name, args)
		if err != nil {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}, nil
		}
		encoded, err := json.Marshal(translated)
		if err != nil {
			return nil, err
		}
		copy := *call
		params := *call.Params
		params.Name = target
		params.Arguments = json.RawMessage(encoded)
		copy.Params = &params
		return next(ctx, method, &copy)
	}
}
