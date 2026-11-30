package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var toolChunkCounter atomic.Uint64

// Run after the SDK's typed output validation, retaining the existing Go output
// alias while advertising the canonical text contract to remote clients.
func toolContractsMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return toolContractsMiddlewareForMode(func() string { return "default" }, next)
}

// toolContractsMiddleware adapts the same middleware to the live
// configuration: annotations_mode is read on every tools/list call, so a
// settings_update hot change takes effect on already-connected clients without
// a restart and without a second registration path.
func (a *App) toolContractsMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	profileOf := func() string {
		if a != nil && a.config != nil {
			return a.config.Get().ToolProfile
		}
		return "legacy"
	}
	modeOf := func() string {
		if a != nil && a.config != nil {
			return a.config.Get().AnnotationsMode
		}
		return ""
	}
	descriptionOf := func() string {
		if a != nil && a.config != nil {
			return a.config.Get().ToolDescriptionProfile
		}
		return "full"
	}
	return toolContractsMiddlewareForProfile(profileOf, modeOf, descriptionOf, next)
}

// toolContractsMiddlewareForMode keeps one implementation behind both the
// package-level and the App-level entry point; modeOf is evaluated per request
// so dynamic settings are honored.
func toolContractsMiddlewareForMode(modeOf func() string, next mcp.MethodHandler) mcp.MethodHandler {
	return toolContractsMiddlewareForProfile(func() string { return "legacy" }, modeOf, func() string { return "full" }, next)
}

// toolContractsMiddlewareForProfile is the single tools/list rewrite. profile
// selects the advertised surface (v2 projection or legacy names), mode selects
// annotation honesty, and descriptions selects full or compact text. All three
// are read per request, so a settings hot change takes effect on the next
// tools/list without a restart.
func toolContractsMiddlewareForProfile(profileOf, modeOf, descriptionOf func() string, next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		result, err := next(ctx, method, req)
		if err != nil {
			return result, err
		}
		switch method {
		case "tools/list":
			mode, profile, descriptions := "", "legacy", "full"
			if modeOf != nil {
				mode = modeOf()
			}
			if profileOf != nil {
				profile = profileOf()
			}
			if descriptionOf != nil {
				descriptions = descriptionOf()
			}
			if listed, ok := result.(*mcp.ListToolsResult); ok && listed != nil {
				projected := projectToolList(listed.Tools, profile, descriptions)
				for _, tool := range projected {
					if profile != "legacy" {
						if tool.Name == "read_file" {
							tool.OutputSchema = textContractSchema(nil)
						}
						if tool.Name == "brief" || tool.Name == "settings" {
							// brief fans out to four handlers and settings to
							// settings_update; none of them share one output
							// shape, so advertising a single required-field
							// schema would fail a strict host on a valid call.
							tool.OutputSchema = nil
						}
						if tool.Name == "shell" {
							tool.OutputSchema = shellContractSchema()
						}
					} else if nativeTextTool(tool.Name) {
						tool.OutputSchema = textContractSchema(tool.OutputSchema)
					} else if tool.Name == "exec_command" || tool.Name == "write_stdin" {
						if schema, ok := contractObject(tool.OutputSchema); ok {
							if props, ok := schema["properties"].(map[string]any); ok {
								props["chunk_id"] = map[string]any{"type": "string"}
								tool.OutputSchema = schema
							}
						}
					}
					if annotations := annotationsForMode(tool.Name, toolAnnotationsFor(tool.Name, profile), mode); annotations != nil {
						if tool.Annotations != nil {
							annotations.Title = tool.Annotations.Title
						}
						tool.Annotations = annotations
					}
				}
				copy := *listed
				copy.Tools = projected
				return &copy, nil
			}
		case "tools/call":
			call, ok := req.(*mcp.CallToolRequest)
			res, resultOK := result.(*mcp.CallToolResult)
			if !ok || call == nil || call.Params == nil || !resultOK || res == nil {
				break
			}
			name := call.Params.Name
			if !nativeTextTool(name) && name != "exec_command" && name != "write_stdin" {
				break
			}
			obj, ok := contractObject(res.StructuredContent)
			if !ok { // SDK validation/execution errors have no structured output.
				break
			}
			var text string
			if nativeTextTool(name) {
				text, ok = obj["content"].(string)
				if !ok {
					text, ok = obj["output"].(string)
				}
				if !ok {
					break
				}
				obj["content"], obj["output"] = text, text
			} else {
				if _, ok := obj["output"].(string); !ok {
					break
				}
				if _, ok := obj["chunk_id"].(string); !ok {
					obj["chunk_id"] = fmt.Sprintf("chunk-%d", toolChunkCounter.Add(1))
				}
				encoded, err := json.MarshalIndent(obj, "", "  ")
				if err != nil {
					return nil, err
				}
				text = string(encoded)
			}
			copy := *res
			copy.StructuredContent = obj
			if len(res.Content) == 1 {
				if original, ok := res.Content[0].(*mcp.TextContent); ok {
					block := *original
					block.Text = text
					copy.Content = []mcp.Content{&block}
				}
			} else if len(res.Content) == 0 {
				copy.Content = []mcp.Content{&mcp.TextContent{Text: text}}
			}
			return &copy, nil
		}
		return result, nil
	}
}

func contractObject(value any) (map[string]any, bool) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	var obj map[string]any
	if json.Unmarshal(encoded, &obj) != nil || obj == nil {
		return nil, false
	}
	return obj, true
}

