package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// binarySampleBytes is the prefix read_file inspects before it returns text.
// 8 KiB is the size of Git's own binary probe (buffer_is_binary reads 8000
// bytes looking for NUL).
const binarySampleBytes = 8 << 10

// looksBinary reports whether a file prefix is binary content rather than
// text. A NUL byte decides it on its own, as in Git. Without one, the prefix
// is binary when more than 30% of its bytes are control characters that text
// does not use: every C0 control except tab, newline, vertical tab, form feed,
// carriage return, backspace and ESC (ANSI colour), plus DEL. The ratio is the
// conservative one-third rule of Perl's -T/-B file test, so text carrying a
// few stray control bytes still reads; bytes >= 0x80 are never counted, so
// UTF-8 and legacy 8-bit text are unaffected.
func looksBinary(sample []byte) bool {
	odd := 0
	for _, b := range sample {
		switch {
		case b == 0:
			return true
		case b == '\t', b == '\n', b == '\v', b == '\f', b == '\r', b == '\b', b == 0x1b:
		case b < 0x20, b == 0x7f:
			odd++
		}
	}
	return odd*10 > len(sample)*3
}

func (a *App) readFileWindow(ctx context.Context, in ReadFileInput) (*mcp.CallToolResult, TextOut, error) {
	c := a.config.Get()
	path, err := resolveConfigPath(c, in.Path)
	if err != nil {
		return nil, TextOut{}, err
	}
	if in.Offset < 0 {
		return nil, TextOut{}, errors.New("offset must be nonnegative")
	}
	if in.Limit < 0 {
		return nil, TextOut{}, errors.New("limit must be nonnegative")
	}
	if in.ByteOffset < 0 {
		return nil, TextOut{}, errors.New("byte_offset must be nonnegative")
	}
	if in.MaxBytes == 0 {
		in.MaxBytes = 64 << 10
	}
	budget := min(in.MaxBytes, c.MaxOutputBytes)
	if budget < 256 {
		return nil, TextOut{}, errors.New("max_bytes must be at least 256")
	}
	if err := ctx.Err(); err != nil {
		return nil, TextOut{}, err
	}
	logRequestPhase(ctx, "file_open")
	f, err := openWorkspaceFile(c, path)
	if err != nil {
		return nil, TextOut{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, TextOut{}, err
	}
	if !info.Mode().IsRegular() {
		return nil, TextOut{}, errors.New("read_file requires a regular file")
	}
	logRequestPhase(ctx, "file_read")
	sample := make([]byte, binarySampleBytes)
	n, err := io.ReadFull(f, sample)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, TextOut{}, err
	}
	sample = sample[:n]
	if looksBinary(sample) {
		return nil, TextOut{}, fmt.Errorf("%s is binary content (NUL or control bytes in its first 8 KiB) and read_file returns text only; fetch the bytes with file_transfer(action=export) or file_transfer(action=prepare, direction=download). Images with an image extension are returned as image blocks", path)
	}
	var source io.Reader = io.MultiReader(bytes.NewReader(sample), f)
	const invalidCursor = "invalid UTF-8; check byte_offset or use file_transfer for raw bytes"
	pos, line := in.ByteOffset, 0
	if pos > 0 {
		if pos >= info.Size() || int64(in.Offset) > pos {
			return nil, TextOut{}, errors.New("invalid continuation; restart from a line offset")
		}
		// Only a valid multibyte rune can straddle the cursor. DecodeRune
		// consumes a single byte on malformed input, which remains readable.
		start := max(int64(0), pos-(utf8.UTFMax-1))
		probe := make([]byte, min(info.Size()-start, pos-start+utf8.UTFMax))
		if _, err := f.ReadAt(probe, start); err != nil {
			return nil, TextOut{}, err
		}
		for i := range int(pos - start) {
			if _, width := utf8.DecodeRune(probe[i:]); i+width > int(pos-start) {
				return nil, TextOut{}, errors.New(invalidCursor)
			}
		}
		if _, err := f.Seek(pos, io.SeekStart); err != nil {
			return nil, TextOut{}, err
		}
		source, line = f, in.Offset
	}
	// ReadSlice bounds memory even when skipping a line larger than the page.
	r := bufio.NewReaderSize(source, budget)
	var b strings.Builder
	// Leave space for the complete continuation hint, including 64-bit positions.
	const footer = 160
	var skippedFragment bool
	for {
		if err := ctx.Err(); err != nil {
			return nil, TextOut{}, err
		}
		raw, err := r.ReadSlice('\n')
		if err != nil && err != io.EOF && err != bufio.ErrBufferFull {
			return nil, TextOut{}, err
		}
		if len(raw) == 0 {
			// An unterminated line may end exactly on a full buffer, so its
			// final ReadSlice reports an empty EOF instead of the last bytes.
			if skippedFragment {
				line++
			}
			break
		}
		if line < in.Offset {
			pos += int64(len(raw))
			skippedFragment = err == bufio.ErrBufferFull
			if !skippedFragment {
				line++
			}
			continue
		}
		text := bytes.TrimSuffix(bytes.TrimSuffix(raw, []byte("\n")), []byte("\r"))
		prefix := fmt.Sprintf("%d\t", line+1)
		room := budget - footer - b.Len() - len(prefix) - 1
		rawLen := len(text)
		valid := utf8.Valid(text)
		if !valid {
			// A bad byte consumes one source byte but renders as a three-byte
			// replacement. Stop before the first rune that will not fit.
			rawLen = 0
			remaining := room
			for rawLen < len(text) {
				r, width := utf8.DecodeRune(text[rawLen:])
				remaining -= utf8.RuneLen(r)
				if remaining < 0 {
					break
				}
				rawLen += width
			}
			// ReadSlice may have split a rune beyond the returned prefix.
			valid = utf8.Valid(text[:rawLen])
		} else if rawLen > room {
			rawLen = max(0, room)
			for rawLen > 0 && !utf8.RuneStart(text[rawLen]) {
				rawLen--
			}
		}
		partial := rawLen < len(text)
		if b.Len() > 0 && ((in.Limit > 0 && line-in.Offset >= in.Limit) || room < 0 || partial) {
			fmt.Fprintf(&b, "\n(showing lines %d-%d; size=%d bytes; request offset=%d for more)\n", in.Offset+1, line, info.Size(), line)
			break
		}
		text = text[:rawLen]
		if partial && len(text) == 0 {
			return nil, TextOut{}, errors.New(invalidCursor)
		}
		b.WriteString(prefix)
		if valid {
			b.Write(text)
		} else {
			b.WriteString(sanitizeUTF8Bytes(text))
		}
		b.WriteByte('\n')
		if partial {
			// Resume at the first unreturned source byte, excluding read-ahead.
			fmt.Fprintf(&b, "\n(partial line %d; size=%d bytes; request offset=%d byte_offset=%d for more)\n", line+1, info.Size(), line, pos+int64(rawLen))
			break
		}
		pos += int64(len(raw))
		line++
	}
	if b.Len() == 0 {
		if n == 0 {
			return nil, TextOut{"[empty file]"}, nil
		}
		return nil, TextOut{fmt.Sprintf("[end of file at offset=%d, requested offset=%d]", line, in.Offset)}, nil
	}
	return nil, TextOut{b.String()}, nil
}

