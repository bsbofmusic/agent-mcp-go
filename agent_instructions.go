package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The native client sees bootstrap context (e.g. AGENTS.md), live environment,
// project rules, and the Skills catalogue at MCP initialization, before it
// decides which tool to call.
// Do not copy a second Skills registry or load SKILL.md bodies into the prompt.

// skillsNotConfiguredNotice states an intentional deployment choice. It must not
// read as a failure: an empty skills_root is either configured by the operator
// or left unset on purpose, and the file, shell and Git tools work without it.
const skillsNotConfiguredNotice = "Skills integration is not configured on this server, so no Skill catalogue is served here. This is a configuration choice, not a fault: the file, shell and Git tools work without it. Continue with those tools rather than retrying skills(action=list).\n"

// Refresh only the response owned by this request; the shared SDK server and
// its registered tools stay unchanged across concurrent client connections.
// Initialization gets the compact Skills index so the handshake stays small;
// brief still renders every full description.
func (a *App) refreshInstructionsMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		result, err := next(ctx, method, req)
		if err != nil {
			return result, err
		}
		switch response := result.(type) {
		case *mcp.InitializeResult:
			if response != nil {
				copy := *response
				copy.Instructions = a.buildInitializeInstructions()
				return &copy, nil
			}
		case *mcp.DiscoverResult:
			if response != nil {
				copy := *response
				copy.Instructions = a.buildInitializeInstructions()
				return &copy, nil
			}
		}
		return result, nil
	}
}

// briefSections is the addressable set of brief document sections.
var briefSections = []string{"identity", "skills", "project", "bootstrap"}

// briefSectionNames is every section brief(sections=...) accepts, besides
// "all" (the four document sections above). config and time are rendered on
// their own, so each must be requested alone.
var (
	briefStandaloneSections = []string{"config", "time"}
	briefSectionNames       = slices.Concat(briefSections, briefStandaloneSections)
)

func selectBriefSections(raw string) (map[string]bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "identity,project"
	}
	seen := map[string]bool{}
	for part := range strings.SplitSeq(strings.ToLower(raw), ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if part != "all" && !slices.Contains(briefSectionNames, part) {
			return nil, fmt.Errorf("brief sections: unknown section %q; legal values are %s, or all", part, strings.Join(briefSectionNames, ", "))
		}
		seen[part] = true
	}
	if len(seen) == 0 {
		return nil, fmt.Errorf("brief sections %q names no section; legal values are %s, or all", raw, strings.Join(briefSectionNames, ", "))
	}
	if len(seen) > 1 {
		for _, name := range briefStandaloneSections {
			if seen[name] {
				return nil, fmt.Errorf("brief sections: %s must be requested alone, got %q", name, raw)
			}
		}
	}
	if seen["all"] {
		delete(seen, "all")
		for _, name := range briefSections {
			seen[name] = true
		}
	}
	return seen, nil
}

// capBriefBytes enforces max_bytes on the whole rendered brief. A longer
// response is cut on a UTF-8 boundary and ends with a marker that fits inside
// the same budget; a budget smaller than the marker gets the cut text alone.
func capBriefBytes(text string, maxBytes int) string {
	if maxBytes <= 0 || len(text) <= maxBytes {
		return text
	}
	marker := fmt.Sprintf("\n[brief truncated to max_bytes=%d]\n", maxBytes)
	if len(marker) > maxBytes {
		clipped, _ := truncateUTF8(text, maxBytes)
		return clipped
	}
	clipped, _ := truncateUTF8(text, maxBytes-len(marker))
	return clipped + marker
}

// loadSkillsCatalog returns either the live Skills list or a status/fallback
// notice ready to write into the Skills section.
func (a *App) loadSkillsCatalog(cfg Config) ([]SkillInfo, string) {
	roots := cfg.effectiveSkillsRoots()
	if len(roots) == 0 {
		return nil, skillsNotConfiguredNotice
	}
	skills, err := a.canonicalSkillItems(roots)
	switch {
	case err != nil:
		return nil, "Configured Skills roots could not be read; use skills(action=list) to confirm the current state.\n"
	case len(skills) == 0:
		return nil, "No Skills found; use skills(action=list) when a matching owner is expected.\n"
	default:
		return skills, ""
	}
}

