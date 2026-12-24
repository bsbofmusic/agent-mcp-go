package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestTransferFirstUploadFailureResetsStage(t *testing.T) {
	for _, tc := range []struct {
		method, name string
		body         io.Reader
		status       int
		retry        string
	}{
		{"PUT", "interrupted", transferReadFailure{}, 400, "PUT"},
		{"PUT", "timeout", iotest.ErrReader(fmt.Errorf("read: %w", context.DeadlineExceeded)), 408, "PUT"},
		{"PATCH", "empty", strings.NewReader(""), 400, "PATCH"},
		{"PATCH", "interrupted", io.MultiReader(strings.NewReader("ab"), transferReadFailure{}), 400, "PUT"},
		{"PATCH", "timeout", iotest.ErrReader(fmt.Errorf("read: %w", os.ErrDeadlineExceeded)), 408, "PATCH"},
		{"PATCH", "oversized", strings.NewReader("1234"), 413, "PUT"},
		{"PATCH", "sync", strings.NewReader("ab"), 500, "PATCH"},
	} {
		t.Run(tc.method+"/"+tc.name, func(t *testing.T) {
			state, root := t.TempDir(), t.TempDir()
			m, err := NewTransferManagerWithState(state)
			if err != nil {
				t.Fatal(err)
			}
			defer m.close()
			dest := filepath.Join(root, "out")
			id, err := m.create("upload", dest, 8)
			if err != nil {
				t.Fatal(err)
			}
			defer m.forget(id)
			a := &App{transfers: m}
			item, _ := m.get(id)
			var stage *os.File
			body := &boundarySwitchReader{Reader: tc.body, fn: func() { stage = item.resource.file }}
			if tc.name == "sync" {
				// Close after the last write and before Sync.
				body.Reader = io.MultiReader(tc.body, &boundarySwitchReader{Reader: http.NoBody, fn: func() {
					if err := stage.Close(); err != nil {
						t.Fatal(err)
					}
				}})
			}
			w := boundaryRequest(a, id, tc.method, 0, 3, body)
			if w.Code != tc.status || (tc.method == "PATCH" && w.Header().Get("Upload-Offset") != "0") {
				t.Errorf("status=%d offset=%q: %s", w.Code, w.Header().Get("Upload-Offset"), w.Body.String())
			}
			if stage == nil {
				t.Fatal("fixture did not open a stage")
			}
			if _, err := stage.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Errorf("stage left open: %v", err)
			}
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
				t.Errorf("upload left files: %v %v", entries, err)
			}
			if _, err := os.Stat(filepath.Join(state, chunkLedgerFileName)); !os.IsNotExist(err) {
				t.Errorf("upload left ledger: %v", err)
			}
			item, ok := m.get(id)
			if !ok || item.offset != 0 || item.total != 0 || item.resource.file != nil || item.resource.staged != "" || item.resource.stagedPath != "" {
				t.Error("upload ticket was not reset")
			}
			if w := boundaryRequest(a, id, tc.retry, 0, 5, strings.NewReader("retry")); w.Code != 200 {
				t.Fatalf("retry %s: %d %s", tc.retry, w.Code, w.Body.String())
			}
			if b, err := os.ReadFile(dest); err != nil || string(b) != "retry" {
				t.Fatalf("retry bytes=%q err=%v", b, err)
			}
		})
	}
}

func TestTransferChunkReadStopsAtRemainingPlusOne(t *testing.T) {
	m := NewTransferManager()
	src := strings.NewReader("123456789")
	body := m.newUploadBodyReader(httptest.NewRecorder(), io.NopCloser(src), 3)
	defer body.clear()
	n, err := io.Copy(io.Discard, body)
	var tooLarge *http.MaxBytesError
	if n != 3 || !errors.As(err, &tooLarge) || tooLarge.Limit != 3 || src.Len() != 5 {
		t.Fatalf("limit+1: n=%d remaining=%d err=%v", n, src.Len(), err)
	}
	id, err := m.create("upload", filepath.Join(t.TempDir(), "out"), 64)
	if err != nil {
		t.Fatal(err)
	}
	defer m.forget(id)
	a := &App{transfers: m}
	if w := boundaryRequest(a, id, "PATCH", 0, 6, strings.NewReader("abc")); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	src.Reset("123456789")
	w := boundaryRequest(a, id, "PATCH", 3, 6, io.NopCloser(src))
	if w.Code != 413 || w.Header().Get("Upload-Offset") != "3" || src.Len() != 5 {
		t.Fatalf("oversized chunk: status=%d offset=%q unread=%d", w.Code, w.Header().Get("Upload-Offset"), src.Len())
	}
	if w := boundaryRequest(a, id, "PATCH", 3, 6, strings.NewReader("def")); w.Code != 200 {
		t.Fatalf("retry: %d %s", w.Code, w.Body.String())
	}
}

func TestTransferDownloadStatusAfterPrepare(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "source")
	boundaryWrite(t, path, "abc")
	m := NewTransferManager()
	id, err := m.prepareWorkspace(Config{WorkRoot: root, MaxFileBytes: 3}, TransferInput{Direction: "download", Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer m.forget(id)
	check := func(want int) {
		t.Helper()
		for _, method := range []string{"GET", "HEAD"} {
			if w := boundaryRequest(&App{transfers: m}, id, method, 0, 0, nil); w.Code != want {
				t.Errorf("%s: got %d, want %d", method, w.Code, want)
			}
		}
	}
	check(200)
	boundaryWrite(t, path, "abcd")
	check(413)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check(404)
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	check(404)
}

func TestTransferExpiryCleansOutsideRegistryLock(t *testing.T) {
	for _, via := range []string{"sweep", "get", "add"} {
		t.Run(via, func(t *testing.T) {
			m := NewTransferManager()
			path := filepath.Join(t.TempDir(), "out")
			id, err := m.create("upload", path, 8)
			if err != nil {
				t.Fatal(err)
			}
			if w := boundaryRequest(&App{transfers: m}, id, "PATCH", 0, 6, strings.NewReader("abc")); w.Code != 200 {
				t.Fatal(w.Body.String())
			}
			item := m.tickets[id]
			item.expiry = time.Now().Add(-time.Second)
			m.tickets[id] = item
			cleaned := false
			item.resource.onStageRemoved = func(string) {
				cleaned = true
				if !m.mu.TryLock() {
					t.Error("stage cleanup held registry lock")
					return
				}
				m.mu.Unlock()
			}
			switch via {
			case "sweep":
				m.sweepExpired()
			case "get":
				if _, ok := m.get(id); ok {
					t.Fatal("expired ticket returned")
				}
			case "add":
				next, err := m.create("upload", path, 8)
				if err != nil {
					t.Fatal(err)
				}
				m.forget(next)
			}
			if !cleaned || len(m.tickets) != 0 || len(m.uploadLocks) != 0 {
				t.Fatal("expired ticket or stage retained")
			}
		})
	}
}
