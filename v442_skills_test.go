package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSkillsTruncationNoticeFitsRemainder(t *testing.T) {
	for _, budget := range []int{0, 5, 111, 185} {
		remaining := budget
		var out, stage strings.Builder
		stage.WriteString(strings.Repeat("茶", 100))
		commitSection(&out, &stage, &remaining)
		if out.Len()+remaining != budget || remaining < 0 || !utf8.ValidString(out.String()) {
			t.Errorf("budget=%d wrote=%d remaining=%d", budget, out.Len(), remaining)
		}
	}
}

func TestSkillPageCountsVisibleEntries(t *testing.T) {
	root := t.TempDir()
	writeSkillFixture(t, root, "alpha", "first")
	writeSkillFixture(t, root, "bravo", strings.Repeat("字", 80))
	writeSkillFixture(t, root, "charlie", "third")
	app := &App{config: &ConfigStore{cfg: Config{SkillsRoot: root, MaxOutputBytes: 100}}}
	for _, limit := range []int{2, 3} {
		page, err := app.listCanonicalSkillsPage("", limit, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Content) > 100 || !utf8.ValidString(page.Content) || !strings.HasPrefix(page.Content, "alpha — first\n[showing 1 of 3 Skills") || !strings.Contains(page.Content, "max_output_bytes") {
			t.Errorf("limit %d, byte-limited page = %q", limit, page.Content)
		}
	}
	page, err := app.listCanonicalSkillsPage("", 2, true)
	if err != nil || page.Content != "alpha\nbravo\n[showing 2 of 3 Skills; raise limit for more]\n" {
		t.Fatalf("compact page lost the count limit: %q, %v", page.Content, err)
	}
}

func TestSkillReadHintsRespectWorkRoot(t *testing.T) {
	work := t.TempDir()
	for _, tc := range []struct {
		name, root string
		inside     bool
	}{
		{"workspace", filepath.Join(work, "skills"), true},
		{"external", t.TempDir(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeSkillFixture(t, tc.root, "guide", "demo")
			writeTreeFixture(t, tc.root, "guide/manual.md", strings.Repeat("x", 1024))
			app := &App{config: &ConfigStore{cfg: Config{SkillsRoots: []string{tc.root}, WorkRoot: work, MaxOutputBytes: 512, MaxSearchEntries: 1, MaxSearchDepth: 3}}}
			_, err := app.readCanonicalSkill(SkillReadInput{Name: "guide", Resource: "manual.md"})
			if err == nil || !strings.Contains(err.Error(), "max_output_bytes") || strings.Contains(err.Error(), "file_transfer") != tc.inside || strings.Contains(err.Error(), "read_file") != tc.inside {
				t.Errorf("oversized line hint = %v", err)
			}
			out, err := app.readCanonicalSkill(SkillReadInput{Name: "guide"})
			if err != nil || !strings.Contains(out.Content, "index incomplete") || strings.Contains(out.Content, "find(") != tc.inside || !tc.inside && !strings.Contains(out.Content, "skills(") {
				t.Errorf("support hint = %q, %v", out.Content, err)
			}
		})
	}
}

func TestSkillSupportIndexLeavesRoomForHint(t *testing.T) {
	root := t.TempDir()
	writeSkillFixture(t, root, "guide", "demo")
	for i := range 48 {
		writeTreeFixture(t, root, fmt.Sprintf("guide/file-%02d.md", i), "")
	}
	cfg := Config{SkillsRoot: root, WorkRoot: t.TempDir(), MaxOutputBytes: 512, MaxSearchEntries: 100, MaxSearchDepth: 3}
	app := &App{config: &ConfigStore{cfg: cfg}}
	out, err := app.readCanonicalSkill(SkillReadInput{Name: "guide"})
	if err != nil || len(out.Content) > cfg.MaxOutputBytes || !containsAll(out.Content, "file-00.md", "index incomplete", "skills(") {
		t.Fatalf("support index %d bytes, %v: %q", len(out.Content), err, out.Content)
	}
}

func TestSkillFingerprintFollowsOpenRoot(t *testing.T) {
	parent := t.TempDir()
	root, moved := filepath.Join(parent, "skills"), filepath.Join(parent, "moved")
	writeSkillFixture(t, root, "guide", "first")
	source, err := openSkillSource(root)
	if err != nil {
		t.Fatal(err)
	}
	defer source.root.Close()
	before, ok := source.statFingerprint()
	if !ok {
		t.Fatal("regular manifest skipped the stat fast path")
	}
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	writeSkillFixture(t, root, "guide", "replacement directory")
	if got, ok := source.statFingerprint(); !ok || got != before {
		t.Fatal("cache key followed the replacement path instead of the open root")
	}
	writeSkillFixture(t, moved, "guide", "edited in place")
	if got, ok := source.statFingerprint(); !ok || got == before {
		t.Fatal("cache key missed a change under the open root")
	}
}

func TestSkillStatFingerprintRejectsLinkedManifest(t *testing.T) {
	root := t.TempDir()
	outside := writeSkillMarkdown(t, "---\ndescription: external\n---\n")
	if err := os.Mkdir(filepath.Join(root, "linked"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "linked", "SKILL.md")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	source, err := openSkillSource(root)
	if err != nil {
		t.Fatal(err)
	}
	defer source.root.Close()
	if _, ok := source.statFingerprint(); ok {
		t.Fatal("linked manifest should bypass the stat fast path")
	}
}

func TestSkillCacheLateRefreshKeepsNewerRoot(t *testing.T) {
	old, current := t.TempDir(), t.TempDir()
	writeSkillFixture(t, old, "guide", "old")
	writeSkillFixture(t, current, "guide", "current")
	app := &App{}
	cache := &app.skillsCache
	// Resume the first request at its cache miss after a different root
	// has already completed discovery. No scheduling assumptions are needed.
	first := cache.sequence.Add(1)
	source, err := openSkillSource(old)
	if err != nil {
		t.Fatal(err)
	}
	defer source.root.Close()
	if _, err := app.canonicalSkillItems([]string{current}); err != nil {
		t.Fatal(err)
	}
	got, err := cache.refresh(first, []string{old}, "", []skillSource{source})
	if err != nil || len(got) != 1 || got[0].Description != "old" {
		t.Fatalf("first request lost its own result: %+v, %v", got, err)
	}
	_, before, _ := app.skillsCacheStats()
	got, err = app.canonicalSkillItems([]string{current})
	_, after, _ := app.skillsCacheStats()
	if err != nil || len(got) != 1 || got[0].Description != "current" || before != after {
		t.Fatalf("late refresh evicted the newer catalog: %+v, %v, parses %d -> %d", got, err, before, after)
	}
}
