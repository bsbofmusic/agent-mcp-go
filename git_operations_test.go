package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The four Git wrappers (git_status, git_log, git_commit, git_push) were
// removed in v2.0.0; git access is shell(action=exec) plus show_changes. This
// test keeps its original intent — a commit reaches a local bare remote — by
// driving the same operations through the shell tool, which is the only
// remaining entry point.
func TestLocalGitCommitAndPushViaMCP(t *testing.T) {
	app, _, _ := testApp(t)
	root := app.config.Get().WorkRoot
	repo := filepath.Join(root, "git-work")
	remote := filepath.Join(root, "git-remote.git")
	check := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		out, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("git %v failed: %v %s", args, e, out)
		}
	}
	check("init", "-q", repo)
	check("init", "--bare", "-q", remote)
	check("-C", repo, "config", "user.name", "Agent MCP Test")
	check("-C", repo, "config", "user.email", "agent-mcp-test@localhost")
	check("-C", repo, "remote", "add", "origin", remote)
	if e := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("hello"), 0600); e != nil {
		t.Fatal(e)
	}
	check("-C", repo, "add", "a.txt")
	session := contractClient(t, newTestToolsServer(t, app))
	call := func(cmd string) {
		t.Helper()
		res, e := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "shell", Arguments: map[string]any{
			"action": "exec", "cmd": cmd, "workdir": repo, "yield_time_ms": 10000,
		}})
		if e != nil || res.IsError {
			t.Fatalf("shell %q failed %v %v", cmd, e, res)
		}
	}
	call("git commit -m 'test commit'")
	call("git log --oneline -n 1")
	call("git push origin HEAD:refs/heads/main")
	call("git status")
	cmd := exec.Command("git", "--git-dir", remote, "show-ref", "refs/heads/main")
	out, e := cmd.CombinedOutput()
	if e != nil || !strings.Contains(string(out), "refs/heads/main") {
		t.Fatalf("local remote did not receive commit: %v %s", e, out)
	}
}
