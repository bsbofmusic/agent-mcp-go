package main

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// errFileTooLarge is the shared rejection for a read or rewrite that exceeds
// max_file_bytes. It is returned from both the edit_file write path and the
// replaceWorkspaceText read-modify-write path so the wording stays identical.
var errFileTooLarge = errors.New("file too large: use file_transfer(action=prepare) for large binary files")

var errReplacementACL = errors.New("Windows requires matching file permissions for replacement")

// Serialize only the final snapshot check and publication across AMG writers.
// External processes do not participate. Reads, staging and sync stay parallel.
var workspacePublish sync.Mutex

// workspaceRelativePath validates lexical containment before any filesystem IO.
// os.Root then enforces containment while resolving symlinks, including races.
func workspaceRelativePath(c Config, absPath string) (string, error) {
	if !filepath.IsAbs(absPath) {
		return "", errors.New("workspace path must be absolute")
	}
	rel, err := filepath.Rel(filepath.Clean(c.WorkRoot), filepath.Clean(absPath))
	if err != nil || !filepath.IsLocal(rel) {
		return "", errors.New("path escapes configured work_root")
	}
	return rel, nil
}

func openWorkspaceRoot(c Config, absPath string) (*os.Root, string, error) {
	rel, err := workspaceRelativePath(c, absPath)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(c.WorkRoot)
	return root, rel, err
}

func openWorkspaceFile(c Config, absPath string) (*os.File, error) {
	root, rel, err := openWorkspaceRoot(c, absPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	// The returned file owns an independent descriptor and survives root.Close.
	return root.OpenFile(rel, os.O_RDONLY|nonblockReadFlag, 0)
}

// openRootRegularFile uses a nonblocking open on POSIX so a FIFO replacement
// cannot block waiting for a peer. Check the opened file before reading.
func openRootRegularFile(root *os.Root, name string, expected os.FileInfo) (*os.File, os.FileInfo, error) {
	file, err := root.OpenFile(name, os.O_RDONLY|nonblockReadFlag, 0)
	if err != nil {
		return nil, nil, err
	}
	opened, err := file.Stat()
	if err == nil && (!opened.Mode().IsRegular() || expected == nil || !os.SameFile(expected, opened)) {
		err = &os.PathError{Op: "open regular file", Path: name, Err: errors.New("file is not regular or changed after inspection")}
	}
	if err != nil {
		return nil, nil, errors.Join(err, file.Close())
	}
	return file, opened, nil
}

func readWorkspaceDirectory(c Config, absPath string) ([]os.DirEntry, error) {
	file, err := openWorkspaceFile(c, absPath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	entries, err := file.ReadDir(-1)
	// File.ReadDir uses directory order; keep the os.ReadDir name ordering.
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	return entries, err
}

func statWorkspacePath(c Config, absPath string) (os.FileInfo, error) {
	root, rel, err := openWorkspaceRoot(c, absPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Stat(rel)
}

func lstatWorkspacePath(c Config, absPath string) (os.FileInfo, error) {
	root, rel, err := openWorkspaceRoot(c, absPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Lstat(rel)
}

// stageRootFile creates an exclusively owned temporary file inside parent,
// sets its mode independent of umask, populates it via write, syncs and stats
// it, and closes it. On any failure the staged entry is removed.
func stageRootFile(parent *os.Root, prefix string, mode os.FileMode, write func(*os.File) error) (name string, info os.FileInfo, err error) {
	name = prefix + rand.Text()
	file, err := parent.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", nil, err
	}
	if err = file.Chmod(mode); err == nil {
		err = write(file)
	}
	if err == nil {
		err = file.Sync()
	}
	if err == nil {
		info, err = file.Stat()
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		removeErr := parent.Remove(name)
		return "", nil, errors.Join(err, removeErr)
	}
	return name, info, nil
}

// Keep the opened parent as the authority through staging and rename. A parent
// symlink changed after validation cannot redirect this write outside WorkRoot.
func atomicWorkspaceFile(c Config, path string, data []byte) error {
	root, rel, err := openWorkspaceRoot(c, path)
	if err != nil {
		return err
	}
	defer root.Close()
	directory, name := filepath.Dir(rel), filepath.Base(rel)
	if err := root.MkdirAll(directory, 0700); err != nil {
		return err
	}
	parent, err := root.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer parent.Close()
	mode := os.FileMode(0600)
	if info, err := parent.Lstat(name); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("write target must be a regular file")
		}
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return err
	}
	staged, _, err := stageRootFile(parent, ".agent-mcp-write-", mode, func(f *os.File) error {
		if err := checkReplacementACL(parent, name, f); err != nil {
			return err
		}
		_, err := f.Write(data)
		return err
	})
	if err != nil {
		return err
	}
	defer parent.Remove(staged)
	workspacePublish.Lock()
	defer workspacePublish.Unlock()
	return replaceRootFile(parent, staged, name)
}

// sameRegularFileSnapshot reports whether a and b describe the same regular
// file with identical mode, size and mtime. It is the shared identity check the
// replace path uses both after the read and immediately before the rename, so a
// swapped, resized, chmod-ed, re-touched or deleted leaf is refused.
func sameRegularFileSnapshot(a, b os.FileInfo) bool {
	return a.Mode().IsRegular() && b.Mode().IsRegular() && os.SameFile(a, b) &&
		a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func replaceWorkspaceText(c Config, path, oldText, newText string) error {
	return editWorkspaceText(c, path, []TextEdit{{OldText: oldText, NewText: newText}})
}

const maxTextEdits = 64

func applyTextEdits(data []byte, path string, edits []TextEdit, size int64) ([]byte, error) {
	type match struct {
		start, end  int
		replacement string
	}
	matches := make([]match, 0, len(edits))
	for i, edit := range edits {
		old := []byte(edit.OldText)
		first := bytes.Index(data, old)
		if first < 0 {
			return nil, fmt.Errorf("edits[%d]: old_text not found in %s", i, path)
		}
		// Searching from the next byte catches overlapping occurrences too.
		if bytes.Contains(data[first+1:], old) {
			if count := bytes.Count(data, old); count > 1 {
				return nil, fmt.Errorf("edits[%d]: old_text matched %d times in %s; provide more surrounding context for a unique match", i, count, path)
			}
			return nil, fmt.Errorf("edits[%d]: old_text matched multiple overlapping times in %s; provide more surrounding context for a unique match", i, path)
		}
		matches = append(matches, match{first, first + len(old), edit.NewText})
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].start < matches[j].start })
	for i := 1; i < len(matches); i++ {
		if matches[i].start < matches[i-1].end {
			return nil, errors.New("edit_file: old_text matches overlap")
		}
	}
	updated := make([]byte, 0, size)
	cursor := 0
	for _, m := range matches {
		updated = append(updated, data[cursor:m.start]...)
		updated = append(updated, m.replacement...)
		cursor = m.end
	}
	return append(updated, data[cursor:]...), nil
}

