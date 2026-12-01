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

// This file owns the advertised contract of the thirteen tools. The handlers
// already return typed output; what a remote host sees is a stable text
// contract: one `content` string that mirrors the structured `output`.
//
// The middleware is a tools/list adapter, not a second registry. It runs after
// the SDK has registered the tools, so it can reshape only what is advertised
// and never what is dispatched.

// toolContractsMiddleware adapts the live configuration: annotations_mode is
// read on every tools/list call, so a settings hot change takes effect on
// already-connected clients without a restart and without a second
// registration path.
func (a *App) toolContractsMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	modeOf := func() string {
		if a != nil && a.config != nil {
			return a.config.Get().AnnotationsMode
		}
		return ""
	}
	return toolContractsMiddlewareForMode(modeOf, next)
}

// toolContractsMiddleware is the package-level entry used by tests that wrap a
// bare SDK server; the App method adds the live annotations_mode lookup.
func toolContractsMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return toolContractsMiddlewareForMode(func() string { return "default" }, next)
}

// toolContractsMiddlewareForMode keeps one implementation behind both entry
// points; modeOf is evaluated per request so dynamic settings are honored.
func toolContractsMiddlewareForMode(modeOf func() string, next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		result, err := next(ctx, method, req)
		if err != nil {
			return result, err
		}
		switch method {
		case "tools/list":
			if listed, ok := result.(*mcp.ListToolsResult); ok && listed != nil {
				tools := make([]*mcp.Tool, len(listed.Tools))
				for i, tool := range listed.Tools {
					clone := *tool
					switch clone.Name {
					case "shell":
						clone.OutputSchema = shellContractSchema()
					case "read_file":
						clone.OutputSchema = textContractSchema(clone.OutputSchema)
					case "brief", "settings":
						// brief fans out to four renderers and settings to the
						// config store; they share no one output shape, so a
						// single required-field schema would fail a strict host
						// on a valid call.
						clone.OutputSchema = nil
					}
					if annotations := annotationsForMode(clone.Name, v2ToolAnnotations(clone.Name), modeOf()); annotations != nil {
						if clone.Annotations != nil {
							annotations.Title = clone.Annotations.Title
						}
						clone.Annotations = annotations
					}
					tools[i] = &clone
				}
				copyResult := *listed
				copyResult.Tools = tools
				return &copyResult, nil
			}
		case "tools/call":
			call, ok := req.(*mcp.CallToolRequest)
			res, resultOK := result.(*mcp.CallToolResult)
			if !ok || call == nil || call.Params == nil || !resultOK || res == nil {
				break
			}
			name := call.Params.Name
			if v2ToolAnnotations(name) == nil {
				break
			}
			obj, ok := contractObject(res.StructuredContent)
			if !ok { // SDK validation/execution errors have no structured output.
				break
			}
			text, ok := obj["output"].(string)
			if !ok {
				break
			}
			if _, hasChunk := obj["chunk_id"].(string); !hasChunk && (name == "shell") {
				// A shell call that yields a session has no chunk identity of
				// its own; one is minted so a host can correlate the reply
				// with the session handle it will poll.
				obj["chunk_id"] = fmt.Sprintf("chunk-%d", toolChunkCounter.Add(1))
			}
			obj["content"] = text
			copyResult := *res
			copyResult.StructuredContent = obj
			if len(res.Content) == 1 {
				if original, ok := res.Content[0].(*mcp.TextContent); ok {
					block := *original
					block.Text = text
					copyResult.Content = []mcp.Content{&block}
				}
			} else if len(res.Content) == 0 {
				copyResult.Content = []mcp.Content{&mcp.TextContent{Text: text}}
			}
			return &copyResult, nil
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

// restoreErrorOutput puts the typed output back on a result the SDK stripped.
//
// go-sdk v1.9.0 stops marshalling a handler's Out value whenever the result
// carries IsError (upstream PR #1397: on error, Out is not a tool result and
// its zero value may not satisfy the output schema). That rule is right for a
// handler that returns an error, but AMG sets IsError on a *completed* failure:
// a non-zero exit still has an exit code, a session handle and a chunk id, and
// the failing command's output is the only thing the host can act on. With the
// strip in place a failed `shell` reached the host as `{isError:true,
// content:[]}` — no output, no exit code, no receipt — and v2.0.2 has to keep
// the CodexFree-v1.9.1 observable contract.
//
// No MCPGODEBUG flag reverts #1397, and the strip happens after middleware
// returns, so it cannot be undone downstream: the value is re-attached here.
// Out has already been validated against the advertised schema by the SDK, so
// re-attaching it cannot introduce a schema-invalid payload.
func restoreErrorOutput(result *mcp.CallToolResult, out any) *mcp.CallToolResult {
	if result == nil || !result.IsError || out == nil {
		return result
	}
	obj, ok := contractObject(out)
	if !ok {
		return result
	}
	copyResult := *result
	copyResult.StructuredContent = obj
	if copyResult.Content == nil {
		// Same fallback the SDK applies to a successful structured result: a
		// serialized-JSON text block so a text-only host still sees the receipt.
		if encoded, err := json.Marshal(obj); err == nil {
			copyResult.Content = []mcp.Content{&mcp.TextContent{Text: string(encoded)}}
		}
	}
	return &copyResult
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

// v2ToolAnnotations is the safety contract of the surface. Every entry is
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
