package main

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"syscall"
)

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
	return root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

// openRootRegularFile cannot block waiting for a FIFO peer if a regular entry
// is replaced after inspection. Validate the opened descriptor before any read;
// checking the earlier path or DirEntry alone does not validate this inode.
func openRootRegularFile(root *os.Root, name string, expected os.FileInfo) (*os.File, os.FileInfo, error) {
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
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
		_, err := f.Write(data)
		return err
	})
	if err != nil {
		return err
	}
	defer parent.Remove(staged)
	return parent.Rename(staged, name)
}