// editWorkspaceText performs all literal replacements inside an existing
// file. The parent directory is pinned once and the leaf is opened through it
// and validated as a regular file after the open, so a symlink is never
// followed out of work_root, a FIFO cannot block the read, and a parent
// symlink swapped after validation cannot redirect the rewrite. The staged
// file is renamed over the leaf only after a last-moment identity re-check,
// so a concurrent replacement is refused instead of clobbered, and
// parent.Remove(staged) cleans up without resurrecting a deleted file.
func editWorkspaceText(c Config, path string, edits []TextEdit) error {
	if len(edits) == 0 || len(edits) > maxTextEdits {
		return fmt.Errorf("edit_file requires 1-%d edits", maxTextEdits)
	}
	var removed, added int64
	for i, e := range edits {
		if e.OldText == "" {
			return fmt.Errorf("edits[%d]: old_text must not be empty", i)
		}
		removed += int64(len(e.OldText))
		added += int64(len(e.NewText))
		if removed > c.MaxFileBytes || added > c.MaxFileBytes {
			return errFileTooLarge
		}
	}
	root, rel, err := openWorkspaceRoot(c, path)
	if err != nil {
		return err
	}
	defer root.Close()
	directory, name := filepath.Dir(rel), filepath.Base(rel)
	parent, err := root.OpenRoot(directory)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("edit_file: %s does not exist", path)
		}
		return err
	}
	defer parent.Close()
	info, err := parent.Lstat(name)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("edit_file: %s does not exist", path)
		}
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("edit_file: %s is not a regular file", path)
	}
	if info.Size() > c.MaxFileBytes {
		return errFileTooLarge
	}
	file, opened, err := openRootRegularFile(parent, name, info)
	if err != nil {
		return err
	}
	if opened.Size() != info.Size() {
		_ = file.Close()
		return fmt.Errorf("edit_file: %s changed during read", path)
	}
	data, err := io.ReadAll(io.LimitReader(file, c.MaxFileBytes+1))
	end, statErr := file.Stat()
	_ = file.Close()
	if err != nil {
		return err
	}
	if statErr != nil {
		return statErr
	}
	if int64(len(data)) > c.MaxFileBytes {
		return errFileTooLarge
	}
	// A replace is a read-modify-write, not a transaction: check that the inode
	// and its directory entry still name the version that was read before the
	// staged rewrite can publish over a newer one.
	if !sameRegularFileSnapshot(info, end) || end.Size() != int64(len(data)) {
		return fmt.Errorf("edit_file: %s changed during read", path)
	}
	size := int64(len(data)) - removed + added
	if size > c.MaxFileBytes {
		return errFileTooLarge
	}
	updated, err := applyTextEdits(data, path, edits, size)
	if err != nil {
		return err
	}
	staged, _, err := stageRootFile(parent, ".agent-mcp-write-", info.Mode().Perm(), func(f *os.File) error {
		if err := checkReplacementACL(parent, name, f); err != nil {
			return err
		}
		_, err := f.Write(updated)
		return err
	})
	if err != nil {
		return err
	}
	defer parent.Remove(staged)
	workspacePublish.Lock()
	defer workspacePublish.Unlock()
	// Immediately before the rename, re-check the entry the rename would
	// replace: a file swapped, resized, chmod-ed, re-touched, or deleted after
	// the read must not be clobbered or resurrected.
	entry, err := parent.Lstat(name)
	if err != nil || !sameRegularFileSnapshot(info, entry) {
		return fmt.Errorf("edit_file: %s changed during edit", path)
	}
	return replaceRootFile(parent, staged, name)
}