func (a *App) listWorkspaceDirectory(ctx context.Context, requestPath string) (*mcp.CallToolResult, TextOut, error) {
	c := a.config.Get()
	p, e := resolveConfigPath(c, requestPath)
	if e != nil {
		return nil, TextOut{}, e
	}
	root, relDir, e := openWorkspaceRoot(c, p)
	if e != nil {
		return nil, TextOut{}, e
	}
	defer root.Close()
	entries, e := readRootDirectory(root, relDir)
	if e != nil {
		return nil, TextOut{}, workspacePathError(p, e)
	}
	out, err := directoryListing(root, relDir, entries, c.MaxOutputBytes)
	return nil, out, err
}

func directoryListing(root *os.Root, relDir string, entries []os.DirEntry, maxBytes int) (TextOut, error) {
	var b strings.Builder
	shown, total := 0, len(entries)
	for _, x := range entries {
		line := ""
		if x.IsDir() {
			line = fmt.Sprintf("dir\t-\t%s/\n", x.Name())
		} else {
			rel := filepath.Join(relDir, x.Name())
			if fi, err := root.Stat(rel); err == nil {
				if fi.IsDir() {
					line = fmt.Sprintf("dir\t-\t%s/\n", x.Name())
				} else {
					line = fmt.Sprintf("file\t%s\t%s\n", formatFileSize(fi.Size()), x.Name())
				}
			} else if lfi, lerr := root.Lstat(rel); lerr == nil && lfi.Mode()&os.ModeSymlink != 0 {
				// Absolute or dangling symlinks (such as NixOS ~/.nix-profile) are
				// rejected by os.Root.Stat(RESOLVE_BENEATH); degrade that single entry
				// to symlink metadata rather than failing the whole directory listing.
				line = fmt.Sprintf("symlink\t-\t%s\n", x.Name())
			} else if errors.Is(err, os.ErrNotExist) && errors.Is(lerr, os.ErrNotExist) {
				// A file removed after ReadDir is neither visible nor truncated.
				total--
				continue
			} else {
				return TextOut{}, err
			}
		}
		if b.Len()+len(line)+128 > maxBytes {
			break
		}
		b.WriteString(line)
		shown++
	}
	if total == 0 {
		return TextOut{"Directory is empty."}, nil
	}
	if shown < total {
		fmt.Fprintf(&b, "\n(showing %d of %d entries; use find with mode=glob and a pattern to narrow the listing)", shown, total)
	}
	return TextOut{strings.TrimSuffix(b.String(), "\n")}, nil
}