func formatSkillEntry(sk SkillInfo, entryLimit int) string {
	desc := sk.Description
	if entryLimit > 0 {
		desc = truncateSkillDescriptionBytes(desc, entryLimit)
	}
	return fmt.Sprintf("- %s (user) — %s\n", sk.Name, desc)
}

// buildAgentBrief renders the on-demand brief. sections selects which blocks
// are included, and maxBytes > 0 is the byte budget of the whole response (the
// Skills block gets what the earlier sections and its own title leave; <=0
// bounds the Skills block by max_output_bytes). The caller still applies
// capBriefBytes, because the sections before the Skills block are not budgeted
// themselves.
func (a *App) buildAgentBrief(sections map[string]bool, maxBytes int, directory string) string {
	cfg := a.config.Get()
	var out strings.Builder
	if sections["identity"] {
		writeInstructionsPreamble(&out, cfg)
	}
	if sections["project"] {
		a.writeProjectInstructionsAt(&out, cfg, directory, nil)
	}
	if sections["skills"] {
		out.WriteString("\n## Available Skills\n\n")
		skills, noticeText := a.loadSkillsCatalog(cfg)
		if noticeText != "" {
			out.WriteString(noticeText)
		} else {
			budget := cfg.MaxOutputBytes
			if maxBytes > 0 {
				// Everything already written, this section's title included, is
				// charged against the caller's budget first.
				budget = maxBytes - out.Len()
			}
			total := len(skills)
			budgetNotice := func(included int) string {
				return fmt.Sprintf("- [Catalogue preview: %d of %d; byte budget reached; call skills(action=list) for the complete inventory.]\n", included, total)
			}
			// The notice is part of the budget too: its widest form is reserved
			// before every entry except the last, so a cut catalogue can always
			// say that it was cut.
			reserve := len(budgetNotice(total))
			totalBytes, included := 0, 0
			for i, sk := range skills {
				entry := formatSkillEntry(sk, 0)
				need := len(entry)
				if i < total-1 {
					need += reserve
				}
				if totalBytes+need > budget {
					break
				}
				out.WriteString(entry)
				totalBytes += len(entry)
				included++
			}
			if included < total {
				var spine strings.Builder
				for _, sk := range skills[included:] {
					spine.WriteString("- " + sk.Name + "\n")
				}
				spineNotice := fmt.Sprintf("- [Catalogue preview: %d of %d described; remaining names listed above. Call skills(action=list) for full descriptions.]\n", included, total)
				if totalBytes+spine.Len()+len(spineNotice) <= budget {
					out.WriteString(spine.String())
					out.WriteString(spineNotice)
				} else {
					out.WriteString(budgetNotice(included))
				}
			}
		}
	}
	// Bootstrap stays last: a truncated file can leave a Markdown fence open,
	// and the brief is a single document a host may render verbatim.
	if sections["bootstrap"] && len(cfg.BootstrapFiles) > 0 {
		a.appendBootstrapFiles(&out, cfg)
	}
	return strings.TrimLeft(out.String(), "\n")
}

// buildInitializeInstructions renders the initialize/discover instructions.
//
// Order is inverted-pyramid on purpose: bootstrap context (e.g. AGENTS.md)
// leads, followed by live environment, project rules, and the Skills index
// last. A host with a tight instruction ceiling (such as Gemini Web's 2,048-
// character cap) then keeps the user's core rules and environment intact.
//
// The whole payload shares one hard ceiling (initialize_max_bytes). Each
// section stops inside the shared remainder and prints its own marker, and the
// Skills section always keeps a name-only "spine" for every Skill it could not
// describe, so no owner is invisible at cold start.
func (a *App) buildInitializeInstructions() string {
	cfg := a.config.Get()
	remaining := cfg.InitializeMaxBytes
	if remaining <= 0 {
		remaining = 64 * 1024
	}
	var out strings.Builder
	out.Grow(min(remaining, 64*1024))

	var env strings.Builder
	writeInstructionsPreamble(&env, cfg)
	envText := env.String()

	// Keep a tail for Environment, project rules, and the Skills notice so
	// bootstrap files cannot consume the last byte.
	tail := min(len(envText)+skillsNoticeReserve+256, max(0, remaining))
	if len(cfg.BootstrapFiles) > 0 {
		a.appendBootstrapFilesBudgeted(&out, cfg, &remaining, true, tail)
	}
	if out.Len() > 0 {
		out.WriteString("\n")
		remaining--
	}
	out.WriteString(envText)
	remaining -= len(envText)

	a.writeProjectInstructionsAt(&out, cfg, "", &remaining)
	a.writeSkillsIndex(&out, cfg, &remaining)

	// The fixed environment block alone can exceed a tiny configured ceiling; it
	// is never cut, so report the overflow instead of silently trimming it.
	if remaining < 0 {
		return strings.TrimLeft(out.String(), "\n") + "\n[initialize instructions exceed initialize_max_bytes; raise the setting.]\n"
	}
	return strings.TrimLeft(out.String(), "\n")
}

