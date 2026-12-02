package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// v113OriginServer starts an authenticated HTTP server whose public URL
// matches the listener address, so the Host check passes and the Origin
// policy is the only remaining browser-side restriction.
func v113OriginServer(t *testing.T, mutate func(*Config)) (*App, *httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	token := strings.Repeat("v", 48)
	tokenPath := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenPath, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	cfg := Config{
		Listen:            address,
		WorkRoot:          dir,
		SkillsRoot:        filepath.Join(dir, "skills"),
		StateDir:          filepath.Join(dir, "state"),
		TokenFile:         tokenPath,
		PublicURL:         "http://" + address,
		MaxFileBytes:      300 * 1024 * 1024,
		MaxOutputBytes:    128 * 1024,
		CommandTimeoutSec: 60,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	app, err := newApp(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: app.handler()}}
	server.Start()
	t.Cleanup(server.Close)
	return app, server, token
}

// v113Post sends one authenticated or anonymous request and returns the
// status code and body.
func v113PostFull(t *testing.T, server *httptest.Server, token, origin string) (*http.Response, string) {
	t.Helper()
	request, err := http.NewRequest("POST", server.URL+"/mcp", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body := make([]byte, 512)
	n, _ := response.Body.Read(body)
	return response, string(body[:n])
}

func v113Post(t *testing.T, server *httptest.Server, token, origin string) (int, string) {
	t.Helper()
	request, err := http.NewRequest("POST", server.URL+"/mcp", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body := make([]byte, 512)
	n, _ := response.Body.Read(body)
	return response.StatusCode, string(body[:n])
}

// TestV113AllowedOriginsValidation covers the configuration contract of the
// remote client origin allowlist.
func TestV113AllowedOriginsValidation(t *testing.T) {
	root := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	base := baseTestConfig(t, root, root)

	accepted := []string{
		"https://claude.ai",
		"http://localhost:3000",
		"https://mcp.example.com",
		"app://obsidian.md",
		"vscode-webview://obsidian.md",
		"tauri://localhost",
		"*",
	}
	for _, origin := range accepted {
		cfg := base
		cfg.AllowedOrigins = []string{origin}
		writeTestConfig(t, cfgPath, cfg)
		got, err := readConfig(cfgPath)
		if err != nil {
			t.Fatalf("allowed_origins %q was rejected: %v", origin, err)
		}
		if len(got.AllowedOrigins) != 1 || got.AllowedOrigins[0] != origin {
			t.Fatalf("allowed_origins %q was not stored verbatim: %v", origin, got.AllowedOrigins)
		}
	}

	// Entries are trimmed before they are stored.
	cfg := base
	cfg.AllowedOrigins = []string{"  https://claude.ai  "}
	writeTestConfig(t, cfgPath, cfg)
	got, err := readConfig(cfgPath)
	if err != nil {
		t.Fatalf("padded origin was rejected: %v", err)
	}
	if got.AllowedOrigins[0] != "https://claude.ai" {
		t.Fatalf("allowed_origins = %v, want the trimmed origin", got.AllowedOrigins)
	}

	rejected := []struct {
		name   string
		origin string
	}{
		{"empty entry", ""},
		{"blank entry", "   "},
		{"trailing slash", "https://claude.ai/"},
		{"path", "https://claude.ai/mcp"},
		{"query", "https://claude.ai?token=1"},
		{"fragment", "https://claude.ai#section"},
		{"missing scheme", "claude.ai"},
		{"missing host", "https://"},
		{"credentials", "https://user:secret@claude.ai"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			cfg.AllowedOrigins = []string{tc.origin}
			writeTestConfig(t, cfgPath, cfg)
			if _, err := readConfig(cfgPath); err == nil {
				t.Fatalf("allowed_origins %q was accepted", tc.origin)
			}
		})
	}
}

// TestV113OriginPolicy covers the runtime origin policy: the public origin
// stays allowed, unknown origins are refused, configured remote client
// origins are accepted, and authentication always comes first.
func TestV113OriginPolicy(t *testing.T) {
	t.Run("default policy refuses unknown origins", func(t *testing.T) {
		_, server, token := v113OriginServer(t, nil)
		status, body := v113Post(t, server, token, "https://evil.invalid")
		if status != http.StatusForbidden || !strings.Contains(body, "origin denied") {
			t.Fatalf("unknown origin: status=%d body=%q, want 403 origin denied", status, body)
		}
		// The public origin itself stays allowed.
		status, body = v113Post(t, server, token, "http://"+server.Listener.Addr().String())
		if status == http.StatusForbidden || strings.Contains(body, "origin denied") {
			t.Fatalf("public origin refused: status=%d body=%q", status, body)
		}
	})

	t.Run("configured remote client origin is accepted", func(t *testing.T) {
		_, server, token := v113OriginServer(t, func(cfg *Config) {
			cfg.AllowedOrigins = []string{"https://claude.ai", "app://obsidian.md"}
		})
		for _, origin := range []string{"https://claude.ai", "app://obsidian.md"} {
			status, body := v113Post(t, server, token, origin)
			if status == http.StatusForbidden || strings.Contains(body, "origin denied") {
				t.Fatalf("allowed origin %q refused: status=%d body=%q", origin, status, body)
			}
		}
		// An origin that is not on the allowlist stays refused.
		status, body := v113Post(t, server, token, "https://evil.invalid")
		if status != http.StatusForbidden || !strings.Contains(body, "origin denied") {
			t.Fatalf("unknown origin: status=%d body=%q, want 403 origin denied", status, body)
		}
	})

	t.Run("wildcard allows any origin", func(t *testing.T) {
		_, server, token := v113OriginServer(t, func(cfg *Config) {
			cfg.AllowedOrigins = []string{"*"}
		})
		status, body := v113Post(t, server, token, "https://any-client.invalid")
		if status == http.StatusForbidden || strings.Contains(body, "origin denied") {
			t.Fatalf("wildcard origin refused: status=%d body=%q", status, body)
		}
	})

	t.Run("authentication stays in front of the origin check", func(t *testing.T) {
		_, server, _ := v113OriginServer(t, func(cfg *Config) {
			cfg.AllowedOrigins = []string{"*"}
		})
		for _, origin := range []string{"https://claude.ai", "https://evil.invalid"} {
			response, body := v113PostFull(t, server, "", origin)
			if response.StatusCode != http.StatusUnauthorized || !strings.HasPrefix(response.Header.Get("WWW-Authenticate"), "Bearer") {
				t.Fatalf("unauthenticated request with origin %q: status=%d body=%q challenge=%q, want 401 with a Bearer challenge",
					origin, response.StatusCode, body, response.Header.Get("WWW-Authenticate"))
			}
		}
		status, body := v113Post(t, server, "wrong-token", "https://claude.ai")
		if status != http.StatusUnauthorized {
			t.Fatalf("invalid token: status=%d body=%q, want 401", status, body)
		}
	})
}

// TestV113AllowsOriginHelper pins the origin helper contract.
func TestV113AllowsOriginHelper(t *testing.T) {
	cfg := Config{PublicURL: "https://mcp.example.com/", AllowedOrigins: []string{"https://claude.ai"}}
	if !cfg.allowsOrigin("") {
		t.Error("an empty origin must stay allowed for non-browser clients")
	}
	if !cfg.allowsOrigin("https://mcp.example.com") {
		t.Error("the public origin must stay allowed")
	}
	if !cfg.allowsOrigin("https://claude.ai") {
		t.Error("a configured origin must be allowed")
	}
	if cfg.allowsOrigin("https://evil.invalid") {
		t.Error("an unknown origin must be refused")
	}
	wildcard := Config{PublicURL: "https://mcp.example.com", AllowedOrigins: []string{"*"}}
	if !wildcard.allowsOrigin("https://anything.invalid") {
		t.Error("the wildcard must allow every origin")
	}
}

// TestV113RunCommandWorkdir covers the optional working directory of
// run_command: the default working directory, explicit relative and absolute
// directories, and the refusals outside work_root or on a regular file.
func TestV113RunCommandWorkdir(t *testing.T) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is required for the working-directory fixture")
	}
	root := t.TempDir()
	project := filepath.Join(root, "project")
	sub := filepath.Join(project, "sub")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{project, sub} {
		command := exec.Command(gitPath, "init", "-q", dir)
		command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_TERMINAL_PROMPT=0")
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git init %s failed: %v %s", dir, err, out)
		}
	}
	regularFile := filepath.Join(project, "not-a-directory")
	if err := os.WriteFile(regularFile, []byte("payload"), 0600); err != nil {
		t.Fatal(err)
	}
	app := newTestAppWithConfig(t, baseTestConfig(t, root, project))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	toplevel := func(out CommandOutput) string {
		line := strings.TrimSpace(strings.SplitN(out.Output, "\n", 2)[0])
		resolved, err := filepath.EvalSymlinks(line)
		if err != nil {
			return line
		}
		return resolved
	}
	run := func(workdir string) (CommandOutput, bool, error) {
		return app.runArgvCommand(ctx, RunCommandInput{Command: "git", Args: []string{"rev-parse", "--show-toplevel"}, Workdir: workdir})
	}
	wantProject, _ := filepath.EvalSymlinks(project)
	wantSub, _ := filepath.EvalSymlinks(sub)

	// Without a workdir the command runs in the default working directory.
	out, failed, err := run("")
	if err != nil || failed {
		t.Fatalf("run_command without workdir failed: %v %s", err, out.Output)
	}
	if got := toplevel(out); got != wantProject {
		t.Fatalf("default working directory = %q, want %q", got, wantProject)
	}
	// A relative workdir resolves against the default working directory.
	out, failed, err = run("sub")
	if err != nil || failed {
		t.Fatalf("relative run_command workdir failed: %v %s", err, out.Output)
	}
	if got := toplevel(out); got != wantSub {
		t.Fatalf("relative working directory = %q, want %q", got, wantSub)
	}
	// An absolute in-work_root workdir is honoured.
	out, failed, err = run(sub)
	if err != nil || failed {
		t.Fatalf("absolute run_command workdir failed: %v %s", err, out.Output)
	}
	if got := toplevel(out); got != wantSub {
		t.Fatalf("absolute working directory = %q, want %q", got, wantSub)
	}
	// A workdir outside work_root stays refused.
	if _, _, err := run("../.."); err == nil {
		t.Fatal("run_command accepted a workdir outside work_root")
	}
	// A regular file is not a working directory.
	if _, _, err := run(regularFile); err == nil || !strings.Contains(err.Error(), "workdir is not a directory") {
		t.Fatalf("run_command accepted a regular file as workdir: %v", err)
	}
	// A missing directory is refused as well.
	if _, _, err := run("missing-directory"); err == nil {
		t.Fatal("run_command accepted a missing workdir")
	}
}