func (a *App) viewImage(ctx context.Context, requestPath string) (*mcp.CallToolResult, error) {
	c := a.config.Get()
	path, e := resolveConfigPath(c, requestPath)
	if e != nil {
		return nil, e
	}
	f, e := openWorkspaceFile(c, path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	imageCap := int64(c.MaxImageBytes)
	fi, e := f.Stat()
	if e != nil || !fi.Mode().IsRegular() || fi.Size() > imageCap {
		return nil, errors.New("image is not a regular file within max_image_bytes")
	}
	b, e := io.ReadAll(io.LimitReader(f, imageCap+1))
	if e != nil {
		return nil, e
	}
	if int64(len(b)) > imageCap {
		return nil, errors.New("image exceeds max_image_bytes")
	}
	mimeType := http.DetectContentType(b)
	if strings.HasSuffix(strings.ToLower(path), ".webp") && len(b) > 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP" {
		mimeType = "image/webp"
	}
	if strings.HasSuffix(strings.ToLower(path), ".bmp") && len(b) > 2 && string(b[:2]) == "BM" {
		mimeType = "image/bmp"
	}
	valid := map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true, "image/bmp": true}
	if !valid[mimeType] {
		return nil, fmt.Errorf("unsupported image content type %q", mimeType)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{MIMEType: mimeType, Data: b}}}, nil
}

// treeNode is one directory or file of the rendered tree.
type treeNode struct {
	name string
	dir  bool
	kids map[string]*treeNode
}

type TreeInput struct {
	Path  string `json:"path,omitempty"`
	Depth int    `json:"depth,omitempty"`
}

