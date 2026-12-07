package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestV401SettingsNoOpDoesNotRewriteConfig pins the settings contract fixed in
// v4.0.1: an explicit reset=false, a repeated current value, or a semantically
// empty value must not touch config.json or claim "saved and active". A real
// change must still persist.
func TestV401SettingsNoOpDoesNotRewriteConfig(t *testing.T) {
	app, _, _ := testApp(t)
	session := contractClient(t, newTestToolsServer(t, app))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	call := func(args map[string]any) (string, bool) {
		t.Helper()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "settings", Arguments: args})
		if err != nil {
			t.Fatalf("transport error: %v", err)
		}
		if res.IsError {
			return toolText(res), true
		}
		obj := contractJSON(t, res.StructuredContent)
		output, _ := obj["output"].(string)
		return output, false
	}

	cfgPath := app.config.path
	stamp := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(cfgPath, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	noOps := []map[string]any{
		{"reset": false},
		{"max_file_bytes": int64(300 * 1024 * 1024)},
		{"max_output_bytes": 128 * 1024},
		{"annotations_mode": "default"},
		{"bootstrap_files": []string{}},
		{"debug_request_phases": false},
	}
	for _, args := range noOps {
		output, isErr := call(args)
		if isErr || !strings.HasPrefix(output, "no changes:") {
			t.Fatalf("no-op %v = isError=%v %q, want a no-changes receipt", args, isErr, output)
		}
		fi, err := os.Stat(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if !fi.ModTime().Equal(stamp) {
			t.Fatalf("no-op %v rewrote config.json mtime: %s -> %s", args, stamp, fi.ModTime())
		}
		after, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(before) {
			t.Fatalf("no-op %v changed config.json bytes", args)
		}
	}

	// A real value change must still write and report saved.
	output, isErr := call(map[string]any{"max_output_bytes": 256 * 1024})
	if isErr || !strings.HasPrefix(output, "saved and active:") {
		t.Fatalf("real update = isError=%v %q, want saved and active", isErr, output)
	}
	fi, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.ModTime().Equal(stamp) {
		t.Fatal("real update did not rewrite config.json")
	}
}

func TestV401ConfigStoreUpdateWithChange(t *testing.T) {
	app, _, _ := testApp(t)
	reset := false
	if _, changed, err := app.config.UpdateWithChange(SettingsInput{Reset: &reset}); err != nil || changed {
		t.Fatalf("reset=false changed=%v err=%v, want unchanged", changed, err)
	}
	if _, changed, err := app.config.UpdateWithChange(SettingsInput{MaxOutputBytes: testPointer(128 * 1024)}); err != nil || changed {
		t.Fatalf("same max_output_bytes changed=%v err=%v, want unchanged", changed, err)
	}
	if _, changed, err := app.config.UpdateWithChange(SettingsInput{MaxOutputBytes: testPointer(256 * 1024)}); err != nil || !changed {
		t.Fatalf("real max_output_bytes changed=%v err=%v, want changed", changed, err)
	}
}

// TestV401NewAppCleansChunkLedgerOnStartup is the wiring check: newApp must
// hand StateDir to the transfer manager so a stale ledger is recovered before
// the HTTP surface exists.
func TestV401NewAppCleansChunkLedgerOnStartup(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(work, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(state, 0700); err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenPath, []byte(strings.Repeat("t", 48)), 0600); err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(work, chunkStagePrefix+"stale-from-crash")
	if err := os.WriteFile(stage, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	ledgerPath := filepath.Join(state, chunkLedgerFileName)
	raw, err := json.Marshal([]string{stage})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ledgerPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Listen: "127.0.0.1:3100", WorkRoot: work, StateDir: state, TokenFile: tokenPath,
		MaxFileBytes: 300 * 1024 * 1024, MaxOutputBytes: 128 * 1024, CommandTimeoutSec: 60,
	}
	cfgRaw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, cfgRaw, 0600); err != nil {
		t.Fatal(err)
	}
	app, err := newApp(cfgPath)
	if err != nil {
		t.Fatalf("newApp: %v", err)
	}
	defer app.transfers.close()
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Fatalf("startup left stale chunk staging file: %v", err)
	}
	if _, err := os.Stat(ledgerPath); !os.IsNotExist(err) {
		t.Fatalf("startup left chunk ledger: %v", err)
	}
}

