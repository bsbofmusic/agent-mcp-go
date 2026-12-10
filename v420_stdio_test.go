package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestV420ShellProcess(t *testing.T) {
	if len(os.Args) != 4 || os.Args[2] != "--" {
		return
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := os.WriteFile(os.Args[3], []byte(listener.Addr().String()), 0600); err != nil {
		t.Fatal(err)
	}
	<-time.After(20 * time.Second)
	os.Exit(0)
}

func TestTier2V420StdioClientsAreIndependent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	workspace, home := t.TempDir(), t.TempDir()
	connect := func() *mcp.ClientSession {
		t.Helper()
		cmd := v420Command(t, ctx, "--stdio", "--work-root", workspace)
		v420CleanHome(t, cmd, home)
		cmd.Env = append(cmd.Env, "AGENT_MCP_GO_CONFIG="+filepath.Join(home, "nonexistent-http-config"))
		var err error
		client, err := mcp.NewClient(&mcp.Implementation{Name: "stdio-test", Version: "1"}, nil).
			Connect(ctx, &mcp.CommandTransport{Command: cmd, TerminateDuration: 2 * time.Second}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Close() })
		return client
	}
	first, second := connect(), connect()
	table, err := first.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := make(map[string]bool)
	for _, tool := range table.Tools {
		names[tool.Name] = true
	}
	for _, name := range []string{"brief", "edit_file", "find", "read_file", "search", "shell"} {
		if !names[name] {
			t.Errorf("stdio is missing workspace tool %s", name)
		}
	}
	for _, name := range []string{"file_transfer", "settings"} {
		if names[name] {
			t.Errorf("stdio advertised HTTP-only tool %s", name)
		}
	}
	call := func(client *mcp.ClientSession, tool string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("stdio %s: %v %v", tool, err, res)
		}
		return res
	}
	call(first, "edit_file", map[string]any{"mode": "write", "path": "from-stdio.txt", "content": "stdio workspace"})
	if res := call(second, "read_file", map[string]any{"path": "from-stdio.txt"}); !strings.Contains(toolText(res), "stdio workspace") {
		t.Fatal("second stdio client could not read the selected workspace")
	}

	addressFile := filepath.Join(workspace, "child.address")
	res := call(first, "shell", map[string]any{
		"action": "exec", "cmd": v420ShellChildCommand(t, addressFile),
		"yield_time_ms": 250, "timeout_seconds": 20,
	})
	if !strings.Contains(toolText(res), "running session_id=") {
		t.Fatalf("the shell child did not outlive its yield: %s", toolText(res))
	}
	address := v420WaitForShell(t, addressFile)
	if err := first.Close(); err != nil {
		t.Fatalf("stdio server did not exit cleanly on EOF: %v", err)
	}
	v420RequireShellGone(t, address)
	call(second, "brief", map[string]any{"sections": "time"})
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatalf("stdio touched the user config directory: %v %v", entries, err)
	}
}

