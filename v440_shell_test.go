package main

import (
	"context"
	"math"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestV440ShellLimits(t *testing.T) {
	for _, action := range []string{"exec", "argv"} {
		for _, tc := range []struct {
			name                 string
			global, tokens, want int
		}{
			{"default", 65536, 0, 32768},
			{"global", 4096, 0, 4096},
			{"floor", 4096, 1, 256},
			{"below floor", 128, 1, 128},
			{"overflow", 4096, math.MaxInt, 4096},
			{"smaller", 65536, 256, 1024},
			{"larger", 65536, 10000, 40000},
			{"capped", 4096, 10000, 4096},
		} {
			t.Run(action+"/"+tc.name, func(t *testing.T) {
				app, _, _ := testApp(t)
				app.config.mu.Lock()
				app.config.cfg.MaxOutputBytes = tc.global
				app.config.mu.Unlock()
				cmd := "printf 'BEGIN%025000d%025000dEND' 0 0"
				args := map[string]any{"action": action}
				if action == "argv" {
					args["command"] = "sh"
					args["args"] = []string{"-c", cmd}
				} else {
					args["cmd"] = cmd
				}
				if tc.tokens > 0 {
					args["max_output_tokens"] = tc.tokens
				}
				obj, text, res := shellTextOf(t, app, args)
				if count := obj["original_token_count"]; count != float64(12502) { // 50008 raw bytes
					t.Errorf("original_token_count=%v", count)
				}
				got, _ := obj["output"].(string)
				got = strings.TrimSuffix(got, "\n[truncated]\n\nexit code: 0")
				if res.IsError || obj["truncated"] != true || strings.Count(text, "[truncated]") != 1 {
					t.Fatalf("error=%v truncated=%v markers=%d", res.IsError, obj["truncated"], strings.Count(text, "[truncated]"))
				}
				if len(got) != tc.want || !strings.HasPrefix(got, "BEGIN") || !strings.HasSuffix(got, "END") {
					t.Fatalf("want both ends in %d bytes, got %d bytes", tc.want, len(got))
				}
				if i := strings.Index(got, "omitted"); i < tc.want*18/100 || i > tc.want*22/100 {
					t.Errorf("omission offset=%d", i)
				}
			})
		}
	}
}

func TestV440ShellWindow(t *testing.T) {
	app, _, _ := testApp(t)
	s, err := app.sessions.start(app.config.Get(), CommandInput{Cmd: "true", MaxOutputTokens: 32})
	if err != nil {
		t.Fatal(err)
	}
	<-s.done
	b := s.output
	exact := strings.Repeat("界", 85) + "a"
	b.Write([]byte(exact))
	if got, tr := b.Snapshot(); got != exact || tr {
		t.Fatal("exact fit changed")
	}
	for _, v := range []byte(strings.Repeat("🍵界", 100) + "final") {
		b.Write([]byte{v})
	}
	got, tr := b.Snapshot()
	if !tr || len(got) > 256 || !utf8.ValidString(got) || strings.ContainsRune(got, utf8.RuneError) || !strings.HasPrefix(got, "界界") || !strings.HasSuffix(got, "🍵界final") {
		t.Fatalf("snapshot=%q truncated=%v", got, tr)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.waitContext(ctx, 250); err != context.Canceled {
		t.Fatal(err)
	}
	if out := s.wait(250); out.Output != got || !out.Truncated || out.OriginalTokenCount != 241 {
		t.Fatal("poll lost retained output")
	}
	b.Write([]byte("fresh"))
	if out := s.snapshot(); out.Output != "fresh" || out.Truncated || out.OriginalTokenCount != 2 {
		t.Fatal("drain did not reset window")
	}
}