// renderTree renders the tree from `rg --files`, so a directory appears only
// when ripgrep lists at least one non-ignored file at or below it within
// depth+1 levels of the root; empty directories never appear. Entries are
// shown to `depth` levels. The listing is sorted by ripgrep and again here, so
// the output is deterministic.
func (a *App) renderTree(ctx context.Context, in TreeInput) (TextOut, error) {
	c := a.config.Get()
	if _, err := resolveConfigPath(c, in.Path); err != nil {
		return TextOut{}, err
	}
	depth := in.Depth
	if depth < 0 {
		return TextOut{}, errors.New("depth must be >= 0")
	}
	if depth == 0 {
		depth = min(3, c.MaxSearchDepth)
	}
	if depth > c.MaxSearchDepth {
		return TextOut{}, errors.New("depth exceeds max_search_depth; adjust settings or narrow the root")
	}
	target, err := openRgTarget(c, in.Path, false)
	if err != nil {
		return TextOut{}, err
	}
	defer target.Close()
	listing, err := rgListFiles(ctx, c, target, rgListOptions{
		hidden: true, maxDepth: depth + 1, maxPaths: c.MaxSearchEntries,
	})
	if err != nil {
		return TextOut{}, err
	}
	top := &treeNode{dir: true, kids: map[string]*treeNode{}}
	for _, p := range listing.paths {
		parts := strings.Split(p, "/")
		node := top
		for i, part := range parts {
			if i >= depth {
				break
			}
			isDir := i < len(parts)-1
			child := node.kids[part]
			if child == nil {
				child = &treeNode{name: part, dir: isDir}
				if isDir {
					child.kids = map[string]*treeNode{}
				}
				node.kids[part] = child
			}
			node = child
		}
	}
	nodes := 0
	stopped := false
	var b strings.Builder
	fmt.Fprintln(&b, ".")
	var render func(*treeNode, string)
	render = func(dir *treeNode, prefix string) {
		kids := make([]*treeNode, 0, len(dir.kids))
		for _, k := range dir.kids {
			kids = append(kids, k)
		}
		sort.Slice(kids, func(i, j int) bool {
			if kids[i].dir != kids[j].dir {
				return kids[i].dir
			}
			return kids[i].name < kids[j].name
		})
		for i, ent := range kids {
			if stopped {
				return
			}
			if nodes >= c.MaxSearchEntries || b.Len() >= c.MaxOutputBytes-150 {
				stopped = true
				return
			}
			marker, childPrefix := "├── ", "│   "
			if i == len(kids)-1 {
				marker, childPrefix = "└── ", "    "
			}
			name := ent.name
			if ent.dir {
				name += "/"
			}
			if b.Len()+len(prefix)+len(marker)+len(name)+151 > c.MaxOutputBytes {
				stopped = true
				return
			}
			nodes++
			fmt.Fprintln(&b, prefix+marker+name)
			if ent.dir {
				render(ent, prefix+childPrefix)
			}
		}
	}
	render(top, "")
	if stopped || listing.limited || listing.timedOut {
		fmt.Fprintf(&b, "\n(stopped at %d nodes; lower depth or select a subdirectory)\n", nodes)
	}
	return TextOut{strings.TrimSuffix(b.String(), "\n")}, nil
}

type ProjectDocFile struct {
	Path      string `json:"path"`
	Truncated bool   `json:"truncated"`
}

type ProjectDocOut struct {
	Content     string           `json:"content"`
	Files       []ProjectDocFile `json:"files"`
	unavailable []string
}

// Only a project rules file may be a direct absolute alias. Translate the
// link text to a workspace-relative name and still open through the same Root.
// Reject paths that cleaning could reinterpret, and do not chase absolute chains.
func openProjectRule(root *os.Root, cfg Config, rel string, entry os.FileInfo) (*os.File, error) {
	if entry.Mode()&os.ModeSymlink != 0 {
		target, err := root.Readlink(rel)
		if err != nil {
			return nil, err
		}
		if filepath.IsAbs(target) {
			if filepath.Clean(target) != target {
				return nil, os.ErrInvalid
			}
			rel, err = workspaceRelativePath(cfg, target)
			if err != nil {
				return nil, err
			}
			entry, err = root.Lstat(rel)
		} else {
			entry, err = root.Stat(rel)
		}
		if err != nil {
			return nil, err
		}
	}
	if !entry.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	f, _, err := openRootRegularFile(root, rel, entry)
	return f, err
}

