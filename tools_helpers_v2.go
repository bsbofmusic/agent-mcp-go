package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (a *App) readFileWindow(ctx context.Context, in ReadInput) (*mcp.CallToolResult, TextOut, error) {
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
	r := bufio.NewScanner(f)
	r.Buffer(make([]byte, 4096), 4*1024*1024)
	var b strings.Builder
	last := in.Offset
	more := false
	for n := 0; ; n++ {
		if err := ctx.Err(); err != nil {
			return nil, TextOut{}, err
		}
		if !r.Scan() {
			break
		}
		if n < in.Offset {
			continue
		}
		if in.Limit > 0 && n-in.Offset >= in.Limit {
			more = true
			break
		}
		line := r.Text()
		if b.Len()+len(line)+128 > c.MaxOutputBytes {
			more = true
			if last == in.Offset {
				return nil, TextOut{}, errors.New("line exceeds max_output_bytes; raise the budget or use byte-oriented shell/transfer")
			}
			break
		}
		fmt.Fprintf(&b, "%d	%s\n", n+1, line)
		last = n + 1
	}
	if err = r.Err(); err != nil {
		return nil, TextOut{}, err
	}
	if more {
		fmt.Fprintf(&b, "\n(showing lines %d-%d; request offset=%d for more)\n", in.Offset+1, last, last)
	}
	return nil, TextOut{b.String()}, nil

}

func (a *App) listWorkspaceDirectory(ctx context.Context, in PathInput) (*mcp.CallToolResult, TextOut, error) {
	c := a.config.Get()
	p, e := resolveConfigPath(c, in.Path)
	if e != nil {
		return nil, TextOut{}, e
	}
	entries, e := readWorkspaceDirectory(c, p)
	if e != nil {
		return nil, TextOut{}, e
	}
	matcher := NewIgnoreMatcher(projectIgnoreRoot(c.WorkRoot, p), c.ignoreOptions())
	targetIgnored := matcher.IsIgnored(p, true)
	visible := make([]os.DirEntry, 0, len(entries))
	for _, ent := range entries {
		if targetIgnored || !matcher.IsIgnored(filepath.Join(p, ent.Name()), ent.IsDir()) {
			visible = append(visible, ent)
		}
	}
	if len(visible) == 0 {
		return nil, TextOut{"Directory is empty."}, nil
	}
	var b strings.Builder
	shown := 0
	for _, x := range visible {
		line := ""
		if x.IsDir() {
			line = fmt.Sprintf("dir\t-\t%s/\n", x.Name())
		} else {
			entryPath := filepath.Join(p, x.Name())
			if fi, err := statWorkspacePath(c, entryPath); err == nil {
				if fi.IsDir() {
					line = fmt.Sprintf("dir\t-\t%s/\n", x.Name())
				} else {
					line = fmt.Sprintf("file\t%s\t%s\n", codexSize(fi.Size()), x.Name())
				}
			} else if lfi, lerr := lstatWorkspacePath(c, entryPath); lerr == nil && lfi.Mode()&os.ModeSymlink != 0 {
				// Absolute or dangling symlinks (such as NixOS ~/.nix-profile) are
				// rejected by os.Root.Stat(RESOLVE_BENEATH); degrade that single entry
				// to symlink metadata rather than failing the whole directory listing.
				line = fmt.Sprintf("symlink\t-\t%s\n", x.Name())
			} else {
				return nil, TextOut{}, err
			}
		}
		if b.Len()+len(line)+128 > c.MaxOutputBytes {
			break
		}
		b.WriteString(line)
		shown++
	}
	if shown < len(visible) {
		fmt.Fprintf(&b, "\n(showing %d of %d entries; use find with mode=glob and a pattern for a filtered view)", shown, len(visible))
	}
	return nil, TextOut{strings.TrimSuffix(b.String(), "\n")}, nil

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
	mime := http.DetectContentType(b)
	if strings.HasSuffix(strings.ToLower(path), ".webp") && len(b) > 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP" {
		mime = "image/webp"
	}
	if strings.HasSuffix(strings.ToLower(path), ".bmp") && len(b) > 2 && string(b[:2]) == "BM" {
		mime = "image/bmp"
	}
	valid := map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true, "image/bmp": true}
	if !valid[mime] {
		return nil, fmt.Errorf("unsupported image content type %q", mime)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{MIMEType: mime, Data: b}}}, nil

}
