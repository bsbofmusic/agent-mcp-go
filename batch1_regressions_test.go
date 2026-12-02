package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestBatch1ToolContractSchemasBriefAndSettings(t *testing.T) {
	app, _, _ := testApp(t)
	server := newTestToolsServer(t, app)
	server.AddReceivingMiddleware(app.toolContractsMiddleware)
	cs := contractClient(t, server)
	ctx := context.Background()

	listed, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	schemas := map[string]any{}
	for _, tool := range listed.Tools {
		schemas[tool.Name] = tool.OutputSchema
	}
	for _, name := range []string{"brief", "settings", "shell", "read_file"} {
		if schemas[name] == nil {
			t.Fatalf("tool %s missing OutputSchema", name)
		}
	}

	briefRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "brief",
		Arguments: map[string]any{"sections": "config"},
	})
	if err != nil || briefRes.IsError {
		t.Fatalf("brief(config) failed: %v %+v", err, briefRes)
	}
	assertContractOutput(t, cs, "brief", briefRes)
	if obj := contractJSON(t, briefRes.StructuredContent); obj["content"] != nil {
		t.Fatalf("brief returned unexpected duplicate content field: %v", obj)
	}

	settingsRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "settings",
		Arguments: map[string]any{},
	})
	if err != nil || settingsRes.IsError {
		t.Fatalf("settings failed: %v %+v", err, settingsRes)
	}
	assertContractOutput(t, cs, "settings", settingsRes)
	if obj := contractJSON(t, settingsRes.StructuredContent); obj["content"] != nil {
		t.Fatalf("settings returned unexpected duplicate content field: %v", obj)
	}
}

func TestBatch1ChunkedUploadExtendsExpiryAndCleansExpired(t *testing.T) {
	root := t.TempDir()
	tm := NewTransferManager()
	target := filepath.Join(root, "chunked.bin")
	id, err := tm.create("upload", target, 1024)
	if err != nil {
		t.Fatal(err)
	}

	// Backdate expiry so it is 5 seconds from expiring; committing a chunk must extend it by ~20m.
	nearExpiry := time.Now().Add(5 * time.Second)
	tm.mu.Lock()
	it := tm.tickets[id]
	it.expiry = nearExpiry
	tm.tickets[id] = it
	tm.mu.Unlock()

	h := tm.handler(&App{config: &ConfigStore{cfg: Config{WorkRoot: root, Listen: "127.0.0.1:0"}}})
	req := httptest.NewRequest(http.MethodPatch, "/transfer/"+id, strings.NewReader("hello"))
	req.Host = "127.0.0.1:0"
	req.Header.Set("Upload-Offset", "0")
	req.Header.Set("Upload-Length", "10")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("chunk 1 status = %d body = %q", rec.Code, rec.Body.String())
	}

	tm.mu.Lock()
	updated := tm.tickets[id]
	staged := updated.resource.staged
	tm.mu.Unlock()
	if !updated.expiry.After(nearExpiry.Add(15 * time.Minute)) {
		t.Fatalf("expected chunk commit to extend expiry by ~20m; got %v (was %v)", updated.expiry, nearExpiry)
	}
	if staged == "" {
		t.Fatal("expected staged file name to be recorded")
	}

	// Now expire the ticket and issue another PATCH: getLocked must close & remove the staged file and delete the ticket.
	tm.mu.Lock()
	it = tm.tickets[id]
	it.expiry = time.Now().Add(-time.Second)
	tm.tickets[id] = it
	tm.mu.Unlock()

	req2 := httptest.NewRequest(http.MethodPatch, "/transfer/"+id, strings.NewReader("world"))
	req2.Host = "127.0.0.1:0"
	req2.Header.Set("Upload-Offset", "5")
	req2.Header.Set("Upload-Length", "10")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("expired chunk status = %d, want 404", rec2.Code)
	}

	tm.mu.Lock()
	_, stillTicket := tm.tickets[id]
	_, stillLock := tm.uploadLocks[id]
	tm.mu.Unlock()
	if stillTicket || stillLock {
		t.Fatalf("expired ticket leaked map entries: ticket=%v lock=%v", stillTicket, stillLock)
	}
	if _, err := os.Stat(filepath.Join(root, staged)); !os.IsNotExist(err) {
		t.Fatalf("expired chunk staged file was not cleaned up: %v", err)
	}
}

