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
	full := app.buildAgentBrief(parseBriefSections("all"), 0, "")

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
		"brief":      app.buildAgentBrief(parseBriefSections("all"), 0, ""),
	} {
		if !strings.Contains(text, "Skills integration is not configured on this server") {
			t.Fatalf("%s instructions do not report the absent Skills integration as a choice", name)
		}
		// The notice may mention skills(action=list) — it says the opposite of
		// retrying it ("rather than retrying skills(action=list)"), so the
		// forbidden shape is an explicit invitation to retry, not the name.
		if strings.Contains(text, "currently unavailable") || strings.Contains(text, "use skills(action=list) to retry") {
			t.Fatalf("%s instructions present the absent Skills integration as a failure", name)
		}
		if strings.Contains(text, "This is a compact index") {
			t.Fatalf("%s instructions still advertise a Skills index that is not served", name)
		}
	}
}

// TestInitializeSkillsSpineAndOrder pins the cold-start ordering rule: a host
// that truncates the tail of the instructions must lose Skill names, never the
// project rules, so the Skills index has to be the last section.
func TestInitializeSkillsSpineAndOrder(t *testing.T) {
	app, _, _ := testApp(t)
	cfg := app.config.Get()
	if err := os.MkdirAll(cfg.SkillsRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.WorkRoot, "AGENTS.md"), []byte("PROJECT_RULE_MARKER"), 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 60; i++ {
		writeTestSkill(t, cfg.SkillsRoot, fmt.Sprintf("owner-%02d", i), strings.Repeat("长描述", 40))
	}
	entry, section := 120, 2048
	if _, err := app.config.Update(SettingsInput{SkillIndexEntryBytes: &entry, SkillIndexMaxBytes: &section}); err != nil {
		t.Fatal(err)
	}
	instructions := app.buildInitializeInstructions()
	if !strings.Contains(instructions, "PROJECT_RULE_MARKER") {
		t.Fatal("project rules are missing from initialize")
	}
	if !strings.Contains(instructions, "Names only (descriptions omitted for") {
		t.Fatalf("the name-only spine is missing: %d bytes", len(instructions))
	}
	if !strings.Contains(instructions, "skills(action=list)") {
		t.Fatal("the omission notice does not point at skills(action=list)")
	}
	if strings.Index(instructions, "## Project instructions") > strings.Index(instructions, "## Available Skills") {
		t.Fatal("project instructions must precede the Skills index")
	}
}

// TestInitializeMaxBytesCeiling pins the single hard ceiling: one budget covers
// identity, project rules, bootstrap context and the Skills index together.
func TestInitializeMaxBytesCeiling(t *testing.T) {
	app, _, _ := testApp(t)
	cfg := app.config.Get()
	if err := os.MkdirAll(cfg.SkillsRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.WorkRoot, "AGENTS.md"), []byte("PROJECT_RULE_MARKER"), 0600); err != nil {
		t.Fatal(err)
	}
	bootstrap := filepath.Join(cfg.WorkRoot, "boot.md")
	if err := os.WriteFile(bootstrap, []byte(strings.Repeat("B", 40000)), 0600); err != nil {
		t.Fatal(err)
	}
	ceiling := 16 << 10
	if _, err := app.config.Update(SettingsInput{InitializeMaxBytes: &ceiling, BootstrapFiles: &[]string{bootstrap}}); err != nil {
		t.Fatal(err)
	}
	instructions := app.buildInitializeInstructions()
	if len(instructions) > ceiling {
		t.Fatalf("initialize instructions = %d bytes, ceiling %d", len(instructions), ceiling)
	}
	if !strings.Contains(instructions, "## Bootstrap context") {
		t.Error("bootstrap context was dropped instead of budgeted")
	}
}

// TestInitializeCeilingChargesBootstrap is the regression that the earlier
// ceiling test tolerated: bootstrap used to swap the shared budget pointer for
// its own, so it spent up to its own max_output_bytes over the ceiling and the
// Skills spine was then silently swallowed. The ceiling is now exact.
func TestInitializeCeilingChargesBootstrap(t *testing.T) {
	for _, size := range []int{1024, 4096, 20000} {
		app, _, _ := testApp(t)
		cfg := app.config.Get()
		if err := os.MkdirAll(cfg.SkillsRoot, 0700); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 40; i++ {
			writeTestSkill(t, cfg.SkillsRoot, fmt.Sprintf("skill-%02d", i), strings.Repeat("描述文字", 30))
		}
		bootstrap := filepath.Join(cfg.WorkRoot, "boot.md")
		if err := os.WriteFile(bootstrap, []byte(strings.Repeat("B", size)), 0600); err != nil {
			t.Fatal(err)
		}
		ceiling := 16384
		if _, err := app.config.Update(SettingsInput{InitializeMaxBytes: &ceiling, BootstrapFiles: &[]string{bootstrap}}); err != nil {
			t.Fatal(err)
		}
		instructions := app.buildInitializeInstructions()
		if len(instructions) > ceiling {
			t.Fatalf("bootstrap=%d: instructions %d bytes exceed ceiling %d", size, len(instructions), ceiling)
		}
		// Whatever fits, the payload must not end inside a half-written entry
		// with no explanation: either every Skill is present or the omission is
		// stated.
		if !strings.Contains(instructions, "Skill names omitted") && !strings.Contains(instructions, "skill-39") {
			t.Fatalf("bootstrap=%d: Skills section ended without a name spine or an omission notice: %q", size, tailText(instructions, 200))
		}
	}
}

// tailText is a local helper so these tests do not depend on a helper that
// another lane might move.
func tailText(text string, n int) string {
	if len(text) <= n {
		return text
	}
	return text[len(text)-n:]
}