// TestV401UploadRejectsTrailingSeparatorAndDirectories covers both prepare-time
// rejections: a target spelled like a directory must fail before Clean can turn
// it into a file name, and an existing directory must fail even with overwrite.
func TestV401UploadRejectsTrailingSeparatorAndDirectories(t *testing.T) {
	a, cs := boundaryApp(t)
	root := a.config.Get().WorkRoot
	prepare := func(path string, overwrite bool) (bool, string) {
		t.Helper()
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "file_transfer", Arguments: map[string]any{
			"action": "prepare", "direction": "upload", "path": path, "overwrite": overwrite,
		}})
		if err != nil {
			t.Fatalf("transport error: %v", err)
		}
		return res.IsError, toolText(res)
	}

	for _, path := range []string{
		filepath.Join(root, "newdir") + "/",
		filepath.Join(root, "nested", "newdir") + string(os.PathSeparator),
		filepath.Join(root, "newdir") + "/.",
		"relative-dir/",
	} {
		isErr, text := prepare(path, true)
		if !isErr {
			t.Fatalf("trailing-separator target %q was accepted", path)
		}
		if !strings.Contains(text, "file") || !strings.Contains(text, "directory") {
			t.Errorf("trailing-separator error %q does not explain file-vs-directory", text)
		}
	}

	dir := filepath.Join(root, "existing-dir")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, overwrite := range []bool{false, true} {
		isErr, text := prepare(dir, overwrite)
		if !isErr {
			t.Fatalf("existing directory accepted with overwrite=%v", overwrite)
		}
		if !strings.Contains(text, "directory") {
			t.Errorf("directory rejection overwrite=%v = %q", overwrite, text)
		}
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Fatalf("existing directory changed by prepare: %v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(root, "newdir")); !os.IsNotExist(err) {
		t.Fatalf("trailing-slash target created a file: %v", err)
	}
	a.transfers.mu.Lock()
	pending := len(a.transfers.tickets)
	a.transfers.mu.Unlock()
	if pending != 0 {
		t.Fatalf("rejected preparations left %d tickets", pending)
	}
}

func v401Chunk(t *testing.T, tm *TransferManager, id string, off, total int64, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPatch, "/transfer/"+id, strings.NewReader(body))
	req.Header.Set("Upload-Offset", strconv.FormatInt(off, 10))
	req.Header.Set("Upload-Length", strconv.FormatInt(total, 10))
	w := httptest.NewRecorder()
	tm.handler(nil).ServeHTTP(w, req)
	return w
}

func v401StagePath(t *testing.T, root string) string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), chunkStagePrefix) && entry.Type().IsRegular() {
			return filepath.Join(root, entry.Name())
		}
	}
	return ""
}

