package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

type SkillInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Path        string `json:"path"`
	Scope       string `json:"scope"`
}

type SkillListOut struct {
	Skills  []SkillInfo `json:"skills"`
	Content string      `json:"content"`
}

type SkillReadInput struct {
	Name     string `json:"name"`
	Resource string `json:"resource,omitempty" jsonschema:"Skill-relative support document; default SKILL.md."`
	Offset   int    `json:"offset,omitempty"`
	Limit    int    `json:"limit,omitempty"`
}

type SkillReadOut struct {
	Content string `json:"content"`
}

// skillCatalogCache memoizes parsed metadata, including an empty catalog. A
// hit compares inode, size, mtime and ctime of every SKILL.md and never opens a
// file; only a changed stat falls back to the bounded frontmatter fingerprint,
// and only a changed fingerprint reparses YAML.
type skillCatalogCache struct {
	sequence    atomic.Uint64 // Assigned before filesystem work starts.
	mu          sync.Mutex
	published   uint64 // Newest request to install or verify this catalog.
	valid       bool
	roots       []string
	fingerprint string
	stats       string
	items       []SkillInfo
	hits        uint64
	parses      uint64
	opens       uint64
}

const (
	// skillFrontmatterBytes bounds how much of a SKILL.md is read, so an
	// oversized file can never force an unbounded allocation.
	skillFrontmatterBytes = 64 * 1024
)

// effectiveSkillsRoots uses the explicitly ordered array when nonempty.
// The legacy single root is only a fallback, never an extra source.
func (c Config) effectiveSkillsRoots() []string {
	if len(c.SkillsRoots) != 0 {
		return c.SkillsRoots
	}
	if c.SkillsRoot != "" {
		return []string{c.SkillsRoot}
	}
	return nil
}

