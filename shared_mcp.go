package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// sharedCall runs one tool on the canonical shared MCP helper binary. The host's
// AgentGateway routes stay the only route registry: this process keeps no tool
// index of its own and asks the helper on every discovery.
func (a *App) sharedCall(ctx context.Context, tool string, args map[string]any) (TextOut, error) {
	exe := a.config.Get().SharedMCPBin
	if exe == "" {
		return TextOut{}, errors.New("shared_mcp_bin not configured")
	}
	if _, err := os.Stat(exe); err != nil {
		return TextOut{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(a.config.Get().CommandTimeoutSec)*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "agent-mcp-go-shared-client", Version: version}, nil)
	command := exec.Command(exe)
	command.Env = executionEnvironment(a.config.Get())
	logRequestPhase(ctx, "helper_connect")
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		return TextOut{}, fmt.Errorf("shared MCP client startup: %w", err)
	}
	defer func() {
		logRequestPhase(ctx, "helper_close")
		_ = session.Close()
	}()
	logRequestPhase(ctx, "helper_call")
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return TextOut{}, err
	}
	if result.IsError {
		for _, v := range result.Content {
			if t, ok := v.(*mcp.TextContent); ok {
				return TextOut{}, fmt.Errorf("upstream tool: %s", t.Text)
			}
		}
		return TextOut{}, errors.New("shared upstream tool failed")
	}
	if result.StructuredContent != nil {
		b, e := json.Marshal(result.StructuredContent)
		if e == nil {
			return TextOut{string(b)}, nil
		}
	}
	for _, v := range result.Content {
		if t, ok := v.(*mcp.TextContent); ok {
			return TextOut{t.Text}, nil
		}
	}
	return TextOut{"{}"}, nil
}
