package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTransferUploadDefaultTimeouts(t *testing.T) {
	m := NewTransferManager()
	idle, maxDur := m.uploadReadTimeouts()
	if idle != 60*time.Second || maxDur != 600*time.Second {
		t.Fatalf("unexpected default upload timeouts: idle=%s max=%s", idle, maxDur)
	}
}

func TestTransferUploadSlidingIdleDeadlineAllowsSlowProgress(t *testing.T) {
	for _, method := range []string{http.MethodPatch, http.MethodPut} {
		t.Run(method, func(t *testing.T) {
			m := NewTransferManager()
			m.uploadIdleTimeout = 200 * time.Millisecond
			m.uploadMaxDuration = 5 * time.Second
			srv := httptest.NewServer(m.handler(nil))
			defer srv.Close()

			dest := filepath.Join(t.TempDir(), "slow.bin")
			id, err := m.create("upload", dest, 1024)
			if err != nil {
				t.Fatal(err)
			}

			client := srv.Client()
			// For PATCH, land an initial fast chunk first, then stream a second
			// chunk whose total duration (>360ms) exceeds the 200ms idle window.
			prefix := ""
			if method == http.MethodPatch {
				prefix = "ab"
				req, err := http.NewRequest(http.MethodPatch, srv.URL+"/transfer/"+id, strings.NewReader(prefix))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Upload-Offset", "0")
				req.Header.Set("Upload-Length", "16")
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("initial chunk failed: %d %s", resp.StatusCode, body)
				}
			}

			parts := []string{"01", "23", "45", "67", "89", "cd", "ef"}
			pr, pw := io.Pipe()
			go func() {
				defer pw.Close()
				for _, part := range parts {
					time.Sleep(60 * time.Millisecond)
					if _, err := pw.Write([]byte(part)); err != nil {
						return
					}
				}
			}()

			req, err := http.NewRequest(method, srv.URL+"/transfer/"+id, pr)
			if err != nil {
				t.Fatal(err)
			}
			if method == http.MethodPatch {
				req.Header.Set("Upload-Offset", strconv.Itoa(len(prefix)))
				req.Header.Set("Upload-Length", strconv.Itoa(len(prefix)+14))
			}

			start := time.Now()
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("slow continuous %s failed after %s: %v", method, time.Since(start), err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("slow continuous %s status=%d body=%s elapsed=%s", method, resp.StatusCode, body, time.Since(start))
			}

			want := prefix + strings.Join(parts, "")
			sum := sha256.Sum256([]byte(want))
			if !strings.Contains(string(body), hex.EncodeToString(sum[:])) {
				t.Fatalf("missing expected sha256 in receipt: %s", body)
			}
			got, err := os.ReadFile(dest)
			if err != nil || string(got) != want {
				t.Fatalf("uploaded bytes=%q want=%q err=%v", got, want, err)
			}

			// Verify a follow-up request over the same keep-alive client succeeds
			// (the previous upload cleared its per-request read deadline).
			dest2 := filepath.Join(t.TempDir(), "followup.bin")
			id2, err := m.create("upload", dest2, 1024)
			if err != nil {
				t.Fatal(err)
			}
			req2, err := http.NewRequest(http.MethodPut, srv.URL+"/transfer/"+id2, strings.NewReader("ok"))
			if err != nil {
				t.Fatal(err)
			}
			resp2, err := client.Do(req2)
			if err != nil {
				t.Fatalf("follow-up request failed: %v", err)
			}
			_, _ = io.ReadAll(resp2.Body)
			resp2.Body.Close()
			if resp2.StatusCode != http.StatusOK {
				t.Fatalf("follow-up status=%d", resp2.StatusCode)
			}
		})
	}
}