// readSkillFrontmatter returns the YAML block between the opening and closing
// frontmatter fences, or false when the file does not start with "---" or the
// block is never closed. YAML parsing itself is delegated to yaml.v3 instead of
// hand-rolled string slicing, which broke on quoted colons, escaped quotes and
// block scalars longer than eight lines.
func readSkillFrontmatter(r io.Reader, limit int) (string, bool) {
	// Read one extra byte so truncation at the budget cannot look like EOF.
	br := bufio.NewReader(io.LimitReader(r, int64(limit)+1))
	total := 0
	first, err := br.ReadString('\n')
	total += len(first)
	if total > limit {
		return "", false
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return "", false
	}
	if strings.TrimRight(first, "\r\n") != "---" {
		return "", false
	}
	var body strings.Builder
	for {
		line, err := br.ReadString('\n')
		total += len(line)
		if total > limit {
			return "", false
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return "", false
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "---" || trimmed == "..." {
			return body.String(), true
		}
		body.WriteString(trimmed)
		body.WriteByte('\n')
		if err != nil {
			// EOF or the 64 KiB budget ran out before a closing fence.
			return "", false
		}
	}
}

// truncateUTF8 cuts s to at most limit bytes on a UTF-8 rune boundary. The
// reported bool is true when bytes were dropped.
func truncateUTF8(s string, limit int) (string, bool) {
	if limit >= len(s) {
		return s, false
	}
	if limit < 0 {
		limit = 0
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

var errSkillResourceNotRegular = errors.New("skill resource must be a regular file")

// openRegularFileInRoot checks the opened file type and uses a nonblocking
// open on POSIX so it cannot wait for a FIFO peer.
func openRegularFileInRoot(root *os.Root, relPath string) (*os.File, error) {
	if !filepath.IsLocal(relPath) {
		return nil, errors.New("resource escapes skill directory")
	}
	f, err := root.OpenFile(relPath, os.O_RDONLY|nonblockReadFlag, 0)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, errSkillResourceNotRegular
	}
	return f, nil
}

type skillSource struct {
	root    *os.Root
	entries []os.DirEntry
}

func openSkillSource(rootPath string) (skillSource, error) {
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return skillSource{}, err
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		root.Close()
		return skillSource{}, fmt.Errorf("read Skills root %s: %w", rootPath, err)
	}
	return skillSource{root, entries}, nil
}

func validSkillName(name string) bool {
	return name != "" && name != "." && filepath.IsLocal(name) && name == filepath.Base(name) && !strings.Contains(name, "..")
}

func isSkillCandidate(ent os.DirEntry) bool {
	return validSkillName(ent.Name()) && (ent.IsDir() || ent.Type()&os.ModeSymlink != 0)
}

// Use the same open root for the cache key and the catalog, even after a
// directory rename. Links and uncertain metadata require a full refresh.
func (s skillSource) statFingerprint() (string, bool) {
	h := sha256.New()
	for _, ent := range s.entries {
		if !isSkillCandidate(ent) {
			continue
		}
		info, err := s.root.Lstat(ent.Name())
		if err != nil || !info.IsDir() {
			return "", false
		}
		fmt.Fprintf(h, "%q\x00%o\x00", ent.Name(), info.Mode())
		manifest, err := s.root.Lstat(filepath.Join(ent.Name(), "SKILL.md"))
		if errors.Is(err, os.ErrNotExist) {
			io.WriteString(h, "missing\n")
			continue
		}
		if err != nil || !manifest.Mode().IsRegular() {
			return "", false
		}
		st, ok := manifest.Sys().(*syscall.Stat_t)
		if !ok {
			return "", false
		}
		// ctime catches same-size edits even when a writer restores mtime.
		fmt.Fprintf(h, "%d\x00%d\x00%d\x00%d\x00%d\n", st.Dev, st.Ino, st.Size, st.Mtim.Nano(), st.Ctim.Nano())
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

// A package is a directory with a readable, regular SKILL.md. An alias can
// qualify only if it resolves inside its source root.
func (s skillSource) openPackage(ent os.DirEntry) (*os.Root, *os.File, error) {
	if !isSkillCandidate(ent) {
		return nil, nil, nil
	}
	if !ent.IsDir() {
		// Preserve rooted aliases accepted by legacy reads. Broken links and
		// links rejected by os.Root are ineligible candidates for both paths.
		info, err := s.root.Stat(ent.Name())
		if errors.Is(err, os.ErrPermission) {
			return nil, nil, err
		}
		if err != nil || !info.IsDir() {
			return nil, nil, nil
		}
	}
	dir, err := s.root.OpenRoot(ent.Name())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("open Skill directory %s: %w", filepath.Join(s.root.Name(), ent.Name()), err)
	}
	// The type check also excludes sockets and other special files that
	// return an open error before an opened-file check can classify them.
	info, err := dir.Lstat("SKILL.md")
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		info, err = dir.Stat("SKILL.md")
		if err != nil && !errors.Is(err, os.ErrPermission) {
			err = errSkillResourceNotRegular
		}
	}
	if err == nil && !info.Mode().IsRegular() {
		err = errSkillResourceNotRegular
	}
	if err == nil {
		var manifest *os.File
		manifest, err = openRegularFileInRoot(dir, "SKILL.md")
		if err == nil {
			return dir, manifest, nil
		}
	}
	dir.Close()
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, errSkillResourceNotRegular) {
		return nil, nil, nil
	}
	return nil, nil, fmt.Errorf("read Skill manifest %s: %w", filepath.Join(dir.Name(), "SKILL.md"), err)
}

func openCanonicalSkill(roots []string, name string) (*os.Root, *os.File, error) {
	for _, root := range roots {
		source, err := openSkillSource(root)
		if err != nil {
			return nil, nil, err
		}
		// Use the same exact directory names listing sees, even when the
		// local filesystem accepts differently cased names.
		i, found := slices.BinarySearchFunc(source.entries, name, func(ent os.DirEntry, name string) int {
			return strings.Compare(ent.Name(), name)
		})
		if !found {
			source.root.Close()
			continue
		}
		dir, manifest, err := source.openPackage(source.entries[i])
		source.root.Close()
		if err != nil || dir != nil {
			return dir, manifest, err
		}
	}
	return nil, nil, fmt.Errorf("skill %q: %w", name, os.ErrNotExist)
}