func (a *App) projectDocAt(directory string) (ProjectDocOut, error) {
	cfg := a.config.Get()
	root := filepath.Clean(cfg.WorkRoot)
	candidates := []string{root}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Clean(home))
	}
	rootFD, err := os.OpenRoot(root)
	if err != nil {
		return ProjectDocOut{}, err
	}
	defer rootFD.Close()
	// Without an explicit directory the project rules start at the configured
	// default working directory, collecting its ancestor rules in order.
	target := cfg.defaultWorkdir()
	if strings.TrimSpace(directory) != "" {
		target, err = resolveConfigPath(cfg, directory)
		if err != nil {
			return ProjectDocOut{}, err
		}
	}
	if target != root {
		rel, err := filepath.Rel(root, target)
		if err != nil {
			return ProjectDocOut{}, err
		}
		if info, err := rootFD.Stat(rel); err != nil || !info.IsDir() {
			return ProjectDocOut{}, errors.New("project directory is unavailable or outside the workspace")
		}
		var chain []string
		for dir := target; dir != root && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
			chain = append(chain, dir)
		}
		for i := len(chain) - 1; i >= 0; i-- {
			candidates = append(candidates, chain[i])
		}
	}
	seen := map[string]bool{}
	out := ProjectDocOut{Files: []ProjectDocFile{}}
	for _, dir := range candidates {
		if seen[dir] {
			continue
		}
		seen[dir] = true
		relDir, err := filepath.Rel(root, dir)
		if err != nil || !filepath.IsLocal(relDir) {
			continue
		}
		name := "AGENTS.md"
		rel := filepath.Join(relDir, name)
		// Only an absent entry permits fallback. Lstat keeps a broken or
		// unreadable link distinct from a missing file.
		entry, e := rootFD.Lstat(rel)
		if errors.Is(e, os.ErrNotExist) {
			if info, err := rootFD.Stat(relDir); err != nil || !info.IsDir() {
				continue
			}
			name = "CLAUDE.md"
			rel = filepath.Join(relDir, name)
			entry, e = rootFD.Lstat(rel)
			if errors.Is(e, os.ErrNotExist) {
				continue
			}
		}
		var f *os.File
		if e == nil {
			f, e = openProjectRule(rootFD, cfg, rel, entry)
		}
		if e != nil {
			out.unavailable = append(out.unavailable, rel)
			continue
		}
		p := filepath.Join(dir, name)
		header := fmt.Sprintf("\n### %s\n", p)
		rem := max(0, cfg.MaxOutputBytes-len(out.Content)-len(header)-1)
		raw, e := io.ReadAll(io.LimitReader(f, int64(rem)+1))
		f.Close()
		if e != nil {
			out.unavailable = append(out.unavailable, rel)
			continue
		}
		text, truncated := truncateUTF8(string(raw), rem)
		raw = []byte(text)

		if rem > 0 {
			out.Content += header + string(raw) + "\n"
		} else {
			truncated = true
		}
		out.Files = append(out.Files, ProjectDocFile{Path: p, Truncated: truncated})
	}
	return out, nil
}

type ExportInput struct {
	Path string `json:"path"`
}

type ExportOutput struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	Bytes       int64  `json:"bytes"`
	Sha256      string `json:"sha256"`
	MimeType    string `json:"mimeType"`
	ExpiresInMs int64  `json:"expiresInMs"`
	URL         string `json:"url"`
}

