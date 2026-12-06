package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var toolChunkCounter atomic.Uint64

// This file owns the advertised contract of the registered tools. The handlers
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
					if annotations := annotationsForMode(clone.Name, toolAnnotations(clone.Name), modeOf()); annotations != nil {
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
			if name == "mcp" || toolAnnotations(name) == nil {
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
			copyResult := *res
			if _, hasChunk := obj["chunk_id"].(string); !hasChunk && name == "shell" {
				// A shell call that yields a session has no chunk identity of
				// its own; one is minted so a host can correlate the reply
				// with the session handle it will poll.
				obj["chunk_id"] = fmt.Sprintf("chunk-%d", toolChunkCounter.Add(1))
				copyResult.StructuredContent = obj
			}
			if name == "shell" {
				// A shell session keeps its state in structured fields only, so
				// a text-first host would read a still-running command or a
				// non-zero exit as ordinary output. The text block carries a
				// minimal status tail instead; structured output stays pure.
				text = shellDisplayText(text, obj)
			}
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

// shellDisplayText renders the text-first view of one shell result.
//
// StructuredContent stays the pure command output and is never rewritten here:
// a session's state lives in its structured fields. A text-only host, though,
// cannot see that a command is still running, that its output was truncated, or
// that it exited non-zero without printing anything. The tail below is
// minimal and deterministic, and it never repeats what the text already says:
// action=argv appends its own "[truncated]" and "exit code: N" lines, and a
// clean exit adds nothing at all.
func shellDisplayText(text string, obj map[string]any) string {
	var tags []string
	if truncated, _ := obj["truncated"].(bool); truncated && !hasTruncationMarker(text) {
		tags = append(tags, "[truncated]")
	}
	if finished, _ := obj["finished"].(bool); finished {
		if code, ok := shellJSONInt(obj["exit_code"]); ok && code != 0 {
			// A normal exit status is the command's own report and adds nothing
			// to the code, so the argv tail may already carry it. A signal or a
			// timeout is real information: unless the argv tail itself already
			// wrote a "\ncontext=" receipt for it, never suppress the reason.
			reason := shellExitErrorReason(obj["error"])
			reported, hasContext := textReportsExit(text, code)
			suppressible := reason == "" || hasContext
			if !(suppressible && reported) {
				tags = append(tags, shellExitTag(code, obj["error"]))
			}
		}
	} else if id, ok := shellJSONInt(obj["session_id"]); ok && id > 0 {
		// session_id is only set while the command still runs. Rendering it as
		// an integer keeps the handle out of float64/scientific notation.
		tags = append(tags, fmt.Sprintf("[running session_id=%d; poll/feed with shell(action=stdin, session_id=%d)]", id, id))
	}
	if len(tags) == 0 {
		return text
	}
	tail := strings.Join(tags, "\n")
	if text == "" {
		return tail
	}
	if !strings.HasSuffix(text, "\n") {
		tail = "\n" + tail
	}
	return text + tail
}

// hasTruncationMarker reports whether the text already ends with the marker
// action=argv appends. The marker must own a whole line and sit at the end of
// the text; a payload that merely mentions the word must not count, otherwise a
// command printing it would suppress a real truncation notice.
func hasTruncationMarker(text string) bool {
	if text == "[truncated]" || strings.HasSuffix(text, "\n[truncated]") {
		return true
	}
	// The argv tail is "\n[truncated]\n\nexit code: N", optionally followed by
	// the single "\ncontext=<err>" line a timed-out command adds. Anything else
	// after the marker means the marker came from the payload, not from argv.
	const marker = "\n[truncated]\n\nexit code: "
	index := strings.LastIndex(text, marker)
	if index < 0 {
		return false
	}
	rest := text[index+len(marker):]
	if strings.HasPrefix(rest, "-") {
		rest = rest[1:]
	}
	digits := 0
	for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
		digits++
	}
	if digits == 0 {
		return false
	}
	rest = rest[digits:]
	ok, _ := matchArgvContextTail(rest)
	return ok
}

// matchArgvContextTail parses the argv tail's optional "\ncontext=<err>"
// receipt that follows a "\n\nexit code: N" line. Any other trailing text --
// including a mid-payload "\ncontext=" a command printed inside its own output
// -- is rejected, so a spoofed context line can never hide a real exit signal.
func matchArgvContextTail(rest string) (ok bool, hasContext bool) {
	if rest == "" {
		return true, false
	}
	if strings.HasPrefix(rest, "\ncontext=") {
		tail := rest[len("\ncontext="):]
		if tail != "" && !strings.Contains(tail, "\n") {
			return true, true
		}
		return false, false
	}
	return false, false
}

// textReportsExit reports whether the text already carries this exact exit code
// as the argv tail. Only the trailing receipt counts: a command that prints the
// same phrase mid-payload, or with another number, must still get its real
// non-zero tag. The format tools_exec.go writes is "\n\nexit code: <N>",
// optionally followed by a single "\ncontext=<err>" line, which is also
// reported so a spoofed mid-payload context line cannot suppress a signal.
func textReportsExit(text string, code int64) (reported bool, hasContext bool) {
	receipt := "\n\nexit code: " + strconv.FormatInt(code, 10)
	index := strings.LastIndex(text, receipt)
	if index < 0 {
		return false, false
	}
	rest := text[index+len(receipt):]
	return matchArgvContextTail(rest)
}

// shellExitErrorReason normalizes a shell result's raw error into the reason
// worth showing beside a non-zero code. An ordinary exit status is the
// command's own report and contributes nothing; a signal or timeout survives.
func shellExitErrorReason(rawError any) string {
	reason, _ := rawError.(string)
	reason = strings.TrimSpace(reason)
	if reason == "" || strings.HasPrefix(reason, "exit status") {
		return ""
	}
	return reason
}

// shellExitTag keeps a non-zero exit compact. The OS exit status is the
// command's own report of a normal failure, so it adds nothing to the code; a
// signal or a timeout is real information and is kept.
func shellExitTag(code int64, rawError any) string {
	if reason := shellExitErrorReason(rawError); reason != "" {
		return fmt.Sprintf("[exit_code=%d; error=%s]", code, reason)
	}
	return fmt.Sprintf("[exit_code=%d]", code)
}

// shellJSONInt reads a numeric structured field. contractObject has already
// round-tripped through encoding/json, so the number is a float64; the wider
// switch costs nothing and keeps the helper correct for a decoded json.Number.
func shellJSONInt(value any) (int64, bool) {
	switch v := value.(type) {
	case float64:
		return int64(v), true
	case int64:
		return v, true
	case int:
		return int64(v), true
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i, true
		}
	}
	return 0, false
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
// content:[]}` — no output, no exit code, no receipt — breaking the
// observable shell error receipt contract.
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

// toolAnnotations is the safety contract of the surface. Every entry is
// explicit and carries all four hints: the protocol allows only one static
// tuple per tool, so a merged tool that has a read mode and a write mode must
// advertise its worst mode rather than a convenient one.
func toolAnnotations(name string) *mcp.ToolAnnotations {
	yes, no, idem, open := true, false, true, false
	ann := &mcp.ToolAnnotations{DestructiveHint: &no, IdempotentHint: idem, OpenWorldHint: &open}
	switch name {
	case "read_file", "find", "search", "skills", "brief":
		ann.ReadOnlyHint = true
	case "settings":
		ann.DestructiveHint, ann.IdempotentHint = &yes, true
	case "edit_file":
		// write is idempotent, replace is not: the merged tool advertises the
		// worst of its modes.
		ann.DestructiveHint, ann.IdempotentHint = &yes, false
	case "shell", "mcp", "file_transfer":
		// file_transfer prepare(direction=upload, overwrite=true) replaces an existing file.
		ann.DestructiveHint, ann.IdempotentHint, ann.OpenWorldHint = &yes, false, &yes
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
