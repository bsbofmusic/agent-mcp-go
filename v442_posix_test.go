//go:build linux || darwin

package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPrivateTokenFileBoundsAndFIFO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	for _, n := range []int{16384, 16385} {
		if err := os.WriteFile(path, []byte(strings.Repeat("x", n)), 0600); err != nil {
			t.Fatal(err)
		}
		if data, err := readPrivateTokenFile(path); (n == 16384 && (err != nil || len(data) != n)) || (n > 16384 && err == nil) {
			t.Errorf("read %d bytes for size %d, err=%v", len(data), n, err)
		}
	}
	fifo := path + ".fifo"
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := readPrivateTokenFile(fifo); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("accepted a FIFO as a token file")
		}
	case <-time.After(time.Second):
		if f, err := os.OpenFile(fifo, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
		t.Fatal("waiting for a FIFO writer")
	}
}

func TestAtomicWriteRechecksTargetBeforePublication(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "target")
	done := make(chan error, 1)
	func() {
		workspacePublish.Lock()
		defer workspacePublish.Unlock()
		go func() { done <- atomicWorkspaceFile(Config{WorkRoot: root}, path, []byte("new")) }()
		// The first file in this empty directory is the staged write.
		deadline := time.Now().Add(3 * time.Second)
		for {
			entries, err := os.ReadDir(root)
			if err != nil || time.Now().After(deadline) {
				t.Fatalf("waiting for staged write: %v", err)
			}
			if len(entries) > 0 {
				break
			}
			time.Sleep(time.Millisecond)
		}
		if err := os.Symlink("missing", path); err != nil {
			t.Fatal(err)
		}
	}()
	if err := <-done; err == nil {
		t.Fatal("published over a newly installed symlink")
	}
	if dest, err := os.Readlink(path); err != nil || dest != "missing" {
		t.Fatalf("target changed: %q, %v", dest, err)
	}
}
