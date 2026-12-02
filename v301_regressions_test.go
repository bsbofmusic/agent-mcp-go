package main

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestV301SettingsEmptyReturnsNoChanges(t *testing.T) {
	app, _, _ := testApp(t)
	server := newTestToolsServer(t, app)
	server.AddReceivingMiddleware(app.toolContractsMiddleware)
	cs := contractClient(t, server)
	ctx := context.Background()

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "settings",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("empty settings unexpectedly errored: %+v", res)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.HasPrefix(text, "no changes:\n") {
		t.Fatalf("empty settings text = %q, want prefix %q", text, "no changes:\n")
	}
}

func TestV301NegativeParameterValidation(t *testing.T) {
	app, _, _ := testApp(t)
	server := newTestToolsServer(t, app)
	cs := contractClient(t, server)
	ctx := context.Background()

	cases := []struct {
		name string
		tool string
		args map[string]any
		want string
	}{
		{
			name: "skills_negative_limit",
			tool: "skills",
			args: map[string]any{"action": "list", "limit": -1},
			want: "limit must be nonnegative",
		},
		{
			name: "shell_exec_negative_yield",
			tool: "shell",
			args: map[string]any{"action": "exec", "cmd": "true", "yield_time_ms": -1},
			want: "yield_time_ms must be nonnegative",
		},
		{
			name: "shell_exec_negative_max_output_tokens",
			tool: "shell",
			args: map[string]any{"action": "exec", "cmd": "true", "max_output_tokens": -1},
			want: "max_output_tokens must be nonnegative",
		},
		{
			name: "shell_stdin_negative_yield",
			tool: "shell",
			args: map[string]any{"action": "stdin", "session_id": 1, "yield_time_ms": -1},
			want: "yield_time_ms must be nonnegative",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := cs.CallTool(ctx, &mcp.CallToolParams{
				Name:      tc.tool,
				Arguments: tc.args,
			})
			if err != nil {
				t.Fatalf("unexpected transport error: %v", err)
			}
			if !res.IsError {
				t.Fatalf("expected tool error for %s, got ok", tc.name)
			}
			text := res.Content[0].(*mcp.TextContent).Text
			if !strings.Contains(text, tc.want) {
				t.Fatalf("error = %q, want substring %q", text, tc.want)
			}
		})
	}
}
