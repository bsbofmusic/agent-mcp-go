package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func makeTestFIFO(t *testing.T, _ string) error {
	t.Helper()
	t.Skip("Windows local filesystems do not have POSIX FIFOs")
	return nil
}

func setPrivateTestTokenACL(t *testing.T, path string) {
	t.Helper()
	setTestDACL(t, path, "")
}

func setTestDACL(t *testing.T, path, extra string) {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;;FA;;;SY)(A;;FA;;;BA)" + extra)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	flags := windows.OWNER_SECURITY_INFORMATION | windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.SECURITY_INFORMATION(flags), user.User.Sid, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}

func TestTier2WindowsStartupChecksTokenACL(t *testing.T) {
	cfg := baseTestConfig(t, t.TempDir(), "")
	setTestDACL(t, cfg.TokenFile, "(A;;FR;;;WD)")
	if _, err := readBearerToken(cfg.TokenFile); err == nil || !strings.Contains(err.Error(), "another principal") {
		t.Fatalf("Everyone read grant must be refused: %v", err)
	}
	setPrivateTestTokenACL(t, cfg.TokenFile)
	app := newTestAppWithConfig(t, cfg)
	t.Cleanup(app.transfers.close)
	if len(app.token) != 48 {
		t.Fatalf("private token did not load: length %d", len(app.token))
	}
	if err := requireRipgrep(app.config.Get()); err != nil {
		t.Fatal(err)
	}
	client := contractClient(t, newTestToolsServer(t, app))
	result := callTool(t, client, "shell", map[string]any{"action": "exec", "cmd": "echo tier2-windows"})
	if result.IsError || strings.TrimSpace(toolText(result)) != "tier2-windows" {
		t.Fatalf("Windows shell through MCP: %v", result)
	}
}

func TestTier2WindowsReplacementKeepsPrivateACL(t *testing.T) {
	dir := t.TempDir()
	setTestDACL(t, dir, "(A;OICI;FR;;;WD)")
	cfg := Config{WorkRoot: dir, StateDir: t.TempDir(), MaxFileBytes: 1 << 20}
	path := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	// The usual inherited ACL allows replacement. A protected per-file ACL
	// cannot be kept by replacing this file with an inherited staging file.
	if err := atomicWorkspaceFile(cfg, path, []byte("original")); err != nil {
		t.Fatalf("ordinary replacement: %v", err)
	}
	setTestDACL(t, path, "")
	if err := atomicWorkspaceFile(cfg, path, []byte("write")); err == nil {
		t.Fatal("write replaced a protected file with the directory ACL")
	}
	if err := replaceWorkspaceText(cfg, path, "original", "replace"); err == nil {
		t.Fatal("replace changed a protected file's ACL")
	}
	tm := NewTransferManager(cfg.StateDir)
	t.Cleanup(tm.close)
	for _, method := range []string{http.MethodPut, http.MethodPatch} {
		id, err := tm.prepareWorkspace(cfg, TransferInput{Path: path, Direction: "upload", Overwrite: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { tm.forget(id) })
		req := httptest.NewRequest(method, "/transfer/"+id, strings.NewReader("upload"))
		req.Header.Set("Upload-Length", "6")
		req.Header.Set("Upload-Offset", "0")
		res := httptest.NewRecorder()
		tm.handler(nil).ServeHTTP(res, req)
		if res.Code != http.StatusConflict {
			t.Fatalf("%s must refuse the ACL change, got %d %s", method, res.Code, res.Body)
		}
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "original" {
		t.Fatalf("protected file changed: %q, %v", data, err)
	}
	if dirEntries, err := os.ReadDir(dir); err != nil || len(dirEntries) != 1 {
		t.Fatalf("replacement stages left behind: %v, %v", dirEntries, err)
	}
}