func parseSkillFrontmatterDescription(block string, hasBlock bool) string {
	if !hasBlock {
		return ""
	}
	var fm struct {
		Description string `yaml:"description"`
	}
	if err := yaml.Unmarshal([]byte(block), &fm); err != nil {
		return ""
	}
	return strings.Join(strings.Fields(fm.Description), " ")
}

type skillSnapshotEntry struct {
	name     string
	path     string
	block    string
	hasBlock bool
}

// Hash the exact paths and bounded blocks used for parsing. Shadowed packages
// do not need to be opened and cannot influence the selected metadata.
func readSkillFrontmatterSnapshot(sources []skillSource) (string, []skillSnapshotEntry, uint64, error) {
	h := sha256.New()
	var snapshot []skillSnapshotEntry
	var opens uint64
	seen := make(map[string]bool)
	for _, source := range sources {
		for _, ent := range source.entries {
			name := ent.Name()
			if seen[name] {
				continue
			}
			dir, f, err := source.openPackage(ent)
			if err != nil {
				if len(sources) == 1 {
					// Preserve legacy single-root discovery. No later source
					// can claim a package whose eligibility is unknown.
					continue
				}
				return "", nil, opens, err
			}
			if f == nil {
				continue
			}
			opens++
			block, ok := readSkillFrontmatter(f, skillFrontmatterBytes)
			_ = f.Close()
			dir.Close()
			manifest := filepath.Join(dir.Name(), "SKILL.md")
			fmt.Fprintf(h, "%q\x00%t:%x\n", manifest, ok, sha256.Sum256([]byte(block)))
			snapshot = append(snapshot, skillSnapshotEntry{name: name, path: manifest, block: block, hasBlock: ok})
			seen[name] = true
		}
	}
	slices.SortFunc(snapshot, func(a, b skillSnapshotEntry) int { return strings.Compare(a.name, b.name) })
	return hex.EncodeToString(h.Sum(nil)), snapshot, opens, nil
}

// truncateSkillListContent caps a rendered skill list at maxBytes on a UTF-8
// rune boundary, ensuring the appended "\n[truncated]" marker never pushes the
// result past maxBytes.
func truncateSkillListContent(content string, maxBytes int) string {
	if maxBytes <= 0 || len(content) <= maxBytes {
		return content
	}
	const marker = "\n[truncated]"
	if maxBytes < len(marker) {
		clipped, _ := truncateUTF8(content, maxBytes)
		return clipped
	}
	clipped, _ := truncateUTF8(content, maxBytes-len(marker))
	return clipped + marker
}

// listCanonicalSkillsPage applies the optional limit and compact projection
// after the shared catalogue read, so the cached parse is never duplicated.
func (a *App) listCanonicalSkillsPage(filter string, limit int, compact bool) (SkillListOut, error) {
	c := a.config.Get()
	return a.listCanonicalSkillsPageWithConfig(c, filter, limit, compact)
}

func (a *App) listCanonicalSkillsPageWithConfig(c Config, filter string, limit int, compact bool) (SkillListOut, error) {
	roots := c.effectiveSkillsRoots()
	if len(roots) == 0 {
		return SkillListOut{}, errors.New("skills_root not configured")
	}
	items, err := a.canonicalSkillItems(roots)
	if err != nil {
		return SkillListOut{}, err
	}
	filter = strings.ToLower(filter)
	skills := items[:0] // canonicalSkillItems returns a private copy.
	for _, item := range items {
		if filter == "" || strings.Contains(strings.ToLower(item.Name), filter) || strings.Contains(strings.ToLower(item.Description), filter) {
			skills = append(skills, item)
		}
	}
	maxBytes := c.MaxOutputBytes
	total := len(skills)
	if total == 0 {
		content := "No Skills found in the configured Skills root.\n"
		if filter != "" {
			content = "No Skills match the search.\n"
		}
		return SkillListOut{Skills: skills, Content: truncateSkillListContent(content, maxBytes)}, nil
	}
	var notice string
	if limit > 0 && limit < total {
		skills = skills[:limit]
		notice = fmt.Sprintf("[showing %d of %d Skills; raise limit for more]\n", limit, total)
	}
	// Keep a whole-entry cutoff for the byte notice, but use the entire
	// budget when the requested page fits without that notice.
	byteNotice := func(shown int) string {
		return fmt.Sprintf("[showing %d of %d Skills; raise max_output_bytes for more]\n", shown, total)
	}
	reserve := len(byteNotice(len(skills)))
	shown, end := 0, 0
	var b strings.Builder
	for _, skill := range skills {
		if compact {
			fmt.Fprintf(&b, "%s\n", skill.Name)
		} else {
			fmt.Fprintf(&b, "%s — %s\n", skill.Name, skill.Description)
		}
		if maxBytes > 0 && b.Len()+len(notice) > maxBytes {
			content := b.String()
			if compact || limit > 0 {
				content = content[:end] + byteNotice(shown)
			}
			return SkillListOut{Skills: skills, Content: truncateSkillListContent(content, maxBytes)}, nil
		}
		if b.Len()+reserve <= maxBytes {
			shown++
			end = b.Len()
		}
	}
	b.WriteString(notice)
	return SkillListOut{Skills: skills, Content: b.String()}, nil
}

