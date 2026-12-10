//go:build darwin || windows

package main

import (
	"strings"
	"testing"
)

func TestTier2RipgrepRejectsChangedDirectory(t *testing.T) {
	app, _ := searchApp(t, nil)
	target, err := openRgTarget(app.config.Get(), "", false)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	// Simulate the pathname now naming another directory while the original
	// handle remains open. No process should be started with this path.
	target.absDir = t.TempDir()
	cmd, err := ripgrepCommand(t.Context(), "rg", target, nil, nil)
	if cmd != nil || err == nil || !strings.Contains(err.Error(), "changed before ripgrep launch") {
		t.Fatalf("accepted mismatched working directory: %v, %v", cmd, err)
	}
}