type ImportInput struct {
	File string `json:"file" jsonschema:"Name of a file an operator already staged under state_dir/staged; the value must be \"staged:\" followed by that staged name."`
	Path string `json:"path"`
}

type ImportOutput struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	Sha256 string `json:"sha256"`
	Source string `json:"source"`
}

func (a *App) exportFile(ctx context.Context, in ExportInput) (ExportOutput, error) {
	c := a.config.Get()
	p, e := resolveConfigPath(c, in.Path)
	if e != nil {
		return ExportOutput{}, e
	}
	source, e := openWorkspaceFile(c, p)
	if e != nil {
		return ExportOutput{}, e
	}
	defer source.Close()
	fi, e := source.Stat()
	if e != nil || !fi.Mode().IsRegular() || fi.Size() > c.MaxFileBytes {
		return ExportOutput{}, errors.New("export source is not a regular in-limit file")
	}
	snapshots, e := openExportRoot(c.StateDir, true)
	if e != nil {
		return ExportOutput{}, e
	}
	retain := false
	defer func() {
		if !retain {
			_ = snapshots.Close()
		}
	}()
	tmp, name, e := a.transfers.prepareExport(snapshots, fi.Size())
	if e != nil {
		return ExportOutput{}, e
	}
	defer func() {
		if !retain {
			_ = tmp.Close()
			_ = snapshots.Remove(name)
		}
	}()
	hasher := sha256.New()
	n, e := io.CopyN(io.MultiWriter(tmp, hasher), source, fi.Size())
	if e != nil {
		return ExportOutput{}, e
	}
	if current, err := source.Stat(); err != nil || current.Size() != n {
		return ExportOutput{}, errors.New("source size changed during export")
	}
	if e = ctx.Err(); e != nil {
		return ExportOutput{}, e
	}
	if e = tmp.Sync(); e != nil {
		return ExportOutput{}, e
	}
	if e = tmp.Close(); e != nil {
		return ExportOutput{}, e
	}
	snapshotPath := filepath.Join(c.StateDir, "exports", name)
	item := ticket{direction: "download", path: snapshotPath, tempPath: snapshotPath, maxBytes: c.MaxFileBytes, name: filepath.Base(p), resource: &transferResource{parent: snapshots, target: name, removeTarget: true}}
	item.mimeType, _, _ = strings.Cut(mime.TypeByExtension(filepath.Ext(p)), ";")
	if item.mimeType == "" {
		item.mimeType = "application/octet-stream"
	}
	id, e := a.transfers.addTicket(item)
	if e != nil {
		return ExportOutput{}, e
	}
	retain = true
	base := strings.TrimRight(c.PublicURL, "/")
	if base == "" {
		base = "http://" + c.Listen
	}
	return ExportOutput{Name: item.name, Path: p, Bytes: n, Sha256: hex.EncodeToString(hasher.Sum(nil)), MimeType: item.mimeType, ExpiresInMs: transferTicketTTL.Milliseconds(), URL: base + "/transfer/" + id}, nil
}

