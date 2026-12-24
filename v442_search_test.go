package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestV442SearchNegativeMaxResults(t *testing.T) {
	app, _ := searchApp(t, nil)
	_, err := app.grepFiles(t.Context(), GrepInput{Pattern: "hit", MaxResults: -1})
	if err == nil || err.Error() != "max_results must be nonnegative" {
		t.Fatalf("wrong search parameter in error: %v", err)
	}
}

func TestV442SearchTrailingContextOverflow(t *testing.T) {
	app, root := searchApp(t, func(c *Config) { c.MaxOutputBytes = 1024 })
	writeTreeFixture(t, root, "a.txt", "hit\n"+strings.Repeat("x", 1024)+"\n")
	out := grep(t, app, GrepInput{Pattern: "hit", Context: 1, MaxResults: 1})
	if !strings.HasPrefix(out, "a.txt:1:hit\n") || !strings.Contains(out, "max_output_bytes") || strings.Contains(out, "max_results") || len(out) > 1024 {
		t.Fatalf("byte overflow while collecting context: %q", out)
	}
}

func TestV442GlobDotSegments(t *testing.T) {
	for pattern, want := range map[string]bool{
		"./**/*.go": false, "src/../*.go": false, "./.github/**/*.yml": true, "**/.env": true,
	} {
		if got := globReachesDot(pattern); got != want {
			t.Errorf("globReachesDot(%q) = %v, want %v", pattern, got, want)
		}
	}
}

func TestV442GlobOversizedPathMarksPartialListing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell as a stand-in for rg")
	}
	bin := t.TempDir()
	// Emit a valid path, then a record too large to create on a real filesystem.
	script := fmt.Sprintf("#!/bin/sh\nprintf 'first.go\\000%%%dd\\000' 0\n", rgPathRecordMax+1)
	if err := os.WriteFile(filepath.Join(bin, "rg"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	app, _ := searchApp(t, nil)
	if got := glob(t, app, GlobInput{Pattern: "**"}); got != "first.go\n[search limit reached]\n" {
		t.Fatalf("partial file listing: %.100q", got)
	}
}
