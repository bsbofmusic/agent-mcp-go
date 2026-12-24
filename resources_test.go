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
