package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestV442ListSkipsVanishedFiles(t *testing.T) {
	app, _ := coreBoundaryServer(t)
	c := app.config.Get()
	root, err := os.OpenRoot(c.WorkRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, rel := range []string{".", "sub"} {
		dir := filepath.Join(c.WorkRoot, rel)
		gone := writeTreeFixture(t, dir, "gone", "gone")
		writeTreeFixture(t, dir, "kept", "here")
		entries, err := readRootDirectory(root, rel)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(gone); err != nil {
			t.Fatal(err)
		}
		out, err := directoryListing(root, rel, entries, c.MaxOutputBytes)
		if err != nil || out.Output != "file\t4B\tkept" {
			t.Fatalf("%s changed during listing: %q, %v", rel, out.Output, err)
		}
	}
}

func TestV442ReadInvalidUTF8(t *testing.T) {
	app, server := coreBoundaryServer(t)
	client := contractClient(t, server)
	path := filepath.Join(app.config.Get().WorkRoot, "mixed.txt")
	read := func(t *testing.T, offset, pos int) string {
		t.Helper()
		res := coreBoundaryCall(t, client, "read_file", map[string]any{
			"path": path, "max_bytes": 256, "offset": offset, "byte_offset": pos,
		})
		if res.IsError {
			t.Fatal(toolText(res))
		}
		text := contractJSON(t, res.StructuredContent)["output"].(string)
		if len(text) > 256 || !utf8.ValidString(text) {
			t.Fatalf("invalid page of %d bytes: %q", len(text), text)
		}
		return text
	}
	write := func(t *testing.T, s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("one replacement per bad byte", func(t *testing.T) {
		write(t, "a\xff\x80茶\r\nend")
		if got := read(t, 0, 0); got != "1\ta��茶\n2\tend\n" {
			t.Fatalf("unexpected text %q", got)
		}
	})
	t.Run("expansion changes page and raw cursor", func(t *testing.T) {
		const first = "one\r\n"
		prefix := strings.Repeat("\xff", 30) + "a"
		write(t, first+prefix+"茶end\r\n")
		if got := read(t, 0, 0); !strings.HasPrefix(got, "1\tone\n\n(showing lines 1-1;") || !strings.Contains(got, "request offset=1 for more") {
			t.Fatalf("next line did not fit after repair: %q", got)
		}
		pos := len(first) + len(prefix)
		got := read(t, 1, 0)
		if !strings.HasPrefix(got, "2\t"+strings.Repeat("�", 30)+"a\n\n(partial line 2;") || !strings.Contains(got, fmt.Sprintf("offset=1 byte_offset=%d for more", pos)) {
			t.Fatalf("wrong raw cursor or split rune: %q", got)
		}
		if got := read(t, 1, pos); got != "2\t茶end\n" {
			t.Fatalf("unexpected continuation %q", got)
		}
	})
	t.Run("long run of stray continuation bytes", func(t *testing.T) {
		write(t, "x"+strings.Repeat("\x80", 1024))
		got := read(t, 0, 0)
		if !strings.HasPrefix(got, "1\tx"+strings.Repeat("�", 30)+"\n\n(") || !strings.Contains(got, "byte_offset=31 for more") {
			t.Fatalf("replacement budget did not advance: %q", got)
		}
		for _, pos := range []int{31, 62} {
			got = read(t, 0, pos)
			if !strings.HasPrefix(got, "1\t"+strings.Repeat("�", 31)+"\n\n(") || !strings.Contains(got, fmt.Sprintf("byte_offset=%d for more", pos+31)) {
				t.Fatalf("continuation at %d did not advance: %q", pos, got)
			}
		}
	})
	t.Run("bad byte on a later line", func(t *testing.T) {
		write(t, strings.Repeat("a", 100)+"\nx\xe9y\n")
		if got := read(t, 0, 0); !strings.Contains(got, "byte_offset=93 for more") {
			t.Fatalf("expected split line: %q", got)
		}
		if got := read(t, 0, 93); got != "1\taaaaaaa\n2\tx�y\n" {
			t.Fatalf("unexpected continuation: %q", got)
		}
	})
}