func TestBatch1PatchMoveRollbackRemovesDestinationWhenSourceChanged(t *testing.T) {
	root := t.TempDir()
	workRoot, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer workRoot.Close()

	srcPath := filepath.Join(root, "src.txt")
	dstPath := filepath.Join(root, "dst.txt")
	if err := os.WriteFile(srcPath, []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	srcRef := &patchFileRef{root: workRoot, name: "src.txt"}
	dstRef := &patchFileRef{root: workRoot, name: "dst.txt"}
	origSnap, err := snapshotPatchFile(srcRef, maxPatchWorkingBytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dstPath, []byte("moved\n"), 0600); err != nil {
		t.Fatal(err)
	}
	committedSnap, err := snapshotPatchFile(dstRef, maxPatchWorkingBytes)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate concurrent modification of source after destination was written
	// but before source removal succeeded (sourceRemoved == false).
	if err := os.WriteFile(srcPath, []byte("concurrently modified\n"), 0600); err != nil {
		t.Fatal(err)
	}

	ch := &stagedChange{
		kind:          "update",
		path:          srcPath,
		moveTo:        dstPath,
		source:        srcRef,
		destination:   dstRef,
		original:      origSnap,
		committed:     committedSnap,
		wrote:         true,
		sourceRemoved: false,
	}
	if err := rollbackPatchChange(ch); err != nil {
		t.Fatalf("rollbackPatchChange failed: %v", err)
	}
	if _, err := os.Stat(dstPath); !os.IsNotExist(err) {
		t.Fatalf("expected destination to be removed on rollback, got err=%v", err)
	}
	gotSrc, err := os.ReadFile(srcPath)
	if err != nil || string(gotSrc) != "concurrently modified\n" {
		t.Fatalf("source should remain untouched: %q err=%v", gotSrc, err)
	}
}

func TestBatch1SkillsTopLevelSymlinkRefusedAndPageBounded(t *testing.T) {
	outside := t.TempDir()
	secretFile := filepath.Join(outside, "SKILL.md")
	if err := os.WriteFile(secretFile, []byte("---\ndescription: secret outside\n---\nTOP_SECRET\n"), 0600); err != nil {
		t.Fatal(err)
	}
	skillsRoot := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(skillsRoot, "escaped")); err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		dir := filepath.Join(skillsRoot, "skill-"+strings.Repeat("a", 10)+string(rune('a'+i)))
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		desc := strings.Repeat("描述", 40)
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\ndescription: "+desc+"\n---\nbody\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	app := &App{config: &ConfigStore{cfg: Config{
		WorkRoot:       t.TempDir(),
		SkillsRoot:     skillsRoot,
		MaxOutputBytes: 256,
	}}}

	if _, err := app.readCanonicalSkill(SkillReadInput{Name: "escaped"}); err == nil {
		t.Fatal("expected top-level symlink skill to be refused")
	}

	listed, err := app.listCanonicalSkillsPage("", 15, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range listed.Skills {
		if s.Name == "escaped" {
			t.Fatal("symlinked skill directory should not appear in skill catalog")
		}
	}
	if len(listed.Content) > 256 {
		t.Fatalf("listCanonicalSkillsPage exceeded MaxOutputBytes: len=%d > 256", len(listed.Content))
	}

	compact, err := app.listCanonicalSkillsPage("", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(compact.Content) > 256 {
		t.Fatalf("compact listCanonicalSkillsPage exceeded MaxOutputBytes: len=%d > 256", len(compact.Content))
	}
}

func TestBatch1BoundedBufferDrainReleasesWindow(t *testing.T) {
	b := &boundedBuffer{limit: 32}
	for i := range 5 {
		msg := strings.Repeat(string(rune('A'+i)), 24)
		if _, err := b.Write([]byte(msg)); err != nil {
			t.Fatal(err)
		}
		got, trunc := b.Drain()
		if got != msg || trunc {
			t.Fatalf("iteration %d: got %q trunc=%v, want %q trunc=false", i, got, trunc, msg)
		}
	}
	// Overflow within a single window reports truncated=true once, then resets after Drain.
	_, _ = b.Write([]byte(strings.Repeat("X", 50)))
	got, trunc := b.Drain()
	if len(got) != 32 || !trunc {
		t.Fatalf("overflow drain: len=%d trunc=%v, want 32 true", len(got), trunc)
	}
	_, _ = b.Write([]byte("recovered"))
	got2, trunc2 := b.Drain()
	if got2 != "recovered" || trunc2 {
		t.Fatalf("post-overflow drain: got %q trunc=%v, want recovered false", got2, trunc2)
	}
}

func TestBatch1SearchAndIgnoreEdgeCases(t *testing.T) {
	// 1. readRecord drops unterminated EOF fragment.
	var buf bytes.Buffer
	rec, tooLong, err := readRecord(bufio.NewReader(strings.NewReader("complete\npartial")), '\n', 1024, &buf)
	if err != nil || tooLong || string(rec) != "complete" {
		t.Fatalf("first record = %q tooLong=%v err=%v", rec, tooLong, err)
	}
	rec, tooLong, err = readRecord(bufio.NewReader(strings.NewReader("partial")), '\n', 1024, &buf)
	if err != io.EOF || tooLong || rec != nil {
		t.Fatalf("unterminated EOF record = %q tooLong=%v err=%v, want nil false EOF", rec, tooLong, err)
	}

	// 2. rgFatal ignores truncated trailing stderr line when all preceding lines are (os error ...).
	if rgFatal(rgResult{
		exitCode:        2,
		stderr:          "rg: /a: Permission denied (os error 13)\nrg: /b: Permission deni",
		stderrTruncated: true,
	}) {
		t.Fatal("rgFatal misclassified truncated (os error) stderr as fatal")
	}
	if !rgFatal(rgResult{
		exitCode:        2,
		stderr:          "rg: regex parse error\nrg: /b: Permission deni",
		stderrTruncated: true,
	}) {
		t.Fatal("rgFatal missed real fatal error before truncated tail")
	}

	// 3. grepCollector discards binary matches even when max_results hit before binary `end`.
	g := &grepCollector{maxBytes: 4096, noteReserve: 128, maxResults: 1}
	binOff := int64(42)
	textPath := "bin.dat"
	lineText := "needle\n"
	stop := g.handle(&rgMessage{Type: "begin", Data: struct {
		Path         rgText `json:"path"`
		Lines        rgText `json:"lines"`
		LineNumber   int    `json:"line_number"`
		BinaryOffset *int64 `json:"binary_offset"`
	}{Path: rgText{Text: &textPath}}})
	if stop {
		t.Fatal("unexpected stop on begin")
	}
	stop = g.handle(&rgMessage{Type: "match", Data: struct {
		Path         rgText `json:"path"`
		Lines        rgText `json:"lines"`
		LineNumber   int    `json:"line_number"`
		BinaryOffset *int64 `json:"binary_offset"`
	}{Lines: rgText{Text: &lineText}, LineNumber: 1}})
	if stop {
		t.Fatal("must not stop/flush before file end proves non-binary")
	}
	stop = g.handle(&rgMessage{Type: "end", Data: struct {
		Path         rgText `json:"path"`
		Lines        rgText `json:"lines"`
		LineNumber   int    `json:"line_number"`
		BinaryOffset *int64 `json:"binary_offset"`
	}{BinaryOffset: &binOff}})
	if stop || g.out.Len() != 0 || g.matches != 0 || g.capped || g.overflow {
		t.Fatalf("binary file leaked state: stop=%v out=%q matches=%d capped=%v overflow=%v", stop, g.out.String(), g.matches, g.capped, g.overflow)
	}

	// 4. globFiles depth probe does not starve shallow matches when many deep files exist.
	root := t.TempDir()
	deepDir := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(deepDir, 0700); err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		name := filepath.Join(deepDir, string(rune('a'+i))+".txt")
		if err := os.WriteFile(name, []byte("deep"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "z.txt"), []byte("shallow"), 0600); err != nil {
		t.Fatal(err)
	}
	app := &App{config: &ConfigStore{cfg: Config{
		WorkRoot:          root,
		MaxSearchDepth:    2,
		MaxSearchEntries:  3,
		MaxOutputBytes:    4096,
		CommandTimeoutSec: 10,
	}}}
	got, err := app.globFiles(context.Background(), GlobInput{Pattern: "**/*.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Output, "z.txt") {
		t.Fatalf("shallow match z.txt was starved by deeper probe entries: %q", got.Output)
	}
	if !strings.Contains(got.Output, "[search limit reached]") {
		t.Fatalf("expected depth truncation notice, got %q", got.Output)
	}

	// 5. IgnoreConfig.validate rejects malformed glob syntax.
	for _, bad := range []string{"[unclosed", "{a,b", "a}b", `trailing\`, "line1\nline2"} {
		ig := &IgnoreConfig{CustomPatterns: []string{bad}}
		if err := ig.validate(); err == nil {
			t.Errorf("expected IgnoreConfig.validate to reject %q", bad)
		}
	}
	for _, good := range []string{"*.log", "dist/", "[!a-z]*.tmp", "[]a]*.tmp", "{foo,bar}/**", `escaped\[bracket`, "# comment"} {
		ig := &IgnoreConfig{CustomPatterns: []string{good}}
		if err := ig.validate(); err != nil {
			t.Errorf("IgnoreConfig.validate rejected valid pattern %q: %v", good, err)
		}
	}
}

func TestBatch1AgentInstructionsFixes(t *testing.T) {
	// 1. parseBriefSections("all,identity") expands to all sections.
	got := parseBriefSections("all,identity")
	for _, sec := range briefSections {
		if !got[sec] {
			t.Fatalf("parseBriefSections(\"all,identity\") missing %q: %v", sec, got)
		}
	}

	// 2. Empty skills_root does not swallow bootstrap_files.
	root := t.TempDir()
	bootFile := filepath.Join(root, "BOOT.md")
	if err := os.WriteFile(bootFile, []byte("BOOTSTRAP_SENTINEL\n"), 0600); err != nil {
		t.Fatal(err)
	}
	app := &App{config: &ConfigStore{cfg: Config{
		WorkRoot:       root,
		SkillsRoot:     "",
		BootstrapFiles: []string{bootFile},
		MaxOutputBytes: 4096,
	}}}
	brief := app.buildAgentBrief(parseBriefSections("skills,bootstrap"), 0, "", "")
	if !strings.Contains(brief, "BOOTSTRAP_SENTINEL") {
		t.Fatalf("bootstrap_files swallowed when skills_root is empty:\n%s", brief)
	}

	// 3. writeProjectInstructionsBudgeted evaluates open code fence on the exact truncated prefix.
	projRoot := t.TempDir()
	// Place an opening fence near the cutoff boundary so subtracting len(closer) steps before it.
	prefix := strings.Repeat("x", 180) + "\n```go\n" + strings.Repeat("y", 400) + "\n```\n"
	if err := os.WriteFile(filepath.Join(projRoot, "AGENTS.md"), []byte(prefix), 0600); err != nil {
		t.Fatal(err)
	}
	app2 := &App{config: &ConfigStore{cfg: Config{
		WorkRoot:       projRoot,
		MaxOutputBytes: 4096,
	}}}
	for _, rem := range []int{250, 260, 270, 280, 290, 300, 320, 360} {
		var out strings.Builder
		r := rem
		app2.writeProjectInstructionsBudgeted(&out, app2.config.Get(), &r)
		if hasOpenCodeFence(out.String()) {
			t.Fatalf("budget %d left an unclosed code fence:\n%s", rem, out.String())
		}
	}
}

func TestBatch1ShellArgvStructuredAndValidation(t *testing.T) {
	app, _, _ := testApp(t)
	server := newTestToolsServer(t, app)
	server.AddReceivingMiddleware(app.toolContractsMiddleware)
	cs := contractClient(t, server)
	ctx := context.Background()

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "shell",
		Arguments: map[string]any{"action": "argv", "command": "sh", "args": []string{"-c", "echo hi; exit 3"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatalf("expected IsError for exit 3, got %+v", res)
	}
	obj := contractJSON(t, res.StructuredContent)
	if obj["finished"] != true || obj["exit_code"] != float64(3) {
		t.Fatalf("argv structured receipt missing finished/exit_code: %v", obj)
	}
	assertContractOutput(t, cs, "shell", res)

	// Invalid mode / negative timeout / overflowing timeout must fail cleanly.
	for _, args := range []map[string]any{
		{"action": "exec", "cmd": "true", "mode": "bogus"},
		{"action": "argv", "command": "true", "mode": "shell"},
		{"action": "stdin", "session_id": 1, "mode": "argv"},
		{"action": "exec", "cmd": "true", "timeout_seconds": -1},
		{"action": "argv", "command": "true", "timeout_seconds": -1},
		{"action": "argv", "command": "true", "timeout_seconds": 999999},
	} {
		bad, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "shell", Arguments: args})
		if err != nil || !bad.IsError {
			t.Errorf("expected validation error for %v, got err=%v res=%+v", args, err, bad)
		}
	}

	// Non-executable binary in executable_dirs must surface startup error, not silent exit -1.
	binDir := t.TempDir()
	badBin := filepath.Join(binDir, "badbin")
	if err := os.WriteFile(badBin, []byte("not-an-elf"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := app.config.Get()
	cfg.ExecutableDirs = []string{binDir}
	app.config.mu.Lock()
	app.config.cfg = cfg
	app.config.mu.Unlock()

	_, _, runErr := app.parityRunCommand(ctx, RunCommandInput{Command: "badbin"})
	if runErr == nil {
		t.Fatal("expected process startup error to be returned, not swallowed")
	}
}

func TestBatch1OAuthTokenResourceValidation(t *testing.T) {
	app, srv, _ := oauthLifetimeServer(t, nil)
	base := srv.URL
	cid := oauthLifetimeClientID
	csec := oauthLifetimeClientSecret
	redir := oauthLifetimeRedirectURI
	verifier := strings.Repeat("a", 48)
	challenge := pkceChallengeForVerifier(verifier)

	// Mint code bound to base+"/mcp".
	code := app.oauth.mintCode(cid, redir, challenge, base+"/mcp", []string{"mcp"})

	// Mismatched resource must be rejected with invalid_grant.
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {cid},
		"client_secret": {csec},
		"redirect_uri":  {redir},
		"code_verifier": {verifier},
		"resource":      {base + "/mcp/stateless"},
	}
	resp, err := srv.Client().PostForm(base+"/oauth/token", form)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("mismatched resource status = %d, want 400", resp.StatusCode)
	}
	var errBody map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&errBody)
	if errBody["error"] != "invalid_grant" {
		t.Fatalf("mismatched resource error = %v, want invalid_grant", errBody)
	}

	// Disallowed resource on authorization_code must return invalid_target.
	code2 := app.oauth.mintCode(cid, redir, challenge, base+"/mcp", []string{"mcp"})
	form.Set("code", code2)
	form.Set("resource", "https://evil.example.com/mcp")
	resp2, err := srv.Client().PostForm(base+"/oauth/token", form)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	var errBody2 map[string]string
	_ = json.NewDecoder(resp2.Body).Decode(&errBody2)
	if resp2.StatusCode != http.StatusBadRequest || errBody2["error"] != "invalid_target" {
		t.Fatalf("disallowed auth_code resource = %d %v, want 400 invalid_target", resp2.StatusCode, errBody2)
	}

	// Mint a valid grant and check disallowed resource on refresh_token returns invalid_target.
	_, rt, _, err := app.oauth.issueTokens(cid, []string{"mcp"})
	if err != nil {
		t.Fatal(err)
	}
	rf := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {rt},
		"client_id":     {cid},
		"client_secret": {csec},
		"resource":      {"https://evil.example.com/mcp"},
	}
	resp3, err := srv.Client().PostForm(base+"/oauth/token", rf)
	if err != nil {
		t.Fatal(err)
	}
	defer resp3.Body.Close()
	var errBody3 map[string]string
	_ = json.NewDecoder(resp3.Body).Decode(&errBody3)
	if resp3.StatusCode != http.StatusBadRequest || errBody3["error"] != "invalid_target" {
		t.Fatalf("disallowed refresh resource = %d %v, want 400 invalid_target", resp3.StatusCode, errBody3)
	}
}

func TestBatch1ApplyPatchRejectsTrailingContent(t *testing.T) {
	patch := "*** Begin Patch\n*** Add File: a.txt\n+hello\n*** End Patch\n*** Add File: b.txt\n+sneaky\n*** End Patch"
	if _, err := readCodexPatch(patch); err == nil {
		t.Fatal("expected readCodexPatch to reject trailing content after first *** End Patch")
	}
}