func (a *App) canonicalSkillItems(roots []string) ([]SkillInfo, error) {
	generation := a.skillsCache.sequence.Add(1)
	sources := make([]skillSource, 0, len(roots))
	var statKeys strings.Builder
	statsOK := true
	for _, root := range roots {
		source, err := openSkillSource(root)
		if err != nil {
			return nil, err
		}
		defer source.root.Close()
		sources = append(sources, source)
		key, ok := source.statFingerprint()
		statKeys.WriteString(key)
		statKeys.WriteByte('\n')
		statsOK = statsOK && ok
	}
	var stats string
	if statsOK {
		stats = statKeys.String()
	}

	cache := &a.skillsCache
	cache.mu.Lock()
	if statsOK && cache.valid && slices.Equal(cache.roots, roots) && cache.stats == stats {
		cache.hits++
		cache.published = max(cache.published, generation)
		items := cache.items
		cache.mu.Unlock()
		return slices.Clone(items), nil
	}
	cache.mu.Unlock()
	return cache.refresh(generation, roots, stats, sources)
}

func (cache *skillCatalogCache) refresh(generation uint64, roots []string, stats string, sources []skillSource) ([]SkillInfo, error) {
	fingerprint, snapshot, opens, err := readSkillFrontmatterSnapshot(sources)
	cache.mu.Lock()
	cache.opens += opens
	if err != nil {
		cache.mu.Unlock()
		return nil, err
	}
	if cache.valid && slices.Equal(cache.roots, roots) && cache.fingerprint == fingerprint {
		cache.hits++
		if generation > cache.published {
			cache.published = generation
			if stats != "" {
				cache.stats = stats
			}
		}
		items := cache.items
		cache.mu.Unlock()
		return slices.Clone(items), nil
	}
	cache.mu.Unlock()

	// Parsing is local to this request. Published slices are immutable, so
	// readers can clone them after dropping the lock while another refresh runs.
	items := make([]SkillInfo, 0, len(snapshot))
	for _, entry := range snapshot {
		items = append(items, SkillInfo{
			Name:        entry.name,
			Description: parseSkillFrontmatterDescription(entry.block, entry.hasBlock),
			Path:        entry.path,
			Scope:       "user",
		})
	}
	cache.mu.Lock()
	cache.parses++
	if generation > cache.published {
		cache.published = generation
		cache.valid = true
		cache.roots = slices.Clone(roots)
		cache.fingerprint = fingerprint
		cache.stats = stats
		cache.items = items
	}
	cache.mu.Unlock()
	return slices.Clone(items), nil
}

