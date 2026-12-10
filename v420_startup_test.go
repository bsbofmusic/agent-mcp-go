package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Run the real entry point in a separate process without rebuilding it per test.
func TestV420MainProcess(t *testing.T) {
	if len(os.Args) >= 3 && os.Args[2] == "--" {
		os.Args = append(os.Args[:1], os.Args[3:]...)
		main()
		os.Exit(0)
	}
}

func v420Command(t *testing.T, ctx context.Context, args ...string) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, exe, append([]string{"-test.run=^TestV420MainProcess$", "--"}, args...)...)
	cmd.Env = append(os.Environ(), "AGENT_MCP_GO_CONFIG=", "GORACE=atexit_sleep_ms=0")
	return cmd
}

func v420CleanHome(t *testing.T, cmd *exec.Cmd, home string) string {
	t.Helper()
	cmd.Env = append(cmd.Env, "HOME="+home, "USERPROFILE="+home, "XDG_CONFIG_HOME="+home, "APPDATA="+home)
	if runtime.GOOS == "darwin" {
		home = filepath.Join(home, "Library", "Application Support")
	}
	return filepath.Join(home, "agent-mcp-go", "config.json")
}

func TestTier2V420InitCreatesPrivateConfigOnce(t *testing.T) {
	parent, workspace := t.TempDir(), t.TempDir()
	home := filepath.Join(parent, "fresh-profile")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	initCommand := func() (*exec.Cmd, string) {
		cmd := v420Command(t, ctx, "init", "--work-root", workspace)
		path := v420CleanHome(t, cmd, home)
		if runtime.GOOS != "windows" {
			// Even an inherited umask that masks owner reads must leave a usable config.
			child := exec.CommandContext(ctx, "/bin/sh", "-c", `umask 0400; exec "$@"`, "init-fixture")
			child.Args = append(child.Args, cmd.Args...)
			child.Env = cmd.Env
			cmd = child
		}
		return cmd, path
	}
	cmd, path := initCommand()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	cfg, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	wantRoot, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WorkRoot != wantRoot || cfg.Listen != "127.0.0.1:3100" {
		t.Fatalf("init generated the wrong workspace or listener: %s %s", cfg.WorkRoot, cfg.Listen)
	}
	token, err := readBearerToken(cfg.TokenFile)
	if err != nil || len(token) != 48 {
		t.Fatalf("init token must be private and 48 characters: length=%d, error=%v", len(token), err)
	}
	if bytes.Contains(out, token) || !bytes.Contains(out, []byte("http://127.0.0.1:3100/mcp")) {
		t.Fatal("init must print the connection URL without revealing the token")
	}
	if _, err := readPrivateTokenFile(path); err != nil {
		t.Fatalf("config did not have owner-only protection: %v", err)
	}
	if runtime.GOOS != "windows" {
		for p := filepath.Dir(path); p != parent; p = filepath.Dir(p) {
			st, err := os.Stat(p)
			if err != nil || st.Mode().Perm() != 0700 {
				t.Fatalf("init directory %s must have mode 0700: %v, %v", p, st, err)
			}
		}
		for _, p := range []string{path, cfg.TokenFile} {
			st, err := os.Stat(p)
			if err != nil || st.Mode().Perm() != 0600 {
				t.Fatalf("init file mode must be 0600: %v, %v", st, err)
			}
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cmd, _ = initCommand()
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("second init overwrote an active installation: %s", out)
	}
	current, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(raw, current) {
		t.Fatal("existing config changed")
	}
	current, err = readBearerToken(cfg.TokenFile)
	if err != nil || !bytes.Equal(token, current) {
		t.Fatal("existing token changed")
	}
}

func TestTier2V420HTTPConfigPriority(t *testing.T) {
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	envPath := filepath.Join(home, "environment-config.json")
	flagPath := filepath.Join(home, "flag-config.json")
	for _, tc := range []struct {
		name, env, want string
		args            []string
	}{
		{name: "flag", env: envPath, want: flagPath, args: []string{"--config", flagPath}},
		{name: "env", env: envPath, want: envPath},
		{name: "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := v420Command(t, ctx, tc.args...)
			defaultPath := v420CleanHome(t, cmd, home)
			cmd.Env = append(cmd.Env, "AGENT_MCP_GO_CONFIG="+tc.env)
			want := tc.want
			if want == "" {
				want = defaultPath
			}
			out, err := cmd.CombinedOutput()
			var record struct{ Error string }
			if err == nil || json.Unmarshal(out, &record) != nil || !strings.Contains(record.Error, want) {
				t.Fatalf("expected selected config %s to fail startup: %v %s", want, err, out)
			}
		})
	}
}

