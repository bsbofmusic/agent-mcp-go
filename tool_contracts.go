package main

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var toolChunkCounter atomic.Uint64

// Supply literal text alongside the SDK's typed output. Pass through native
// content (such as images) and let the SDK handle validation and Go errors.
func addTextTool[In any](server *mcp.Server, tool *mcp.Tool, handle mcp.ToolHandlerFor[In, TextOut]) {
	mcp.AddTool(server, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, TextOut, error) {
		res, out, err := handle(ctx, req, in)
		if err == nil && res == nil {
			res = &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out.Output}}}
		}
		return res, out, err
	})
}

func shellResult(out CommandOutput, failed bool) (*mcp.CallToolResult, CommandOutput, error) {
	if out.ChunkID == "" {
		out.ChunkID = fmt.Sprintf("chunk-%d", toolChunkCounter.Add(1))
	}
	res := &mcp.CallToolResult{IsError: failed, Content: []mcp.Content{&mcp.TextContent{Text: out.displayText()}}}
	if failed {
		// AddTool skips typed Out on IsError, but forwards explicit structured content.
		res.StructuredContent = out
	}
	return res, out, nil
}

// Keep the structured output intact. Text-only clients also need the actual
// status, unless argv has already included the exact receipt for this command.
func (out CommandOutput) displayText() string {
	text := out.Output
	reason := strings.TrimSpace(out.Error)
	if strings.HasPrefix(reason, "exit status ") {
		reason = ""
	}
	body, hasReceipt := text, false
	if out.Finished && (out.Truncated || out.ExitCode != 0) {
		receipt := fmt.Sprintf("\n\nexit code: %d", out.ExitCode)
		if reason != "" {
			receipt += "\ncontext=" + reason
		}
		body, hasReceipt = strings.CutSuffix(text, receipt)
	}
	appendLine := func(line string) {
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		text += line
	}
	if out.Truncated && body != "[truncated]" && !strings.HasSuffix(body, "\n[truncated]") {
		appendLine("[truncated]")
	}
	if !out.Finished && out.SessionID > 0 {
		appendLine(fmt.Sprintf("[running session_id=%d; poll/feed with shell(action=stdin, session_id=%d)]", out.SessionID, out.SessionID))
	} else if out.Finished && out.ExitCode != 0 && !hasReceipt {
		if reason != "" {
			appendLine(fmt.Sprintf("[exit_code=%d; error=%s]", out.ExitCode, reason))
		} else {
			appendLine(fmt.Sprintf("[exit_code=%d]", out.ExitCode))
		}
	}
	return text
}

// Sample the live setting once per listing so a page has consistent hints.
// Clone the tools because the SDK shares its registry between clients.
func (a *App) toolContractsMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		result, err := next(ctx, method, req)
		listed, ok := result.(*mcp.ListToolsResult)
		if err != nil || method != "tools/list" || !ok || listed == nil {
			return result, err
		}
		mode := ""
		if a != nil && a.config != nil {
			mode = a.config.Get().AnnotationsMode
		}
		page := *listed
		page.Tools = make([]*mcp.Tool, len(listed.Tools))
		for i, tool := range listed.Tools {
			clone := *tool
			if hints := annotationsForMode(tool.Name, toolAnnotations(tool.Name), mode); hints != nil {
				if tool.Annotations != nil {
					hints.Title = tool.Annotations.Title
				}
				clone.Annotations = hints
			}
			page.Tools[i] = &clone
		}
		return &page, nil
	}
}

// toolAnnotations is the safety contract of the surface. Every entry is
// explicit and carries all four hints: the protocol allows only one static
// tuple per tool, so a merged tool that has a read mode and a write mode must
// advertise its worst mode rather than its most convenient one.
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