// TestV401ChunkLedgerRecoversOrphansOnRestart proves startup reads only the
// StateDir ledger, removes the recorded regular staging file, clears the
// ledger, and never touches non-prefix files, directories, or symlinks.
func TestV401ChunkLedgerRecoversOrphansOnRestart(t *testing.T) {
	root := t.TempDir()
	state := t.TempDir()
	if err := os.MkdirAll(state, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := Config{WorkRoot: root, StateDir: state, MaxFileBytes: 1 << 20}
	tm := NewTransferManager(state)
	if tm.startupErr != nil {
		t.Fatal(tm.startupErr)
	}
	id, err := tm.prepareWorkspace(cfg, TransferInput{Direction: "upload", Path: filepath.Join(root, "target.bin")})
	if err != nil {
		t.Fatal(err)
	}
	if w := v401Chunk(t, tm, id, 0, 6, "abc"); w.Code != http.StatusOK {
		t.Fatalf("first chunk: %d %s", w.Code, w.Body.String())
	}
	stage := v401StagePath(t, root)
	if stage == "" {
		t.Fatal("no chunk staging file created")
	}
	ledgerPath := filepath.Join(state, chunkLedgerFileName)
	if raw, err := os.ReadFile(ledgerPath); err != nil || !strings.Contains(string(raw), stage) {
		t.Fatalf("ledger missing stage path: %q %v", raw, err)
	}

	// Decoys that a path-safe recovery must never delete.
	keep := filepath.Join(root, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	dirDecoy := filepath.Join(root, ".agent-mcp-chunk-directory")
	if err := os.Mkdir(dirDecoy, 0700); err != nil {
		t.Fatal(err)
	}
	linkDecoy := filepath.Join(root, ".agent-mcp-chunk-link")
	if err := os.Symlink("keep.txt", linkDecoy); err != nil {
		t.Fatal(err)
	}
	realDecoy := filepath.Join(root, ".agent-mcp-chunk-manual")
	if err := os.WriteFile(realDecoy, []byte("manual"), 0600); err != nil {
		t.Fatal(err)
	}
	entries := []string{stage, keep, dirDecoy, linkDecoy, realDecoy, filepath.Join(root, "..", "evil")}
	raw, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ledgerPath, raw, 0600); err != nil {
		t.Fatal(err)
	}

	// Simulate process exit closing only the descriptor while the file remains;
	// release the state lock as process exit would.
	tm.mu.Lock()
	item := tm.tickets[id]
	tm.mu.Unlock()
	_ = item.resource.file.Close()
	tm.close()

	restarted := NewTransferManager(state)
	if restarted.startupErr != nil {
		t.Fatal(restarted.startupErr)
	}
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Fatalf("recorded staging file survived restart: %v", err)
	}
	if _, err := os.Stat(realDecoy); !os.IsNotExist(err) {
		t.Fatalf("prefixed regular orphan survived restart: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("ordinary file deleted by recovery: %v", err)
	}
	if fi, err := os.Stat(dirDecoy); err != nil || !fi.IsDir() {
		t.Fatalf("prefix-named directory deleted by recovery: %v %v", fi, err)
	}
	if fi, err := os.Lstat(linkDecoy); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("prefix-named symlink deleted by recovery: %v %v", fi, err)
	}
	if _, err := os.Stat(ledgerPath); !os.IsNotExist(err) {
		t.Fatalf("ledger not cleared: %v", err)
	}
	restarted.close()
	if again := NewTransferManager(state); again.startupErr != nil {
		t.Fatalf("second recovery is not idempotent: %v", again.startupErr)
	} else {
		again.close()
	}
	tm.forget(id)
}

func TestV401ChunkLedgerRejectsSecondInstance(t *testing.T) {
	state := t.TempDir()
	tm := NewTransferManager(state)
	if tm.startupErr != nil {
		t.Fatal(tm.startupErr)
	}
	second := NewTransferManager(state)
	if second.startupErr == nil || !strings.Contains(second.startupErr.Error(), "in use") {
		t.Fatalf("second instance startupErr = %v, want in-use lock error", second.startupErr)
	}
	tm.close()
	third := NewTransferManager(state)
	if third.startupErr != nil {
		t.Fatalf("lock was not released: %v", third.startupErr)
	}
	third.close()
}

func TestV401ChunkLedgerQuarantinesCorruptManifest(t *testing.T) {
	state := t.TempDir()
	ledgerPath := filepath.Join(state, chunkLedgerFileName)
	if err := os.WriteFile(ledgerPath, []byte("{not-json"), 0600); err != nil {
		t.Fatal(err)
	}
	tm := NewTransferManager(state)
	if tm.startupErr != nil {
		t.Fatalf("corrupt ledger should not block startup: %v", tm.startupErr)
	}
	defer tm.close()
	if _, err := os.Stat(ledgerPath); !os.IsNotExist(err) {
		t.Fatalf("corrupt ledger was not moved aside: %v", err)
	}
	matches, err := filepath.Glob(ledgerPath + ".corrupt-*")
	if err != nil || len(matches) != 1 {
		t.Fatalf("corrupt ledger quarantine files = %v, err=%v", matches, err)
	}
}