func (a *App) importFile(ctx context.Context, in ImportInput) (ImportOutput, error) {
	if uploadPathNamesDirectory(in.Path) {
		return ImportOutput{}, errors.New("attachment destination must be a new workspace file")
	}
	if !strings.HasPrefix(in.File, "staged:") {
		return ImportOutput{}, errors.New("expected a staged:<name> reference already placed by an operator in state_dir/staged; generic clients upload directly to a work_root target with file_transfer(action=prepare)")
	}
	id := strings.TrimPrefix(in.File, "staged:")
	if id == "" || id != filepath.Base(id) || strings.Contains(id, "..") {
		return ImportOutput{}, errors.New("invalid staged file reference")
	}
	c := a.config.Get()
	state, e := os.OpenRoot(c.StateDir)
	if e != nil {
		return ImportOutput{}, e
	}
	defer state.Close()
	staged, e := state.OpenRoot("staged")
	if e != nil {
		return ImportOutput{}, e
	}
	defer staged.Close()
	fi, e := staged.Lstat(id)
	if e != nil || !fi.Mode().IsRegular() || fi.Size() > c.MaxFileBytes {
		return ImportOutput{}, errors.New("staged file absent or oversized")
	}
	source, e := staged.OpenFile(id, os.O_RDONLY|nonblockReadFlag, 0)
	if e != nil {
		return ImportOutput{}, e
	}
	defer source.Close()
	fi, e = source.Stat()
	if e != nil || !fi.Mode().IsRegular() || fi.Size() > c.MaxFileBytes {
		return ImportOutput{}, errors.New("staged file absent or oversized")
	}
	dest, e := resolveConfigPath(c, in.Path)
	if e != nil {
		return ImportOutput{}, e
	}
	parent, name, e := openTransferParent(c, dest)
	if e != nil {
		return ImportOutput{}, e
	}
	defer parent.Close()
	if _, e = parent.Lstat(name); !os.IsNotExist(e) {
		return ImportOutput{}, errors.New("destination exists or is inaccessible")
	}
	tmp, tmpName, e := createTransferStage(parent, ".agent-mcp-import-")
	if e != nil {
		return ImportOutput{}, e
	}
	defer tmp.Close()
	defer parent.Remove(tmpName)
	hash := sha256.New()
	n, e := io.CopyN(io.MultiWriter(tmp, hash), source, c.MaxFileBytes+1)
	if e != nil && e != io.EOF {
		return ImportOutput{}, e
	}
	if n > c.MaxFileBytes {
		return ImportOutput{}, errors.New("staged file changed beyond configured size")
	}
	if e = ctx.Err(); e != nil {
		return ImportOutput{}, e
	}
	if e = tmp.Sync(); e != nil {
		return ImportOutput{}, e
	}
	if e = tmp.Close(); e != nil {
		return ImportOutput{}, e
	}
	if e = commitTransferFile(parent, tmpName, name, false); e != nil {
		return ImportOutput{}, fmt.Errorf("destination exists or import failed: %w", e)
	}
	// Delete only after successful publication; rejected imports remain retryable.
	_ = staged.Remove(id)
	return ImportOutput{Path: dest, Bytes: n, Sha256: hex.EncodeToString(hash.Sum(nil)), Source: "staged_transfer"}, nil
}

type HostImportInput struct {
	File any    `json:"file"`
	Path string `json:"path"`
}

// importHostFile accepts the two shapes a host can actually send: the portable
// "staged:<name>" reference as a JSON string, or a native file object. The
// field is `any` rather than json.RawMessage because the SDK derives the wire
// schema from the Go type: json.RawMessage is advertised as
// {type: ["null","array"]}, which rejects both real shapes before the handler
// ever runs. The union stays documented and is validated here instead.
func (a *App) importHostFile(ctx context.Context, in HostImportInput, client *http.Client) (AttachmentImportOutput, error) {
	if strings.TrimSpace(in.Path) == "" {
		return AttachmentImportOutput{}, errors.New("attachment destination must be a new workspace file")
	}
	raw, err := json.Marshal(in.File)
	if err != nil {
		return AttachmentImportOutput{}, errors.New("file must be a native file object or staged:<name> reference")
	}
	var staged string
	if json.Unmarshal(raw, &staged) == nil {
		out, err := a.importFile(ctx, ImportInput{File: staged, Path: in.Path})
		return AttachmentImportOutput{ImportOutput: out}, err
	}
	var fields map[string]*string
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil || fields["download_url"] == nil || fields["file_id"] == nil {
		return AttachmentImportOutput{}, errors.New("file must be a native file object or staged:<name> reference")
	}
	for key, value := range fields {
		switch key {
		case "download_url", "file_id", "mime_type", "file_name":
		default:
			return AttachmentImportOutput{}, errors.New("native file object contains an unknown field")
		}
		if value == nil || strings.TrimSpace(*value) == "" || strings.ContainsFunc(*value, unicode.IsControl) {
			return AttachmentImportOutput{}, errors.New("invalid native file metadata")
		}
	}
	file := NativeAttachmentFile{DownloadURL: *fields["download_url"], FileID: *fields["file_id"]}
	if mimeType := fields["mime_type"]; mimeType != nil {
		file.MIMEType = *mimeType
	}
	if name := fields["file_name"]; name != nil {
		file.FileName = *name
	}
	return a.importAttachmentFile(ctx, AttachmentImportInput{File: file, Path: in.Path}, client)
}