func TestTier2V420StdioEOFCancelsActiveArgv(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	workspace := t.TempDir()
	cmd := v420Command(t, ctx, "--stdio", "--work-root", workspace)
	v420CleanHome(t, cmd, t.TempDir())
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(cmd.Env, "PATH="+filepath.Dir(exe))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	transport := &mcp.IOTransport{Reader: stdout, Writer: stdin}
	client, err := mcp.NewClient(&mcp.Implementation{Name: "argv-eof-test", Version: "1"}, nil).Connect(ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	addressFile := filepath.Join(workspace, "argv.address")
	// Use a raw request so the client cannot send notifications/cancelled
	// when stdin closes. The server receives only transport EOF.
	if err := json.NewEncoder(stdin).Encode(map[string]any{
		"jsonrpc": "2.0", "id": 300, "method": "tools/call",
		"params": map[string]any{"name": "shell", "arguments": map[string]any{
			"action": "argv", "command": filepath.Base(exe), "timeout_seconds": 20,
			"args": []string{"-test.run=^TestV420ShellProcess$", "--", addressFile},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	address := v420WaitForShell(t, addressFile)
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := client.Wait(); err != nil && !errors.Is(err, os.ErrClosed) {
		t.Fatalf("stdio stream did not finish cleanly on EOF: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("stdio server did not exit on EOF: %v", err)
	}
	if conn, err := net.DialTimeout("tcp", address, time.Second); err == nil {
		conn.Close()
		t.Fatal("in-flight argv process survived EOF")
	}
}

func TestTier2V420StdioEOFCleansUpWithAbandonedOutput(t *testing.T) {
	for _, mode := range []string{"blocked stdout", "blocked stderr", "closed stderr", "closed output pipes", "invalid frame with blocked stderr"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 9*time.Second)
			defer cancel()
			workspace := t.TempDir()
			cmd := v420Command(t, ctx, "--stdio", "--work-root", workspace)
			v420CleanHome(t, cmd, t.TempDir())
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			stderr, err := cmd.StderrPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			}()
			write := func(id int, method string, params any) {
				t.Helper()
				msg := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
				if id != 0 {
					msg["id"] = id
				}
				if err := json.NewEncoder(stdin).Encode(msg); err != nil {
					t.Fatal(err)
				}
			}
			reader := bufio.NewReader(stdout)
			readResult := func(id int) mcp.CallToolResult {
				t.Helper()
				data, err := reader.ReadBytes('\n')
				if err != nil {
					t.Fatal(err)
				}
				var result struct {
					ID     int
					Result *mcp.CallToolResult
				}
				if err := json.Unmarshal(data, &result); err != nil || result.ID != id || result.Result == nil || result.Result.IsError {
					t.Fatalf("bad response for id %d: %v %s", id, err, data)
				}
				return *result.Result
			}
			write(1, "initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}, "clientInfo": mcp.Implementation{Name: "stdio-eof-test", Version: "1"}})
			readResult(1)
			write(0, "notifications/initialized", map[string]any{})
			addressFile := filepath.Join(workspace, "shell.address")
			write(2, "tools/call", map[string]any{"name": "shell", "arguments": map[string]any{
				"action": "exec", "cmd": v420ShellChildCommand(t, addressFile), "yield_time_ms": 250,
			}})
			res := readResult(2)
			if !strings.Contains(toolText(&res), "running session_id=") {
				t.Fatalf("expected suspended shell session: %s", toolText(&res))
			}
			address := v420WaitForShell(t, addressFile)
			switch mode {
			case "blocked stdout":
				// A bounded 2 MiB image fills the client's unread output pipe.
				image := make([]byte, 2<<20)
				copy(image, "\x89PNG\r\n\x1a\n")
				if err := os.WriteFile(filepath.Join(workspace, "big.png"), image, 0600); err != nil {
					t.Fatal(err)
				}
				write(3, "tools/call", map[string]any{"name": "read_file", "arguments": map[string]any{"path": "big.png"}})
				if _, err := reader.Peek(1); err != nil {
					t.Fatal(err)
				}
			case "blocked stderr", "closed stderr", "invalid frame with blocked stderr":
				if mode == "closed stderr" {
					_ = stderr.Close()
				}
				// Completed calls log one record each. Keep receiving stdout
				// responses without ever draining the stderr pipe.
				for id := 3; id < 771; id++ {
					write(id, "ping", map[string]any{})
					readResult(id)
				}
				if mode == "invalid frame with blocked stderr" {
					if _, err := stdin.Write([]byte("!\n")); err != nil {
						t.Fatal(err)
					}
					var exit *exec.ExitError
					if err := cmd.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 1 {
						t.Errorf("invalid frame should exit 1 even with stderr blocked: %v", err)
					}
					v420RequireShellGone(t, address)
					return
				}
			case "closed output pipes":
				// Arrange for an in-flight exec to be returning as the peer
				// closes. A failed SDK warning must not kill the process early.
				inFlightFile := filepath.Join(workspace, "active.address")
				write(3, "tools/call", map[string]any{"name": "shell", "arguments": map[string]any{
					"action": "exec", "cmd": v420ShellChildCommand(t, inFlightFile),
				}})
				inFlightAddress := v420WaitForShell(t, inFlightFile)
				t.Cleanup(func() { v420RequireShellGone(t, inFlightAddress) })
				_ = stdout.Close()
				_ = stderr.Close()
			}
			if err := stdin.Close(); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil {
				t.Errorf("stdio server did not exit cleanly on EOF: %v", err)
			}
			v420RequireShellGone(t, address)
		})
	}
}

func v420ShellChildCommand(t *testing.T, addressFile string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	quote := func(path string) string { return "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'" }
	if runtime.GOOS == "windows" {
		quote = func(path string) string { return `"` + path + `"` }
	}
	return quote(exe) + " -test.run=^TestV420ShellProcess$ -- " + quote(addressFile)
}

func v420RequireShellGone(t *testing.T, address string) {
	t.Helper()
	if conn, err := net.DialTimeout("tcp", address, time.Second); err == nil {
		conn.Close()
		t.Fatal("stdio shell descendant survived EOF")
	}
}

func v420WaitForShell(t *testing.T, addressFile string) string {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(addressFile); err == nil {
			if conn, err := net.DialTimeout("tcp", string(raw), 100*time.Millisecond); err == nil {
				conn.Close()
				return string(raw)
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("shell test child did not open its loopback listener")
	return ""
}
