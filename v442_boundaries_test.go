package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestStdioRelayErrorsReachCaller(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	server := func() *mcp.Server { return mcp.NewServer(&mcp.Implementation{Name: "relay", Version: "1"}, nil) }
	if err := serveStdio(ctx, server(), iotest.ErrReader(io.ErrUnexpectedEOF), io.Discard); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("stdin error lost: %v", err)
	}
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	output, sink := io.Pipe()
	defer sink.Close()
	output.CloseWithError(io.ErrShortWrite)
	go io.WriteString(writer, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
	if err := serveStdio(ctx, server(), reader, sink); !errors.Is(err, io.ErrShortWrite) {
		t.Errorf("stdout error lost: %v", err)
	}
}

func TestDiagnosticMethodAllowlist(t *testing.T) {
	for _, method := range []string{"notifications/cancelled/", "notifications/private", "sampling/private", "elicitation/private"} {
		if got := knownRPCMethod(method); got != "other" {
			t.Errorf("logged client input %q", got)
		}
	}
	if knownRPCMethod("notifications/cancelled") != "notifications/cancelled" {
		t.Error("lost cancellation label")
	}
}

func TestTokenEqualExactBytes(t *testing.T) {
	want := []byte("a\x00b")
	for _, got := range []string{"", "a", "a\x00c", "a\x00b", "a\x00b "} {
		if tokenEqual(got, want) != (got == "a\x00b") {
			t.Errorf("wrong token comparison for %q", got)
		}
	}
}

func TestToolSchemaModeAndQueryHints(t *testing.T) {
	_, srv, token := testApp(t)
	tools := registeredTools(t, srv, token)
	for _, tc := range []struct{ tool, field, hint string }{
		{"edit_file", "mode", "write, replace or batch"},
		{"mcp", "query", "Required when source is omitted"},
	} {
		schema := toolByName(t, tools, tc.tool)["inputSchema"].(map[string]any)
		field := schema["properties"].(map[string]any)[tc.field].(map[string]any)
		if desc, _ := field["description"].(string); !strings.Contains(desc, tc.hint) {
			t.Errorf("%s.%s description: %q", tc.tool, tc.field, desc)
		}
	}
}