// writeSkillsIndex appends the compact Skills index: described entries capped by
// skill_index_max_bytes, then a name-only tail for every remaining Skill.
func (a *App) writeSkillsIndex(out *strings.Builder, cfg Config, remaining *int) {
	entryLimit := cfg.SkillIndexEntryBytes
	if entryLimit <= 0 {
		entryLimit = 160
	}
	sectionLimit := cfg.SkillIndexMaxBytes
	if sectionLimit <= 0 {
		sectionLimit = 24000
	}
	// Stage the whole section against a local copy of the shared remainder,
	// then commit it with a guaranteed notice. Writing straight into `out`
	// would let a tight ceiling drop the omission marker itself, which is the
	// one thing that must never disappear.
	budget := *remaining
	stage := &strings.Builder{}
	if !appendBounded(stage, "\n## Available Skills\n\n", &budget) {
		// Not even the heading fits. Say so in the reserved tail instead of
		// ending the document with a silently missing section.
		publishSkillsNotice(out, remaining)
		return
	}
	skills, noticeText := a.loadSkillsCatalog(cfg)
	if noticeText != "" {
		appendBounded(stage, noticeText, &budget)
		commitSection(out, stage, remaining)
		return
	}
	// Names are the routing key, so their cost is reserved before any
	// description is written. Without that reservation a long description can
	// consume the remainder and the name-only spine is dropped silently, which
	// is exactly the blind spot this index exists to remove.
	names := make([]string, len(skills))
	remainingNameBytes := 0
	for i, sk := range skills {
		names[i] = "- " + sk.Name + "\n"
		remainingNameBytes += len(names[i])
	}
	const spineHeaderBudget, spineNoticeBudget = 96, 160
	// The prose note is only affordable when a name can follow it. Otherwise
	// the section would spend its bytes explaining a list it could not print.
	note := "Compact index: descriptions are shortened and the list is capped, but every Skill name is present. Call skills(action=list) for full descriptions and skills(action=read) for a body.\n\n"
	if budget-len(note) >= len(names[0])+spineHeaderBudget+spineNoticeBudget {
		appendBounded(stage, note, &budget)
	}
	var section strings.Builder
	used, included := 0, 0
	for _, sk := range skills {
		entry := formatSkillEntry(sk, entryLimit)
		// Reserve the names that are still to come plus their header and the
		// omission notice, so the section can never end on a half entry with
		// no explanation of what is missing.
		// Charge against what the staged section has actually spent, not the
		// running total alone: the two limits (section bytes and the shared
		// remainder) must both hold for every entry.
		if used+len(entry) > sectionLimit ||
			budget-used-len(entry) < remainingNameBytes+spineHeaderBudget+spineNoticeBudget {
			break
		}
		section.WriteString(entry)
		used += len(entry)
		remainingNameBytes -= len(names[included])
		included++
	}
	appendBounded(stage, section.String(), &budget)

	if included < len(skills) {
		header := fmt.Sprintf("\nNames only (descriptions omitted for %d of %d Skills):\n", len(skills)-included, len(skills))
		notice := fmt.Sprintf("[%d of %d Skill names omitted; raise initialize_max_bytes or call skills(action=list).]\n", len(skills)-included, len(skills))
		// Header and notice are charged before any name: a spine without its
		// header reads like a broken list, and a spine without its notice
		// reads like a complete catalogue.
		if !appendBounded(stage, header, &budget) {
			publishSkillsNotice(out, remaining)
			return
		}
		spineBudget := budget - len(notice)
		omitted := 0
		var spine strings.Builder
		for _, line := range names[included:] {
			if spineBudget < len(line) {
				omitted++
				continue
			}
			spine.WriteString(line)
			spineBudget -= len(line)
		}
		appendBounded(stage, spine.String(), &budget)
		if omitted > 0 {
			notice = fmt.Sprintf("[%d of %d Skill names omitted; raise initialize_max_bytes or call skills(action=list).]\n", omitted, len(skills))
		} else {
			notice = ""
		}
		if notice != "" && !appendBounded(stage, notice, &budget) {
			commitSection(out, stage, remaining)
			return
		}
	}
	commitSection(out, stage, remaining)
}

