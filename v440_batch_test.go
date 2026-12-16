package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestV440ConcurrentEditsKeepAcknowledgedChanges(t *testing.T) {
	root := t.TempDir()
	c := Config{WorkRoot: root, MaxFileBytes: 1024}
	path := filepath.Join(root, "shared")
	const original = "abcdefghijklmnop"
	for range 12 {
		if err := os.WriteFile(path, []byte(original), 0600); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		want := []byte(original)
		for i, ch := range original {
			wg.Go(func() {
				<-start
				next := strings.ToUpper(string(ch))
				if err := editWorkspaceText(c, path, []TextEdit{{OldText: string(ch), NewText: next}}); err == nil {
					want[i] = next[0]
				}
			})
		}
		close(start)
		wg.Wait()
		if got, err := os.ReadFile(path); err != nil || string(got) != string(want) || string(got) == original {
			t.Fatalf("got %s, acknowledged %s (%v)", got, want, err)
		}
	}
}

func TestV440Batch(t *testing.T) {
	app, _, _ := testApp(t)
	cs := contractClient(t, newTestToolsServer(t, app))
	path := filepath.Join(app.config.Get().WorkRoot, "batch.txt")
	type edit = map[string]any
	pair := func(old, next string) edit { return edit{"old_text": old, "new_text": next} }
	call := func(edits []edit) (bool, string) {
		t.Helper()
		res := callTool(t, cs, "edit_file", map[string]any{"mode": "batch", "path": "batch.txt", "edits": edits})
		return res.IsError, toolText(res)
	}
	const original = "aaaBCDE!"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	many := make([]edit, 65)
	for i := range many {
		many[i] = pair("B", "b")
	}
	for _, tc := range []struct {
		name  string
		edits []edit
		want  string
	}{
		{"empty", []edit{}, "edits"},
		{"null", nil, "edits"},
		{"too many", many, "64"},
		{"omitted target", []edit{{"new_text": "x"}}, "old_text"},
		{"null target", []edit{{"old_text": nil, "new_text": "x"}}, "old_text"},
		{"omitted replacement", []edit{{"old_text": "B"}}, "new_text"},
		{"null replacement", []edit{{"old_text": "B", "new_text": nil}}, "new_text"},
		{"empty target", []edit{pair("", "x")}, "old_text"},
		{"overlapping occurrences", []edit{pair("aa", "x")}, "overlapping"},
		{"intersecting ranges", []edit{pair("CD", "x"), pair("BC", "y")}, "overlap"},
		{"duplicate range", []edit{pair("B", "x"), pair("B", "y")}, "overlap"},
		{"no cascading", []edit{pair("B", "x"), pair("x", "y")}, "not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed, text := call(tc.edits)
			if !failed || !strings.Contains(text, tc.want) {
				t.Errorf("want error containing %q, got %s", tc.want, text)
			}
			after, err := os.Stat(path)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("rejected batch replaced file: %v", err)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != original {
				t.Fatalf("rejected batch changed file: %q %v", data, err)
			}
		})
	}
	if failed, text := call([]edit{pair("DE", "BC"), pair("aaa", ""), pair("BC", "长")}); failed {
		t.Fatal(text)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "长BC!" {
		t.Fatalf("batch = %q %v", data, err)
	}
}

func TestV440BatchSize(t *testing.T) {
	root := t.TempDir()
	app := &App{config: &ConfigStore{cfg: Config{WorkRoot: root, StateDir: t.TempDir(), MaxFileBytes: 4}}}
	cs := contractClient(t, newTestToolsServer(t, app))
	path := filepath.Join(root, "limit")
	for _, tc := range []struct {
		input, first, second, want string
		reject                     bool
	}{
		{"abcde", "", "", "abcde", true},
		{"abcd", "ab", "b", "abcd", true},
		{"abcd", "abc", "de", "abcd", true},
		{"abcd", "xy", "", "xycd", false},
	} {
		if err := os.WriteFile(path, []byte(tc.input), 0600); err != nil {
			t.Fatal(err)
		}
		res := callTool(t, cs, "edit_file", map[string]any{
			"mode": "batch", "path": "limit",
			"edits": []map[string]string{
				{"old_text": "a", "new_text": tc.first},
				{"old_text": "b", "new_text": tc.second},
			},
		})
		if res.IsError != tc.reject || (tc.reject && !strings.Contains(toolText(res), "too large")) {
			t.Errorf("%+v: %s", tc, toolText(res))
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != tc.want {
			t.Fatalf("%+v: %q %v", tc, data, err)
		}
	}
}
