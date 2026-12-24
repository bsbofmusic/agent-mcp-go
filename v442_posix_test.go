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
		<-done
		t.Fatal("waiting for a FIFO writer")
	}
}

func changeDuringWrite(t *testing.T, path string, change func() error) (result error) {
	t.Helper()
	root := filepath.Dir(path)
	done := make(chan error, 1)
	workspacePublish.Lock()
	defer func() {
		workspacePublish.Unlock()
		result = <-done
	}()
	go func() { done <- atomicWorkspaceFile(Config{WorkRoot: root}, path, []byte("new")) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		staged, err := filepath.Glob(filepath.Join(root, ".agent-mcp-write-*"))
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("waiting for staged write: %v", err)
		}
		if len(staged) > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if err := change(); err != nil {
		t.Fatal(err)
	}
	return
}

func TestAtomicWriteRechecksTargetBeforePublication(t *testing.T) {
	path := filepath.Join(t.TempDir(), "target")
	if err := changeDuringWrite(t, path, func() error { return os.Symlink("missing", path) }); err == nil {
		t.Fatal("published over a newly installed symlink")
	}
	if dest, err := os.Readlink(path); err != nil || dest != "missing" {
		t.Fatalf("target changed: %q, %v", dest, err)
	}
}

func TestAtomicWriteRechecksPermissionsBeforePublication(t *testing.T) {
	path := writeTreeFixture(t, t.TempDir(), "target", "original")
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if err := changeDuringWrite(t, path, func() error { return os.Chmod(path, 0600) }); err == nil {
		t.Fatal("published with stale permissions")
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0600 {
		t.Fatalf("target permissions changed: %v, %v", fi, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "original" {
		t.Fatalf("target overwritten: %q, %v", data, err)
	}
}

func TestFinishedSessionsPrunedOnStartAndExit(t *testing.T) {
	app, _, _ := testApp(t)
	m := NewSessionManager()
	now := time.Now()
	m.sessions[0] = &Session{finished: now.Add(-time.Hour), output: &boundedBuffer{}}
	for id := int64(1); id <= 65; id++ {
		m.sessions[id] = &Session{finished: now.Add(time.Duration(id-100) * time.Second), output: &boundedBuffer{}}
	}
	// Hold the new session open until the start-time eviction is observable.
	s, err := m.start(app.config.Get(), CommandInput{Cmd: "read line"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.stop()
	for _, id := range []int64{0, 1} {
		if _, err := m.get(id); err == nil {
			t.Errorf("kept old session %d on start", id)
		}
	}
	if _, err := m.get(2); err != nil {
		t.Fatal("running session counted against finished limit")
	}
	if err := s.write("done\n"); err != nil {
		t.Fatal(err)
	}
	<-s.done
	if _, err := m.get(2); err == nil || len(m.sessions) != 64 || m.sessions[s.ID] != s {
		t.Fatalf("expected newest 64 sessions after exit, got %d", len(m.sessions))
	}
}

func TestFinishedSessionsBoundRetainedOutput(t *testing.T) {
	app, _, _ := testApp(t)
	m := NewSessionManager()
	for id := int64(1); id <= 5; id++ {
		b := newShellBuffer(4<<20, 1<<20)
		b.b.Grow(b.limit) // A drained buffer still holds this allocation.
		m.sessions[id] = &Session{finished: time.Now().Add(-time.Minute + time.Duration(id)*time.Second), output: b}
	}
	s, err := m.start(app.config.Get(), CommandInput{Cmd: "true"})
	if err != nil {
		t.Fatal(err)
	}
	<-s.done
	if len(m.sessions) != 5 || m.sessions[1] != nil || m.sessions[2] == nil {
		t.Fatalf("expected only oldest output evicted, got %d sessions", len(m.sessions))
	}
}