// commitSection moves a staged section into the document, keeping a truncation
// notice if it does not fit the shared remainder.
func commitSection(out *strings.Builder, stage *strings.Builder, remaining *int) {
	text := stage.String()
	if len(text) <= *remaining {
		out.WriteString(text)
		*remaining -= len(text)
		return
	}
	const notice = "\n[Skills index truncated to fit initialize_max_bytes; call skills(action=list) for the complete inventory.]\n"
	clipped, _ := truncateUTF8(text, *remaining-len(notice))
	out.WriteString(clipped)
	*remaining -= len(clipped)
	appendBounded(out, notice, remaining)
}

// skillsNoticeReserve is the byte tail kept for the Skills omission notice.
const skillsNoticeReserve = 200

const skillsOmittedNotice = "\n[Skills index omitted: initialize_max_bytes was exhausted before the catalogue; call skills(action=list) for the complete inventory.]\n"

// publishSkillsNotice writes the omission notice into whatever budget is left.
func publishSkillsNotice(out *strings.Builder, remaining *int) {
	if *remaining <= 0 {
		return
	}
	appendBounded(out, skillsOmittedNotice, remaining)
}

// writeInstructionsPreamble writes the live environment section.
func writeInstructionsPreamble(out *strings.Builder, cfg Config) {
	fmt.Fprintf(out, "## Environment\n\n- Platform: %s/%s\n- Work root: %s\n- Default working directory: %s\n- Shell: %s (%s)\n- Commands run with the OS permissions of the account running this server.\n",
		runtime.GOOS, runtime.GOARCH, cfg.WorkRoot, cfg.defaultWorkdir(), defaultExecShell(), executionShellLanguage)
	fmt.Fprintf(out, "- Executable search path: %s\n- Use command -v <name> in the server's Shell to check executable availability.\n", executionPath(cfg))
}

