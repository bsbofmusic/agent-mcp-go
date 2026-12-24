package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestV440Tools(t *testing.T) {
	_, srv, token := testApp(t)
	tools := registeredTools(t, srv, token)
	raw, err := json.Marshal(tools)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("tools/list array: %d bytes", len(raw))
	if !strings.Contains(toolByName(t, tools, "settings")["description"].(string), "sections=config") {
		t.Error("settings lacks dynamic help entry")
	}
}

func TestV440Search(t *testing.T) {
	app, _, _ := testApp(t)
	cs := contractToolsClient(t, app)
	root := app.config.Get().WorkRoot
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("before\n"+strings.Repeat("needle\n", 30)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	args := map[string]any{"path": root, "pattern": "needle"}
	search := func() string { return toolText(callTool(t, cs, "search", args)) }
	if s := search(); strings.Count(s, ":needle") != 50 || !strings.Contains(s, "max_results") || strings.Contains(s, "max_output_bytes") {
		t.Errorf("default results: %d", strings.Count(s, ":needle"))
	}
	args["max_results"] = 0
	if s := search(); strings.Count(s, ":needle") != 60 {
		t.Errorf("explicit zero: %d", strings.Count(s, ":needle"))
	}
	args["grouped"] = true
	args["context"] = 1
	if s := search(); strings.Count(s, ".txt\n") != 2 || strings.Count(s, ":needle") != 60 || !strings.Contains(s, "a.txt\n1-before\n2:needle") {
		t.Errorf("grouped: %.150s", s)
	}
}

func TestV440Diagnostics(t *testing.T) {
	for _, err := range []error{context.DeadlineExceeded, context.Canceled} {
		msg := safeConfiguredMCPError(fmt.Errorf("private: %w", err)).Error()
		if strings.Contains(msg, "private") || !strings.Contains(msg, moduleErrorKind(err)) {
			t.Error(msg)
		}
	}
	app, _, _ := testApp(t)
	cfg := app.config.Get()
	cfg.BootstrapFiles = []string{filepath.Join(cfg.WorkRoot, "missing")}
	var b strings.Builder
	app.appendBootstrapFiles(&b, cfg)
	if !strings.Contains(b.String(), "real path") {
		t.Error(b.String())
	}
}
