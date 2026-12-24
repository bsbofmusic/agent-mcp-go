package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestV440ReadBudgets(t *testing.T) {
	app, server := coreBoundaryServer(t)
	client := contractClient(t, server)
	path := filepath.Join(app.config.Get().WorkRoot, "long.txt")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 5<<20)+"\r\nend"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ request, budget int }{{0, 65536}, {1024, 1024}, {100000, 100000}, {200000, 131072}} {
		args := map[string]any{"path": path}
		if tc.request != 0 {
			args["max_bytes"] = tc.request
		}
		res := coreBoundaryCall(t, client, "read_file", args)
		if res.IsError {
			t.Errorf("%d: %.150s", tc.request, toolText(res))
			continue
		}
		text := contractJSON(t, res.StructuredContent)["output"].(string)
		if len(text) > tc.budget || len(text) < tc.budget-256 || !strings.Contains(text, "size=5242885 bytes") || !strings.Contains(text, "byte_offset=") {
			t.Errorf("budget %d: %d bytes, suffix %q", tc.budget, len(text), text[max(0, len(text)-100):])
		}
	}
	res := coreBoundaryCall(t, client, "read_file", map[string]any{"path": path, "offset": 1})
	if res.IsError || contractJSON(t, res.StructuredContent)["output"] != "2\tend\n" {
		t.Fatalf("skip huge line: %.150s", toolText(res))
	}
}

func TestV440ReadContinuation(t *testing.T) {
	app, server := coreBoundaryServer(t)
	client := contractClient(t, server)
	path := filepath.Join(app.config.Get().WorkRoot, "utf8.txt")
	line := strings.Repeat("a茶🌏", 1024) + "尾"
	data := "one\r\n" + line + "\r\nend"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	read := func(offset, pos int) string {
		t.Helper()
		res := coreBoundaryCall(t, client, "read_file", map[string]any{"path": path, "offset": offset, "byte_offset": pos, "max_bytes": 1024, "limit": 1})
		if res.IsError {
			t.Fatal(toolText(res))
		}
		return contractJSON(t, res.StructuredContent)["output"].(string)
	}
	if got := read(0, 0); !strings.HasPrefix(got, "1\tone\n\n(showing lines 1-1;") || !strings.Contains(got, "request offset=1 for more") {
		t.Fatal(got)
	}
	var joined strings.Builder
	for pos := 0; ; {
		page := read(1, pos)
		body, note, ok := strings.Cut(page, "\n\n(")
		if !ok || len(page) > 1024 || !strings.HasPrefix(body, "2\t") || !utf8.ValidString(body) || strings.ContainsAny(body, "\r�") {
			t.Fatalf("bad page %q", page)
		}
		joined.WriteString(body[2:])
		if strings.Contains(note, "request offset=2 for more") {
			break
		}
		_, cursor, _ := strings.Cut(note, "byte_offset=")
		var next int
		if _, err := fmt.Sscanf(cursor, "%d", &next); err != nil || next <= pos || next != 5+joined.Len() || next >= 5+len(line) {
			t.Fatalf("bad cursor %q after %d bytes", note, joined.Len())
		}
		pos = next
	}
	if joined.String() != line || read(2, 0) != "3\tend\n" {
		t.Fatal("continuation lost or repeated content")
	}
}

func TestV440ReadInvalidUTF8Cursor(t *testing.T) {
	app, server := coreBoundaryServer(t)
	client := contractClient(t, server)
	path := filepath.Join(app.config.Get().WorkRoot, "invalid.txt")
	if err := os.WriteFile(path, []byte("x茶end"), 0600); err != nil {
		t.Fatal(err)
	}
	res := coreBoundaryCall(t, client, "read_file", map[string]any{"path": path, "byte_offset": 2, "max_bytes": 256})
	if !res.IsError || !strings.Contains(toolText(res), "UTF-8") {
		t.Fatalf("cursor inside a rune needs a clear error, got %.150s", toolText(res))
	}
}

func TestV440ReadImpossibleCursor(t *testing.T) {
	app, server := coreBoundaryServer(t)
	client := contractClient(t, server)
	path := filepath.Join(app.config.Get().WorkRoot, "cursor.txt")
	if err := os.WriteFile(path, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{{"path": path, "byte_offset": 4}, {"path": path, "byte_offset": 1, "offset": 2}} {
		if !coreBoundaryCall(t, client, "read_file", args).IsError {
			t.Error("accepted impossible cursor", args)
		}
	}
}