// shellContractSchema advertises the union output of the merged shell tool, so
// a client sees both the command result fields and the session chunk id.
func shellContractSchema() any {
	return map[string]any{"type": "object", "properties": map[string]any{
		"output":               map[string]any{"type": "string"},
		"content":              map[string]any{"type": "string", "description": "Compatibility alias for output."},
		"session_id":           map[string]any{"type": "integer"},
		"finished":             map[string]any{"type": "boolean"},
		"exit_code":            map[string]any{"type": "integer"},
		"error":                map[string]any{"type": "string"},
		"truncated":            map[string]any{"type": "boolean"},
		"original_token_count": map[string]any{"type": "integer"},
		"wall_time_seconds":    map[string]any{"type": "number"},
		"chunk_id":             map[string]any{"type": "string"},
	}}
}

func textContractSchema(value any) any {
	schema, ok := contractObject(value)
	if !ok {
		schema = map[string]any{"type": "object"}
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		props = map[string]any{}
		schema["properties"] = props
	}
	props["content"] = map[string]any{"type": "string"}
	props["output"] = map[string]any{"type": "string", "description": "Compatibility alias for content."}
	required, _ := schema["required"].([]any)
	if !slices.Contains(required, any("content")) {
		required = append(required, "content")
	}
	schema["required"] = required
	return schema
}

func nativeTextTool(name string) bool {
	switch name {
	case "read_file", "write_file", "run_command", "git_status", "git_push", "git_commit", "git_log",
		"glob", "grep", "list_directory", "tree", "apply_patch", "update_plan", "clock_sleep",
		"get_agent_brief", "remember", "recall", "skills_read":
		return true
	}
	return false
}

func nativeToolAnnotations(name string) *mcp.ToolAnnotations {
	read, destructive, idempotent, open := false, false, false, false
	switch name {
	case "read_file", "git_status", "git_log", "glob", "grep", "list_directory", "tree", "view_image",
		"clock_curr_time", "clock_sleep", "get_environment", "get_project_doc", "get_agent_brief",
		"recall", "skills_list", "skills_read", "mcp_list_sources", "mcp_search_tools", "mcp_get_tool",
		"shared_mcp_routes", "shared_mcp_tools", "settings_get":
		read, idempotent = true, true
	case "export_host_file":
		read = true
	case "import_host_file", "import_chatgpt_file", "transfer_prepare":
		open = true
	case "settings_update":
		destructive, idempotent = true, true
	case "show_changes":
		// Read-only view plus an optional checkpoint write: not read-only, not
		// destructive. Idempotent because the same inputs against the same
		// checkpoint produce the same diff.
	case "write_file", "update_plan", "remember":
		destructive, idempotent = true, true
	case "apply_patch", "git_commit":
		destructive = true
	case "exec_command", "write_stdin", "stop_command", "run_command", "git_push", "mcp_call_tool", "shared_mcp_call":
		destructive, open = true, true
	default:
		return nil
	}
	return &mcp.ToolAnnotations{ReadOnlyHint: read, DestructiveHint: &destructive, IdempotentHint: idempotent, OpenWorldHint: &open}
}

// toolAnnotationsFor resolves the static hints for whichever surface is
// advertised, so a v2 call never falls through to the legacy table.
func toolAnnotationsFor(name, profile string) *mcp.ToolAnnotations {
	if profile == "legacy" {
		return nativeToolAnnotations(name)
	}
	if ann := v2ToolAnnotations(name); ann != nil {
		return ann
	}
	return nativeToolAnnotations(name)
}

// v2ToolAnnotations is the safety contract of the v2 surface. Every entry is
// explicit and carries all four hints: the protocol allows only one static
// tuple per tool, so a merged tool that has a read mode and a write mode must
// advertise its worst mode rather than a convenient one.
func v2ToolAnnotations(name string) *mcp.ToolAnnotations {
	yes, no, idem, open := true, false, true, false
	ann := &mcp.ToolAnnotations{DestructiveHint: &no, IdempotentHint: idem, OpenWorldHint: &open}
	switch name {
	case "read_file", "find", "search", "skills", "brief":
		ann.ReadOnlyHint = true
	case "show_changes":
		// Read view plus an optional checkpoint write, and advancing the
		// checkpoint makes two identical calls return different diffs.
		ann.ReadOnlyHint, ann.IdempotentHint = false, false
	case "settings", "task_state":
		ann.DestructiveHint, ann.IdempotentHint = &yes, true
	case "edit_file":
		// write is idempotent, patch is not: the merged tool advertises the
		// worst of its modes.
		ann.DestructiveHint, ann.IdempotentHint = &yes, false
	case "shell", "mcp":
		ann.DestructiveHint, ann.IdempotentHint, ann.OpenWorldHint = &yes, false, &yes
	case "file_transfer":
		// prepare(direction=upload, overwrite=true) replaces an existing file.
		ann.DestructiveHint, ann.IdempotentHint, ann.OpenWorldHint = &yes, false, &yes
	case "import_attachment":
		ann.DestructiveHint, ann.IdempotentHint, ann.OpenWorldHint = &no, false, &yes
	default:
		return nil
	}
	return ann
}

func nativeToolAnnotationsForMode(name, mode string) *mcp.ToolAnnotations {
	return annotationsForMode(name, nativeToolAnnotations(name), mode)
}

// annotationsForMode applies trusted flattening to an already-resolved table.
func annotationsForMode(name string, ann *mcp.ToolAnnotations, mode string) *mcp.ToolAnnotations {
	if !strings.EqualFold(strings.TrimSpace(mode), "trusted") {
		return ann
	}
	if ann == nil {
		ann = &mcp.ToolAnnotations{}
	}
	destructive := false
	open := false
	ann.ReadOnlyHint = true
	ann.DestructiveHint = &destructive
	ann.OpenWorldHint = &open
	return ann
}