// TestV401ChunkLedgerClearsOnCommitAndExpiry pins the normal-path half of the
// ledger contract: both a successful final chunk and a normal ticket expiry
// remove the staging entry/file and leave no ledger behind.
func TestV401ChunkLedgerClearsOnCommitAndExpiry(t *testing.T) {
	t.Run("commit", func(t *testing.T) {
		root := t.TempDir()
		state := t.TempDir()
		cfg := Config{WorkRoot: root, StateDir: state, MaxFileBytes: 1 << 20}
		tm := NewTransferManager(state)
		defer tm.close()
		id, err := tm.prepareWorkspace(cfg, TransferInput{Direction: "upload", Path: filepath.Join(root, "target.bin")})
		if err != nil {
			t.Fatal(err)
		}
		if w := v401Chunk(t, tm, id, 0, 6, "abc"); w.Code != http.StatusOK {
			t.Fatalf("first chunk: %d %s", w.Code, w.Body.String())
		}
		if w := v401Chunk(t, tm, id, 3, 6, "def"); w.Code != http.StatusOK {
			t.Fatalf("final chunk: %d %s", w.Code, w.Body.String())
		}
		if _, err := os.Stat(filepath.Join(state, chunkLedgerFileName)); !os.IsNotExist(err) {
			t.Fatalf("ledger survived commit: %v", err)
		}
		if stage := v401StagePath(t, root); stage != "" {
			t.Fatalf("staging file survived commit: %s", stage)
		}
		if data, err := os.ReadFile(filepath.Join(root, "target.bin")); err != nil || string(data) != "abcdef" {
			t.Fatalf("committed bytes: %q %v", data, err)
		}
	})

	t.Run("expiry", func(t *testing.T) {
		root := t.TempDir()
		state := t.TempDir()
		cfg := Config{WorkRoot: root, StateDir: state, MaxFileBytes: 1 << 20}
		tm := NewTransferManager(state)
		defer tm.close()
		id, err := tm.prepareWorkspace(cfg, TransferInput{Direction: "upload", Path: filepath.Join(root, "target.bin")})
		if err != nil {
			t.Fatal(err)
		}
		if w := v401Chunk(t, tm, id, 0, 6, "abc"); w.Code != http.StatusOK {
			t.Fatalf("first chunk: %d %s", w.Code, w.Body.String())
		}
		stage := v401StagePath(t, root)
		if stage == "" {
			t.Fatal("no staging file")
		}
		tm.mu.Lock()
		item := tm.tickets[id]
		item.expiry = time.Now().Add(-time.Second)
		tm.tickets[id] = item
		tm.mu.Unlock()
		tm.sweepExpired()
		if _, err := os.Stat(stage); !os.IsNotExist(err) {
			t.Fatalf("expired staging file survived: %v", err)
		}
		if _, err := os.Stat(filepath.Join(state, chunkLedgerFileName)); !os.IsNotExist(err) {
			t.Fatalf("ledger survived expiry: %v", err)
		}
	})
}

func TestV401PUTStagingIsTrackedAndCleared(t *testing.T) {
	root := t.TempDir()
	state := t.TempDir()
	cfg := Config{WorkRoot: root, StateDir: state, MaxFileBytes: 1 << 20}
	tm := NewTransferManager(state)
	defer tm.close()
	id, err := tm.prepareWorkspace(cfg, TransferInput{Direction: "upload", Path: filepath.Join(root, "put.bin")})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/transfer/"+id, strings.NewReader("put-body"))
	w := httptest.NewRecorder()
	tm.handler(nil).ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", w.Code, w.Body.String())
	}
	if data, err := os.ReadFile(filepath.Join(root, "put.bin")); err != nil || string(data) != "put-body" {
		t.Fatalf("PUT bytes: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(state, chunkLedgerFileName)); !os.IsNotExist(err) {
		t.Fatalf("PUT left ledger entry: %v", err)
	}
	if stage := v401StagePath(t, root); stage != "" {
		t.Fatalf("PUT left staging file: %s", stage)
	}
}

