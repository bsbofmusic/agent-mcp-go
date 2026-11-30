package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestSkill(t *testing.T, root, name, description string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: " + name + "\ndescription: " + description + "\n---\n\n# " + name + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

// Initialization must ship a bounded Skills index (per-entry truncation plus a
// section budget) while brief keeps the complete descriptions.
func TestInitializeInstructionsTrimCatalogButBriefKeepsFullDescriptions(t *testing.T) {
	app, _, _ := testApp(t)
	cfg := app.config.Get()
	if err := os.MkdirAll(cfg.SkillsRoot, 0700); err != nil {
		t.Fatal(err)
	}
	longDescription := strings.Repeat("长", 300)
	names := make([]string, 0, 40)
	for i := 0; i < 40; i++ {
		names = append(names, fmt.Sprintf("owner-%02d", i))
	}
	for _, name := range names {
		writeTestSkill(t, cfg.SkillsRoot, name, longDescription)
	}
	entryBytes, maxBytes := 80, 1024
	if _, err := app.config.Update(SettingsInput{SkillIndexEntryBytes: &entryBytes, SkillIndexMaxBytes: &maxBytes}); err != nil {
		t.Fatal(err)
	}

	compact := app.buildInitializeInstructions()
	full := app.buildAgentInstructions()

	if !strings.Contains(compact, "skills(action=list)") {
		t.Fatal("initialization index does not point at skills(action=list) for full descriptions")
	}
	if !strings.Contains(compact, "…") {
		t.Fatal("initialization index did not truncate long descriptions with an ellipsis")
	}
	if strings.Contains(compact, longDescription) {
		t.Fatal("initialization index kept a full long description")
	}
	if !strings.Contains(compact, "- "+names[0]+" (user)") {
		t.Fatalf("initialization index lost its first skill %s", names[0])
	}
	// The section budget caps described entries, but the name-only spine keeps
	// every Skill routable at cold start: that is the whole point of the tail.
	for _, name := range names {
		if !strings.Contains(compact, "- "+name) {
			t.Fatalf("initialization index lost the name of %s", name)
		}
	}
	if !strings.Contains(compact, "Names only (descriptions omitted for") {
		t.Fatal("initialization index did not emit the name-only spine marker")
	}
	for _, name := range names {
		if !strings.Contains(full, "- "+name+" (user) — "+longDescription+"\n") {
			t.Fatalf("brief context lost the full description of %s", name)
		}
	}
	if len(compact) >= len(full) {
		t.Fatalf("initialization instructions (%d bytes) are not smaller than the full brief (%d bytes)", len(compact), len(full))
	}
	// Skills is now the last section, so the whole tail is the index.
	indexStart := strings.Index(compact, "\n## Available Skills\n\n")
	if indexStart < 0 {
		t.Fatal("initialization index section is missing")
	}
	// Described entries stop at the section budget; the name-only spine is
	// small fixed overhead on top.
	if section := compact[indexStart:]; len(section) > maxBytes+2048 {
		t.Fatalf("initialization Skills section = %d bytes, budget %d plus the name spine", len(section), maxBytes)
	}

}

// Out-of-the-box initialize must describe an absent Skills integration as a
// configuration choice, not as a fault that invites retrying skills(action=list).
func TestInitializeInstructionsDescribeUnconfiguredSkillsAsOptional(t *testing.T) {
	root := t.TempDir()
	cfg := baseTestConfig(t, root, "")
	cfg.SkillsRoot = ""
	app := newTestAppWithConfig(t, cfg)

	for name, text := range map[string]string{
		"initialize": app.buildInitializeInstructions(),
		"brief":      app.buildAgentInstructions(),
	} {
		if !strings.Contains(text, "Skills integration is not configured on this server") {
			t.Fatalf("%s instructions do not report the absent Skills integration as a choice", name)
		}
		if strings.Contains(text, "currently unavailable") || strings.Contains(text, "retrying skills(action=list)") {
			t.Fatalf("%s instructions present the absent Skills integration as a failure", name)
		}
		if strings.Contains(text, "This is a compact index") {
			t.Fatalf("%s instructions still advertise a Skills index that is not served", name)
		}
	}
}
