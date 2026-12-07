package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const chunkLimit = int64(16 * 1024 * 1024)

const (
	chunkStagePrefix    = ".agent-mcp-chunk-"
	chunkLedgerFileName = "transfer-chunk-ledger.json"
)

// chunkLedger is the crash-recovery index for in-flight chunk staging files.
// It deliberately lives in StateDir: startup reads this one small JSON file
// instead of recursively scanning WorkRoot, while the staging files themselves
// stay in the destination directory so the final rename remains same-filesystem
// and atomic.
type chunkLedger struct {
	mu      sync.Mutex
	path    string
	entries map[string]struct{}
}

func newChunkLedger(stateDir string) *chunkLedger {
	return &chunkLedger{path: filepath.Join(stateDir, chunkLedgerFileName)}
}

// recover removes staging files recorded by a previous process, then clears
// the ledger. Entries that cannot be removed stay for the next startup; every
// entry is validated as an absolute, clean, prefix-named regular file so a
// damaged or tampered ledger cannot delete a directory, symlink, or ordinary
// workspace file. It is idempotent: a missing or already-cleared ledger is a
// no-op.
func (l *chunkLedger) recover() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	b, err := os.ReadFile(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var paths []string
	if err := json.Unmarshal(b, &paths); err != nil {
		return fmt.Errorf("decode in-flight chunk ledger: %w", err)
	}
	l.entries = make(map[string]struct{}, len(paths))
	var firstErr error
	for _, path := range paths {
		if !validChunkLedgerPath(path) {
			continue
		}
		if err := removeOrphanChunk(path); err != nil {
			l.entries[path] = struct{}{}
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	if err := l.flushLocked(); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

func (l *chunkLedger) add(path string) error {
	if l == nil {
		return nil
	}
	if !validChunkLedgerPath(path) {
		return errors.New("invalid chunk staging path")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = map[string]struct{}{}
	}
	if _, exists := l.entries[path]; exists {
		return nil
	}
	l.entries[path] = struct{}{}
	if err := l.flushLocked(); err != nil {
		delete(l.entries, path)
		return err
	}
	return nil
}

func (l *chunkLedger) remove(path string) {
	if l == nil || path == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, exists := l.entries[path]; !exists {
		return
	}
	delete(l.entries, path)
	// A stale entry is harmless at the next startup (the file is gone); a
	// failure here must not fail an otherwise successful upload.
	_ = l.flushLocked()
}

func (l *chunkLedger) flushLocked() error {
	if len(l.entries) == 0 {
		if err := os.Remove(l.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	paths := make([]string, 0, len(l.entries))
	for path := range l.entries {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	b, err := json.Marshal(paths)
	if err != nil {
		return err
	}
	return atomicFile(l.path, append(b, '\n'), 0600)
}

func validChunkLedgerPath(path string) bool {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	return strings.HasPrefix(filepath.Base(path), chunkStagePrefix)
}

func removeOrphanChunk(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (t *TransferManager) removeChunkEntry(path string) {
	if t.chunkLedger != nil {
		t.chunkLedger.remove(path)
	}
}

// createChunkStage registers the intended staging path first, then creates the
// file. If the process dies between those steps the ledger points at a missing
// file (harmless), but there is no window where a created staging file is
// untracked.
func (t *TransferManager) createChunkStage(item ticket) (*os.File, string, string, error) {
	id, err := randomID()
	if err != nil {
		return nil, "", "", err
	}
	name := chunkStagePrefix + id
	path := filepath.Join(filepath.Dir(item.path), name)
	if err := t.chunkLedger.add(path); err != nil {
		return nil, "", "", err
	}
	f, err := item.resource.parent.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.removeChunkEntry(path)
		return nil, "", "", err
	}
	return f, name, path, nil
}

// Requests serialize only on their own ticket. The fixed parent and staging
// descriptor persist across chunks, so renamed directories cannot redirect IO.
func (t *TransferManager) chunkedUpload(w http.ResponseWriter, r *http.Request, id string) {
	off, e1 := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
	total, e2 := strconv.ParseInt(r.Header.Get("Upload-Length"), 10, 64)
	if e1 != nil || e2 != nil || off < 0 || total <= 0 {
		http.Error(w, "Upload-Offset and Upload-Length are required", 400)
		return
	}
	if r.ContentLength > chunkLimit {
		http.Error(w, "chunk exceeds 16 MiB", 413)
		return
	}
	unlock, ok := t.lockUpload(id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	defer unlock()
	item, ok := t.getLocked(id)
	if !ok || item.direction != "upload" || item.resource == nil {
		http.NotFound(w, r)
		return
	}
	if total > item.maxBytes {
		http.Error(w, "file exceeds configured size", 413)
		return
	}
	if off != item.offset {
		w.Header().Set("Upload-Offset", strconv.FormatInt(item.offset, 10))
		http.Error(w, "wrong chunk offset", 409)
		return
	}
	if item.total != 0 && total != item.total {
		http.Error(w, "upload length cannot change", 409)
		return
	}
	resource := item.resource
	if resource.staged == "" {
		f, name, path, err := t.createChunkStage(item)
		if err != nil {
			http.Error(w, "staging unavailable", 500)
			return
		}
		resource.file = f
		resource.staged = name
		resource.stagedPath = path
		item.total = total
		t.mu.Lock()
		t.tickets[id] = item
		t.mu.Unlock()
	}
	f := resource.file
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		http.Error(w, "staging unavailable", 500)
		return
	}
	body := t.newUploadBodyReader(w, r.Body, chunkLimit)
	n, err := io.Copy(f, body)
	if err == nil {
		body.clear()
	}
	if err != nil || n == 0 || n > total-off {
		_ = f.Truncate(off)
		if err != nil {
			w.Header().Set("Connection", "close")
		}
		http.Error(w, "chunk interrupted, oversized or empty", 413)
		return
	}
	if err = f.Sync(); err != nil {
		_ = f.Truncate(off)
		http.Error(w, "disk sync failed", 500)
		return
	}
	item.offset += n
	item.expiry = time.Now().Add(transferTicketTTL)
	t.mu.Lock()
	t.tickets[id] = item
	t.mu.Unlock()
	w.Header().Set("Upload-Offset", strconv.FormatInt(item.offset, 10))
	if item.offset < item.total {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, "accepted=%d next_offset=%d", n, item.offset)
		return
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		http.Error(w, "checksum failed", 500)
		return
	}
	h := sha256.New()
	hashed, err := io.Copy(h, io.LimitReader(f, item.total+1))
	if err != nil || hashed != item.total {
		http.Error(w, "checksum failed", 500)
		return
	}
	if err = commitTransferFile(resource.parent, resource.staged, resource.target, item.overwrite); err != nil {
		if errors.Is(err, os.ErrExist) {
			http.Error(w, "destination already exists; upload did not overwrite it", 409)
		} else {
			http.Error(w, "finalize failed", 500)
		}
		return
	}
	t.forgetLocked(id)
	w.Header().Set("Content-Type", "text/plain")
	fmt.Fprintf(w, "saved_bytes=%d sha256=%s", item.total, hex.EncodeToString(h.Sum(nil)))
}
func (t *TransferManager) sweepExpired() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, item := range t.tickets {
		t.expireLocked(id, item)
	}
}