func (a *App) readCanonicalSkill(in SkillReadInput) (SkillReadOut, error) {
	c := a.config.Get()
	roots := c.effectiveSkillsRoots()
	if len(roots) == 0 {
		// Same operator-facing message as the listing path; a joined path
		// rooted at "" would otherwise report a confusing errno.
		return SkillReadOut{}, errors.New("skills_root not configured")
	}
	if !validSkillName(in.Name) {
		return SkillReadOut{}, errors.New("invalid skill name")
	}
	resource := in.Resource
	if resource == "" {
		resource = "SKILL.md"
	}
	if filepath.IsAbs(resource) {
		return SkillReadOut{}, errors.New("resource must be relative")
	}
	rel := filepath.Clean(resource)
	if !filepath.IsLocal(rel) {
		return SkillReadOut{}, errors.New("resource escapes skill directory")
	}
	if in.Offset < 0 {
		return SkillReadOut{}, errors.New("offset must be nonnegative")
	}
	if in.Limit < 0 {
		return SkillReadOut{}, errors.New("limit must be nonnegative")
	}
	dir, f, err := openCanonicalSkill(roots, in.Name)
	if err != nil {
		return SkillReadOut{}, err
	}
	defer dir.Close()
	if rel != "SKILL.md" {
		f.Close()
		f, err = openRegularFileInRoot(dir, rel)
		if err != nil {
			return SkillReadOut{}, err
		}
	}
	defer f.Close()
	displayPath := filepath.Join(dir.Name(), rel)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 4096), 4*1024*1024)
	var b strings.Builder
	// Skill reads preserve the original Markdown body rather than wrapping
	// every line in a numbered file-view. A numbered YAML frontmatter is not
	// valid YAML and wastes context in newly attached agents.
	fmt.Fprintf(&b, "%s — %s\n\n", in.Name, displayPath)
	n := 0
	last := in.Offset
	more := false
	for scanner.Scan() {
		if n < in.Offset {
			n++
			continue
		}
		if in.Limit > 0 && n-in.Offset >= in.Limit {
			more = true
			break
		}
		line := scanner.Text()
		if b.Len()+len(line)+128 > c.MaxOutputBytes {
			if last == in.Offset {
				if verifyDirWithinRoot(c.WorkRoot, dir.Name()) != nil {
					return SkillReadOut{}, errors.New("line exceeds max_output_bytes; raise the budget to read Skills outside work_root")
				}
				return SkillReadOut{}, errors.New("line exceeds max_output_bytes; raise the budget or use read_file or file_transfer")
			}
			more = true
			break
		}
		b.WriteString(line)
		b.WriteByte('\n')
		n++
		last = n
	}
	if err := scanner.Err(); err != nil {
		return SkillReadOut{}, err
	}
	if more {
		fmt.Fprintf(&b, "\n(showing lines %d-%d; request offset=%d for more)\n", in.Offset+1, last, last)
	}
	if !more && rel == "SKILL.md" {
		const heading = "\nOther files in this skill, readable with resource=<path>: "
		const workspaceHint = "[Support file index incomplete; use find(mode=list) or find(mode=glob).]\n"
		const externalHint = "[Support file index incomplete; use skills(action=read, name=<skill>, resource=<path>) for known files outside work_root.]\n"
		reserve := len(heading) + 1 + max(len(workspaceHint), len(externalHint))
		files, omitted := listSkillSupportFiles(dir, max(0, c.MaxOutputBytes-b.Len()-reserve), c)
		if len(files) > 0 {
			b.WriteString(heading)
			b.WriteString(strings.Join(files, ", "))
			b.WriteByte('\n')
		}
		if omitted {
			if verifyDirWithinRoot(c.WorkRoot, dir.Name()) == nil {
				b.WriteString(workspaceHint)
			} else {
				b.WriteString(externalHint)
			}
		}
	}
	return SkillReadOut{Content: b.String()}, nil
}

// Discover regular support files within the response budget; never follow
// symlinks or hidden directories. Reuse the configurable search budgets.
func listSkillSupportFiles(dir *os.Root, budget int, c Config) ([]string, bool) {
	visited := 0
	var files []string
	omitted := false
	_ = fs.WalkDir(dir.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			omitted = true
			return nil
		}
		if rel == "." {
			return nil
		}
		visited++
		if visited > c.MaxSearchEntries {
			omitted = true
			return fs.SkipAll
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			if strings.Count(rel, "/") >= c.MaxSearchDepth-1 {
				omitted = true
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if rel == "SKILL.md" || strings.HasPrefix(path.Base(rel), ".") {
			return nil
		}
		if len(rel)+2 > budget {
			omitted = true
			return fs.SkipAll
		}
		files = append(files, rel)
		budget -= len(rel) + 2
		return nil
	})
	return files, omitted
}
