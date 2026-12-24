package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestEmbeddedResourceReadErrors(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "big"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxEmbeddedResourceBytes + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if _, err := readResourceBlob(f); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("oversized file: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := readResourceBlob(f); !errors.Is(err, os.ErrClosed) {
		t.Errorf("stat failure lost its cause: %v", err)
	}
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := readResourceBlob(d); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Errorf("directory: %v", err)
	}
}

func TestEmbeddedResourceReadSlots(t *testing.T) {
	a, _ := boundaryApp(t)
	file := writeTreeFixture(t, a.config.Get().WorkRoot, "small", "data")
	out, err := a.exportFile(t.Context(), ExportInput{Path: file})
	if err != nil {
		t.Fatal(err)
	}
	uri := "agentmcp://artifact/" + filepath.Base(out.URL)
	synctest.Test(t, func(t *testing.T) {
		slots := make(chan struct{}, 1)
		slots <- struct{}{}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := a.readExportResource(ctx, uri, slots); !errors.Is(err, context.DeadlineExceeded) || len(slots) != 1 {
			t.Fatalf("waiting for a full read slot: %v, slots held %d", err, len(slots))
		}
	})
	slots := make(chan struct{}, 1)
	if _, err := a.readExportResource(t.Context(), "agentmcp://artifact/"+strings.Repeat("0", 40), slots); err == nil || len(slots) != 0 {
		t.Fatalf("unavailable export leaked a slot: %v", err)
	}
	read, err := a.readExportResource(t.Context(), uri, slots)
	if err != nil || len(read.Contents) != 1 || string(read.Contents[0].Blob) != "data" || len(slots) != 0 {
		t.Fatalf("reading after cancellation: %v, %v, slots held %d", read, err, len(slots))
	}
}

func TestEmbeddedResourceRejectsBusyUploadBeforeQueueing(t *testing.T) {
	a, _ := boundaryApp(t)
	id, err := a.transfers.create("upload", filepath.Join(a.config.Get().WorkRoot, "out"), 8)
	if err != nil {
		t.Fatal(err)
	}
	unlock, ok := a.transfers.lockUpload(id)
	if !ok {
		t.Fatal("missing upload ticket")
	}
	uri := "agentmcp://artifact/" + id
	slots := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := a.readExportResource(t.Context(), uri, slots); err == nil || err.Error() != mcp.ResourceNotFoundError(uri).Error() {
			t.Errorf("busy upload returned as a resource: %v", err)
		}
		if _, _, err := a.transfers.openDownload(id); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("busy upload returned as a download: %v", err)
		}
	}()
	select {
	case <-done:
		defer unlock()
		if len(slots) != 0 {
			t.Fatal("busy upload retained a read slot")
		}
	case <-time.After(time.Second):
		held := len(slots)
		unlock()
		<-done
		t.Fatalf("resource read blocked on upload, slots held %d", held)
	}
	// Even a full queue must not delay rejection of an invalid resource.
	slots <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.readExportResource(ctx, uri, slots); err == nil || err.Error() != mcp.ResourceNotFoundError(uri).Error() {
		t.Fatalf("upload queued for a read slot: %v", err)
	}
}