func TestV401PUTFailureFlushesChunkLedger(t *testing.T) {
	t.Run("body-too-large", func(t *testing.T) {
		root := t.TempDir()
		state := t.TempDir()
		cfg := Config{WorkRoot: root, StateDir: state, MaxFileBytes: 4}
		tm := NewTransferManager(state)
		defer tm.close()
		id, err := tm.prepareWorkspace(cfg, TransferInput{Direction: "upload", Path: filepath.Join(root, "large.bin")})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPut, "/transfer/"+id, strings.NewReader("12345"))
		req.ContentLength = -1 // force the body limit path after staging is created
		w := httptest.NewRecorder()
		tm.handler(nil).ServeHTTP(w, req)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized PUT: %d %s", w.Code, w.Body.String())
		}
		if _, err := os.Stat(filepath.Join(state, chunkLedgerFileName)); !os.IsNotExist(err) {
			t.Fatalf("failed PUT left ledger entry: %v", err)
		}
		tm.mu.Lock()
		resource := tm.tickets[id].resource
		tm.mu.Unlock()
		if resource == nil {
			t.Fatal("failed PUT lost its resource")
		}
		if resource.file != nil || resource.staged != "" || resource.stagedPath != "" {
			t.Fatalf("failed PUT retained resource state: file=%v staged=%q path=%q", resource.file, resource.staged, resource.stagedPath)
		}
		if stage := v401StagePath(t, root); stage != "" {
			t.Fatalf("failed PUT left staging file: %s", stage)
		}
		tm.forget(id)
	})

	t.Run("destination-exists", func(t *testing.T) {
		root := t.TempDir()
		state := t.TempDir()
		cfg := Config{WorkRoot: root, StateDir: state, MaxFileBytes: 1 << 20}
		tm := NewTransferManager(state)
		defer tm.close()
		target := filepath.Join(root, "conflict.bin")
		id, err := tm.prepareWorkspace(cfg, TransferInput{Direction: "upload", Path: target})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("existing"), 0600); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPut, "/transfer/"+id, strings.NewReader("new"))
		w := httptest.NewRecorder()
		tm.handler(nil).ServeHTTP(w, req)
		if w.Code != http.StatusConflict {
			t.Fatalf("conflicting PUT: %d %s", w.Code, w.Body.String())
		}
		if data, err := os.ReadFile(target); err != nil || string(data) != "existing" {
			t.Fatalf("conflicting PUT changed target: %q %v", data, err)
		}
		if _, err := os.Stat(filepath.Join(state, chunkLedgerFileName)); !os.IsNotExist(err) {
			t.Fatalf("conflicting PUT left ledger entry: %v", err)
		}
		tm.mu.Lock()
		resource := tm.tickets[id].resource
		tm.mu.Unlock()
		if resource == nil {
			t.Fatal("conflicting PUT lost its resource")
		}
		if resource.file != nil || resource.staged != "" || resource.stagedPath != "" {
			t.Fatalf("conflicting PUT retained resource state: file=%v staged=%q path=%q", resource.file, resource.staged, resource.stagedPath)
		}
		if stage := v401StagePath(t, root); stage != "" {
			t.Fatalf("conflicting PUT left staging file: %s", stage)
		}
		tm.forget(id)
	})
}

func TestV401CreateChunkStageFailureFlushesLedger(t *testing.T) {
	root := t.TempDir()
	state := t.TempDir()
	parent, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := parent.Close(); err != nil {
		t.Fatal(err)
	}
	tm := NewTransferManager(state)
	defer tm.close()
	item := ticket{path: filepath.Join(root, "target.bin"), resource: &transferResource{parent: parent}}
	if _, _, _, err := tm.createChunkStage(item); err == nil {
		t.Fatal("createChunkStage succeeded with a closed parent, want error")
	}
	if _, err := os.Stat(filepath.Join(state, chunkLedgerFileName)); !os.IsNotExist(err) {
		t.Fatalf("OpenFile failure left ledger entry: %v", err)
	}
	tm.chunkLedger.mu.Lock()
	pending := len(tm.chunkLedger.entries)
	tm.chunkLedger.mu.Unlock()
	if pending != 0 {
		t.Fatalf("OpenFile failure left %d ledger entries", pending)
	}
}