func TestTransferUploadIdleTimeoutAbortsStalledStreamAndRollsBack(t *testing.T) {
	t.Run("PATCH", func(t *testing.T) {
		m := NewTransferManager()
		m.uploadIdleTimeout = 150 * time.Millisecond
		m.uploadMaxDuration = 5 * time.Second
		srv := httptest.NewServer(m.handler(nil))
		defer srv.Close()

		dest := filepath.Join(t.TempDir(), "stalled-chunk.bin")
		id, err := m.create("upload", dest, 1024)
		if err != nil {
			t.Fatal(err)
		}

		// Chunk 1 succeeds at offset 0..3.
		req1, err := http.NewRequest(http.MethodPatch, srv.URL+"/transfer/"+id, strings.NewReader("abc"))
		if err != nil {
			t.Fatal(err)
		}
		req1.Header.Set("Upload-Offset", "0")
		req1.Header.Set("Upload-Length", "9")
		resp1, err := srv.Client().Do(req1)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(resp1.Body)
		resp1.Body.Close()
		if resp1.StatusCode != http.StatusOK {
			t.Fatalf("chunk 1 failed: %d", resp1.StatusCode)
		}

		// Chunk 2 sends partial bytes then stalls until the server aborts it.
		pr, pw := io.Pipe()
		done := make(chan struct{})
		go func() {
			defer pw.Close()
			_, _ = pw.Write([]byte("de"))
			<-done
		}()
		defer func() {
			close(done)
			_ = pw.Close()
		}()

		req2, err := http.NewRequest(http.MethodPatch, srv.URL+"/transfer/"+id, pr)
		if err != nil {
			t.Fatal(err)
		}
		req2.Header.Set("Upload-Offset", "3")
		req2.Header.Set("Upload-Length", "9")

		start := time.Now()
		resp2, err := srv.Client().Do(req2)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("stalled chunk request transport error: %v", err)
		}
		body2, _ := io.ReadAll(resp2.Body)
		resp2.Body.Close()
		if resp2.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("stalled chunk status=%d body=%s", resp2.StatusCode, body2)
		}
		if !resp2.Close {
			t.Fatalf("stalled chunk must set Connection: close to avoid body-drain hangs")
		}
		if elapsed > 2*time.Second {
			t.Fatalf("stalled chunk took too long to time out: %s", elapsed)
		}

		// Stage file must be truncated back to offset 3 and ticket must remain retryable.
		item, ok := m.get(id)
		if !ok || item.offset != 3 || item.resource == nil || item.resource.file == nil {
			t.Fatalf("ticket state lost after timeout: ok=%v offset=%d", ok, item.offset)
		}
		fi, err := item.resource.file.Stat()
		if err != nil || fi.Size() != 3 {
			t.Fatalf("stage file not truncated to off=3: size=%v err=%v", fi, err)
		}

		// Retrying chunk 2 from offset 3 must complete cleanly.
		req3, err := http.NewRequest(http.MethodPatch, srv.URL+"/transfer/"+id, strings.NewReader("defghi"))
		if err != nil {
			t.Fatal(err)
		}
		req3.Header.Set("Upload-Offset", "3")
		req3.Header.Set("Upload-Length", "9")
		resp3, err := srv.Client().Do(req3)
		if err != nil {
			t.Fatal(err)
		}
		body3, _ := io.ReadAll(resp3.Body)
		resp3.Body.Close()
		sum := sha256.Sum256([]byte("abcdefghi"))
		if resp3.StatusCode != http.StatusOK || !strings.Contains(string(body3), hex.EncodeToString(sum[:])) {
			t.Fatalf("retry chunk 2 failed: status=%d body=%s", resp3.StatusCode, body3)
		}
		got, err := os.ReadFile(dest)
		if err != nil || string(got) != "abcdefghi" {
			t.Fatalf("final file=%q err=%v", got, err)
		}
	})

	t.Run("PUT", func(t *testing.T) {
		m := NewTransferManager()
		m.uploadIdleTimeout = 150 * time.Millisecond
		m.uploadMaxDuration = 5 * time.Second
		srv := httptest.NewServer(m.handler(nil))
		defer srv.Close()

		dir := t.TempDir()
		dest := filepath.Join(dir, "stalled-put.bin")
		id, err := m.create("upload", dest, 1024)
		if err != nil {
			t.Fatal(err)
		}

		pr, pw := io.Pipe()
		done := make(chan struct{})
		go func() {
			defer pw.Close()
			_, _ = pw.Write([]byte("partial"))
			<-done
		}()
		defer func() {
			close(done)
			_ = pw.Close()
		}()

		req, err := http.NewRequest(http.MethodPut, srv.URL+"/transfer/"+id, pr)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		resp, err := srv.Client().Do(req)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("stalled PUT transport error: %v", err)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("stalled PUT status=%d", resp.StatusCode)
		}
		if !resp.Close {
			t.Fatalf("stalled PUT must set Connection: close to avoid body-drain hangs")
		}
		if elapsed > 2*time.Second {
			t.Fatalf("stalled PUT took too long: %s", elapsed)
		}
		if _, err := os.Stat(dest); !os.IsNotExist(err) {
			t.Fatalf("stalled PUT created destination file: %v", err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("stalled PUT left staged files behind: %d", len(entries))
		}
	})
}

func TestTransferUploadMaxDurationCapsSlowDrip(t *testing.T) {
	m := NewTransferManager()
	// Idle window is longer than max duration, so continuous 50ms drips would
	// never trip idle timeout on their own; hardStop must still abort the chunk.
	m.uploadIdleTimeout = 400 * time.Millisecond
	m.uploadMaxDuration = 300 * time.Millisecond
	srv := httptest.NewServer(m.handler(nil))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "drip.bin")
	id, err := m.create("upload", dest, 1024)
	if err != nil {
		t.Fatal(err)
	}

	req1, err := http.NewRequest(http.MethodPatch, srv.URL+"/transfer/"+id, strings.NewReader("ab"))
	if err != nil {
		t.Fatal(err)
	}
	req1.Header.Set("Upload-Offset", "0")
	req1.Header.Set("Upload-Length", "100")
	resp1, err := srv.Client().Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp1.Body)
	resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("chunk 1 status=%d", resp1.StatusCode)
	}

	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer pw.Close()
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for i := 0; i < 98; i++ {
			select {
			case <-done:
				return
			case <-ticker.C:
				if _, err := pw.Write([]byte("x")); err != nil {
					return
				}
			}
		}
	}()
	defer func() {
		close(done)
		_ = pw.Close()
	}()

	req2, err := http.NewRequest(http.MethodPatch, srv.URL+"/transfer/"+id, pr)
	if err != nil {
		t.Fatal(err)
	}
	req2.Header.Set("Upload-Offset", "2")
	req2.Header.Set("Upload-Length", "100")

	start := time.Now()
	resp2, err := srv.Client().Do(req2)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("slow-drip transport error: %v", err)
	}
	_, _ = io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("slow-drip status=%d elapsed=%s", resp2.StatusCode, elapsed)
	}
	if !resp2.Close {
		t.Fatalf("slow-drip abort must set Connection: close to avoid body-drain hangs")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("slow-drip was not capped by maxDuration: %s", elapsed)
	}
	item, ok := m.get(id)
	if !ok || item.offset != 2 {
		t.Fatalf("expected ticket offset 2 after maxDuration abort, got ok=%v offset=%d", ok, item.offset)
	}
	fi, err := item.resource.file.Stat()
	if err != nil || fi.Size() != 2 {
		t.Fatalf("stage file not truncated to off=2: size=%v err=%v", fi, err)
	}
}