// Startup skips missing, replaced or unverifiable directories. Only an export may create one.
func openExportRoot(stateDir string, create bool) (*os.Root, error) {
	state, err := os.OpenRoot(stateDir)
	if err != nil {
		return nil, err
	}
	defer state.Close()
	info, err := state.Lstat("exports")
	if errors.Is(err, os.ErrNotExist) {
		if !create {
			return nil, nil
		}
		if err := state.MkdirAll("exports", 0700); err != nil {
			return nil, err
		}
		info, err = state.Lstat("exports")
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		if !create {
			return nil, nil
		}
		return nil, errors.New("exports must be a directory, not a symlink or file")
	}
	snapshots, err := state.OpenRoot("exports")
	if err != nil {
		if !create {
			// OpenRoot can report a non-directory without wrapping ENOTDIR.
			current, statErr := state.Lstat("exports")
			if errors.Is(err, os.ErrNotExist) || errors.Is(statErr, os.ErrNotExist) || (statErr == nil && !os.SameFile(info, current)) {
				return nil, nil
			}
		}
		return nil, err
	}
	opened, err := snapshots.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		snapshots.Close()
		if !create {
			return nil, nil
		}
		return nil, errors.New("exports directory identity changed")
	}
	return snapshots, nil
}

func (t *TransferManager) prepareExport(snapshots *os.Root, size int64) (*os.File, string, error) {
	t.exportMu.Lock()
	defer t.exportMu.Unlock()
	total, err := pruneExportSnapshots(snapshots, 30*time.Minute)
	if err != nil {
		return nil, "", err
	}
	if size > 1<<30-total {
		return nil, "", errors.New("snapshot cache 1 GiB limit exceeded")
	}
	// Reserve the entire length on disk before other exports count this file.
	// Copying and hashing can then proceed concurrently, bounded by that length.
	f, name, err := createTransferStage(snapshots, "snapshot-")
	if err != nil {
		return nil, "", err
	}
	if err := f.Truncate(size); err != nil {
		f.Close()
		_ = snapshots.Remove(name)
		return nil, "", err
	}
	return f, name, nil
}

func cleanupOrphanExports(stateDir string) error {
	snapshots, err := openExportRoot(stateDir, false)
	if err != nil || snapshots == nil {
		return err
	}
	defer snapshots.Close()
	_, err = pruneExportSnapshots(snapshots, 0)
	return err
}

// At startup all snapshots are orphaned. During export retain recent ones
// and count any failed removals against the cache budget.
func pruneExportSnapshots(snapshots *os.Root, maxAge time.Duration) (int64, error) {
	dir, err := snapshots.Open(".")
	if err != nil {
		return 0, err
	}
	entries, err := dir.ReadDir(-1)
	_ = dir.Close()
	if err != nil {
		return 0, err
	}
	var total int64
	for _, ent := range entries {
		if !strings.HasPrefix(ent.Name(), "snapshot-") {
			continue
		}
		info, err := snapshots.Lstat(ent.Name())
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if maxAge == 0 || time.Since(info.ModTime()) > maxAge {
			if err := snapshots.Remove(ent.Name()); err == nil {
				continue
			} else if maxAge == 0 {
				return 0, err
			}
		}
		total += info.Size()
	}
	return total, nil
}