func TestTier2V420HTTPStartsWithoutRg(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	home, workspace := t.TempDir(), t.TempDir()
	init := v420Command(t, ctx, "init", "--work-root", workspace)
	path := v420CleanHome(t, init, home)
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	cfg, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listen = listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.PublicURL = "http://" + cfg.Listen
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := v420Command(t, ctx)
	v420CleanHome(t, cmd, home)
	cmd.Env = append(cmd.Env, "PATH="+home)
	var log bytes.Buffer
	cmd.Stderr = &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := false
	defer func() {
		if !reaped {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.PublicURL+"/healthz", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				break
			}
		}
		select {
		case <-ctx.Done():
			_ = cmd.Wait()
			reaped = true
			t.Fatalf("default config did not start without rg: %s", log.String())
		case <-time.After(25 * time.Millisecond):
		}
	}
	token, err := readBearerToken(cfg.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	client, err := mcp.NewClient(&mcp.Implementation{Name: "startup-test", Version: "1"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: cfg.PublicURL + "/mcp", DisableStandaloneSSE: true,
			HTTPClient: &http.Client{Transport: handoverHTTPTransport{base: http.DefaultTransport, host: cfg.Listen, token: string(token)}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	call := func(tool string, args map[string]any, fail bool, contains string) {
		t.Helper()
		res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || res.IsError != fail || !strings.Contains(toolText(res), contains) {
			t.Fatalf("%s (expect tool error=%t and %q): %v %v", tool, fail, contains, err, res)
		}
	}
	call("edit_file", map[string]any{"mode": "write", "path": "probe.txt", "content": "amg no-rg fixture"}, false, "")
	call("read_file", map[string]any{"path": "probe.txt"}, false, "amg no-rg fixture")
	call("find", map[string]any{"mode": "list"}, false, "probe.txt")
	call("shell", map[string]any{"action": "exec", "cmd": "echo amg-no-rg"}, false, "amg-no-rg")
	call("find", map[string]any{"mode": "glob", "pattern": "*.txt"}, true, "ripgrep")
	call("find", map[string]any{"mode": "tree"}, true, "ripgrep")
	call("search", map[string]any{"pattern": "fixture"}, true, "ripgrep")
	_ = client.Close()
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	reaped = true
	if strings.Count(log.String(), `"level":"WARN","msg":"ripgrep`) != 1 {
		t.Fatalf("expected one startup warning for missing rg: %s", log.String())
	}
}

func TestTier2V420InstructionsUsePlatformShell(t *testing.T) {
	app := &App{config: &ConfigStore{cfg: Config{WorkRoot: t.TempDir()}}}
	text := app.buildInitializeInstructions()
	if runtime.GOOS == "windows" {
		if !strings.Contains(text, "cmd.exe") || strings.Contains(text, "POSIX") || strings.Contains(text, "command -v") {
			t.Fatalf("Windows instructions advertise the wrong shell: %s", text)
		}
	} else if !strings.Contains(text, "POSIX shell") || !strings.Contains(text, "command -v") {
		t.Fatalf("POSIX instructions omit the platform shell or lookup: %s", text)
	}
}

func TestTier2V420ModernMCPPreflight(t *testing.T) {
	const origin = "https://client.example"
	a := &App{config: &ConfigStore{cfg: Config{AllowedOrigins: []string{origin}}}}
	h := a.withMCPCORS(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("preflight called the protected handler") }))
	preflight := httptest.NewRequest(http.MethodOptions, "/mcp/stateless", nil)
	preflight.Header.Set("Origin", origin)
	preflight.Header.Set("Access-Control-Request-Method", "POST")
	preflight.Header.Set("Access-Control-Request-Headers", "content-type,authorization,mcp-protocol-version,mcp-method,mcp-name")
	response := httptest.NewRecorder()
	h.ServeHTTP(response, preflight)
	allowed := "," + strings.ToLower(strings.ReplaceAll(response.Header().Get("Access-Control-Allow-Headers"), " ", "")) + ","
	if response.Code != http.StatusNoContent || response.Header().Get("Access-Control-Allow-Origin") != origin {
		t.Fatalf("valid preflight failed: %d %v", response.Code, response.Header())
	}
	for _, name := range strings.Split(preflight.Header.Get("Access-Control-Request-Headers"), ",") {
		if !strings.Contains(allowed, ","+name+",") {
			t.Errorf("browser would reject preflight without %s", name)
		}
	}
}