// writeProjectInstructionsAt appends the selected project rules for directory. When
// remaining is nil (on-demand brief), the section uses its own MaxOutputBytes
// cap; when remaining is non-nil (initialize), it writes inside the caller's
// shared ceiling with code-fence protection and tail reservation for later
// sections.
func (a *App) writeProjectInstructionsAt(out *strings.Builder, cfg Config, directory string, remaining *int) {
	doc, err := a.projectDocAt(directory)
	if err != nil {
		msg := "\n## Project instructions\n\n(Project rules could not be read. Treat them as unavailable.)\n"
		if remaining == nil && strings.TrimSpace(directory) != "" {
			msg = "\n## Project instructions\n\n(could not read project rules: " + err.Error() + ")\n"
		}
		targetRem := remaining
		if targetRem == nil {
			local := cfg.MaxOutputBytes
			if local <= 0 {
				local = 512 * 1024
			}
			targetRem = &local
		}
		appendBounded(out, msg, targetRem)
		return
	}
	if len(doc.Files) == 0 && len(doc.unavailable) == 0 {
		if remaining == nil {
			out.WriteString("\n[No project instructions found.]\n")
		}
		return
	}
	const notice = "\n[Project instructions truncated; call brief(sections=project) or read_file.]"
	var names []string
	for _, file := range doc.Files {
		name := filepath.Base(file.Path)
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	header := "\n## Project instructions"
	if len(names) > 0 {
		header += " (" + strings.Join(names, ", ") + ")"
	}
	header += "\n\n"
	body := sanitizeUTF8Bytes([]byte(doc.Content))
	if n := len(doc.unavailable); n > 0 {
		// Keep initialization compact. On demand, list individual paths if
		// they fit without displacing the rules we could actually read.
		var notices strings.Builder
		if remaining == nil {
			for _, path := range doc.unavailable {
				fmt.Fprintf(&notices, "[Project instructions unavailable at %q]\n", path)
				if len(header)+notices.Len()+len(body) > cfg.MaxOutputBytes {
					notices.Reset()
					break
				}
			}
		}
		if notices.Len() == 0 {
			fmt.Fprintf(&notices, "[Project instructions unavailable in %d location(s)]\n", n)
		}
		body = notices.String() + body
	}
	truncatedNotice := false
	for _, file := range doc.Files {
		if file.Truncated {
			truncatedNotice = true
			break
		}
	}
	if remaining == nil {
		local := cfg.MaxOutputBytes
		if local <= 0 {
			local = 512 * 1024
		}
		if !appendBounded(out, header, &local) {
			return
		}
		if len(body) > local || (truncatedNotice && len(body)+len(notice) > local) {
			body, _ = truncateWithFenceGuard(body, local, len(notice), false)
			truncatedNotice = true
		}
		appendBounded(out, body, &local)
		if truncatedNotice {
			appendBounded(out, notice, &local)
		}
		return
	}
	// Reserve this section's own notice and the Skills section's one-line
	// notice, so project rules can never eat the whole document and leave the
	// catalogue silently missing.
	tailForLater := min(skillsNoticeReserve, max(0, *remaining/4))
	budget := max(0, *remaining-tailForLater)
	stage := &strings.Builder{}
	stageBudget := budget
	if !appendBounded(stage, header, &stageBudget) {
		publishSkillsNotice(out, remaining)
		return
	}
	closer := ""
	if len(body) > stageBudget || (truncatedNotice && len(body)+len(notice) > stageBudget) {
		body, closer = truncateWithFenceGuard(body, stageBudget, len(notice), true)
		truncatedNotice = true
	}
	appendBounded(stage, body, &stageBudget)
	if closer != "" {
		appendBounded(stage, closer, &stageBudget)
	}
	if truncatedNotice {
		appendBounded(stage, notice, &stageBudget)
	}
	text := stage.String()
	if len(text) > *remaining {
		text, _ = truncateUTF8(text, max(0, *remaining))
	}
	out.WriteString(text)
	*remaining -= len(text)
}

// truncateWithFenceGuard trims body to leave room for a trailing notice and,
// when guardFence is true and the exact trimmed prefix ends inside an open
// Markdown code fence, reserves room for a closing fence evaluated on the
// final prefix.
func truncateWithFenceGuard(body string, budget, noticeLen int, guardFence bool) (string, string) {
	keep := max(0, budget-noticeLen)
	kept, _ := truncateUTF8(body, keep)
	if guardFence && hasOpenCodeFence(kept) {
		const closer = "\n```\n"
		keepClosed := max(0, budget-noticeLen-len(closer))
		keptClosed, _ := truncateUTF8(body, keepClosed)
		if hasOpenCodeFence(keptClosed) {
			return keptClosed, closer
		}
		return keptClosed, ""
	}
	return kept, ""
}

// truncateSkillDescriptionBytes caps a Skill description at limit bytes and
// appends an ellipsis when it was shortened.
func truncateSkillDescriptionBytes(description string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(description) <= limit {
		return description
	}
	cut := limit - len("…")
	if cut <= 0 {
		cut = limit
	}
	clipped, _ := truncateUTF8(description, cut)
	return clipped + "…"
}

// appendBootstrapFiles inlines the configured bootstrap_files into the brief
// under a shared max_output_bytes budget. Containment and symlink safety come
// from openWorkspaceFile, so this stays one os.Root implementation instead of
// a second confinement code path.
func (a *App) appendBootstrapFiles(out *strings.Builder, cfg Config) {
	remaining := cfg.MaxOutputBytes
	if remaining <= 0 {
		remaining = 512 * 1024
	}
	a.appendBootstrapFilesBudgeted(out, cfg, &remaining, false, 0)
}

// appendBootstrapFilesBudgeted inlines bootstrap_files inside the caller's
// remaining initialize budget. Bootstrap context precedes the Skills index, so
// a host that cuts the tail of instructions loses catalogue names instead of
// the identity and preference files.
func (a *App) appendBootstrapFilesBudgeted(out *strings.Builder, cfg Config, remaining *int, guardFence bool, reserve int) {
	sectionBudget := cfg.MaxOutputBytes
	if sectionBudget <= 0 {
		sectionBudget = 512 * 1024
	}
	if *remaining-reserve < sectionBudget {
		sectionBudget = max(0, *remaining-reserve)
	}
	// Callers own the shared remainder. Bootstrap is capped at its own
	// sectionBudget but must still charge what it spends back to the caller,
	// or the later Skills section believes the whole ceiling is still free.
	shared := remaining
	sectionRemaining := sectionBudget
	remaining = &sectionRemaining
	defer func() { *shared -= (sectionBudget - sectionRemaining) }()
	var section strings.Builder
	const truncation = "\n[Bootstrap file truncated; call read_file for full content.]\n"
	if !appendBounded(&section, "\n\n## Bootstrap context\n", remaining) {
		out.WriteString(section.String())
		return
	}
	for _, rawPath := range cfg.BootstrapFiles {
		if *remaining <= 0 {
			break
		}
		resolved, err := resolveConfigPath(cfg, rawPath)
		if err != nil {
			continue
		}
		if !appendBounded(&section, "\n### "+resolved+"\n", remaining) {
			break
		}
		f, err := openWorkspaceFile(cfg, resolved)
		if err != nil {
			appendBounded(&section, fmt.Sprintf("(unavailable: %v; check the real path under work_root or use a contained relative symlink)\n", err), remaining)
			continue
		}
		fi, statErr := f.Stat()
		if statErr != nil || !fi.Mode().IsRegular() {
			_ = f.Close()
			appendBounded(&section, "(unavailable: could not confirm a regular file)\n", remaining)
			continue
		}
		body, truncated, readErr := readNormalizedBootstrap(f, *remaining)
		_ = f.Close()
		if readErr != nil {
			appendBounded(&section, fmt.Sprintf("(unavailable: %v)\n", readErr), remaining)
			continue
		}
		if truncated {
			// Reserve the notice before cutting the body, so the section never
			// overspends the caller's budget by the length of the marker.
			body, closer := truncateWithFenceGuard(body, *remaining, len(truncation), guardFence)
			appendBounded(&section, body, remaining)
			if closer != "" {
				appendBounded(&section, closer, remaining)
			}
			appendBounded(&section, truncation, remaining)
			break
		}
		if !appendBounded(&section, body, remaining) || !appendBounded(&section, "\n", remaining) {
			break
		}
	}
	out.WriteString(section.String())
}

// hasOpenCodeFence reports whether text ends inside an unterminated ``` fence.
func hasOpenCodeFence(text string) bool {
	count := 0
	for rest := text; ; {
		index := strings.Index(rest, "```")
		if index < 0 {
			break
		}
		count++
		rest = rest[index+3:]
	}
	return count%2 == 1
}

// readNormalizedBootstrap reads enough lookahead to decode any rune starting
// within the byte limit, then normalizes invalid UTF-8 bytes and reports
// whether the normalized output exceeded limit.
func readNormalizedBootstrap(r io.Reader, limit int) (body string, truncated bool, err error) {
	data, err := io.ReadAll(io.LimitReader(r, int64(limit)+utf8.UTFMax))
	if err != nil {
		return "", false, err
	}
	clean := sanitizeUTF8Bytes(data)
	clipped, cut := truncateUTF8(clean, limit)
	return clipped, cut || len(data) == limit+utf8.UTFMax, nil
}

// sanitizeUTF8Bytes replaces each invalid byte with a separate U+FFFD rune.
func sanitizeUTF8Bytes(data []byte) string {
	if utf8.Valid(data) {
		return string(data)
	}
	var b strings.Builder
	for len(data) > 0 {
		r, size := utf8.DecodeRune(data)
		if r == utf8.RuneError && size == 1 {
			b.WriteRune('\uFFFD')
		} else {
			b.Write(data[:size])
		}
		data = data[size:]
	}
	return b.String()
}

// appendBounded reports whether there is room for another write.
func appendBounded(dst *strings.Builder, text string, remaining *int) bool {
	if *remaining <= 0 {
		return false
	}
	text = sanitizeUTF8Bytes([]byte(text))
	clipped, cut := truncateUTF8(text, *remaining)
	dst.WriteString(clipped)
	*remaining -= len(clipped)
	if cut {
		*remaining = 0
	}
	return *remaining > 0
}
