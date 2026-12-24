package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
	chunkStagePrefix        = ".agent-mcp-chunk-"
	chunkLedgerFileName     = "transfer-chunk-ledger.json"
	chunkLedgerLockFileName = "transfer-chunk-ledger.lock"
)

// chunkLedger is the crash-recovery index for in-flight chunk staging files.
// It deliberately lives in StateDir: startup reads this one small JSON file
// instead of recursively scanning WorkRoot, while the staging files themselves
// stay in the destination directory so the final rename remains same-filesystem
// and atomic.
type chunkLedger struct {
	mu       sync.Mutex
	path     string
	lockPath string
	lockFile *os.File
	entries  map[string]struct{}
	dirty    bool
}

func newChunkLedger(stateDir string) *chunkLedger {
	return &chunkLedger{
		path:     filepath.Join(stateDir, chunkLedgerFileName),
		lockPath: filepath.Join(stateDir, chunkLedgerLockFileName),
	}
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
	if err := l.lockLocked(); err != nil {
		return err
	}
	b, err := os.ReadFile(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var paths []string
	if err := json.Unmarshal(b, &paths); err != nil {
		// A corrupt manifest must not take the service down. Preserve the
		// evidence, start with an empty ledger, and let the next successful
		// chunk registration replace it. The staging files themselves are
		// already safe to leave: they are never referenced as completed files.
		quarantine := l.path + ".corrupt-" + strconv.FormatInt(time.Now().UnixNano(), 10)
		if renameErr := os.Rename(l.path, quarantine); renameErr != nil {
			return fmt.Errorf("decode in-flight chunk ledger: %w (quarantine failed: %v)", err, renameErr)
		}
		slog.Warn("quarantined corrupt in-flight chunk ledger", "path", l.path, "quarantined_to", quarantine, "error", err)
		return nil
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
	if firstErr != nil {
		// Keep the entries for the next startup; one unremovable staging file
		// must not make the whole service unavailable.
		slog.Warn("chunk staging cleanup incomplete; retained entries for retry", "error", firstErr)
	}
	return nil
}

func (l *chunkLedger) lockLocked() error {
	file, err := os.OpenFile(l.lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	if err := tryLockLedgerFile(file); err != nil {
		_ = file.Close()
		if errors.Is(err, errLedgerLocked) {
			return fmt.Errorf("transfer chunk ledger is in use by another agent-mcp-go instance: %s", l.lockPath)
		}
		return fmt.Errorf("lock transfer chunk ledger: %w", err)
	}
	l.lockFile = file
	return nil
}

func (l *chunkLedger) close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lockFile == nil {
		return
	}
	unlockLedgerFile(l.lockFile)
	_ = l.lockFile.Close()
	l.lockFile = nil
}

var errLedgerLocked = errors.New("transfer chunk ledger lock is held")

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
	l.dirty = true
	if err := l.flushLocked(); err != nil {
		delete(l.entries, path)
		l.dirty = true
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
	// Defer the disk write to flush(), which callers invoke after releasing
	// the registry lock. A stale on-disk entry is harmless at the next startup
	// because its staging file is already gone.
	l.dirty = true
}

func (l *chunkLedger) flush() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.dirty {
		return nil
	}
	if err := l.flushLocked(); err != nil {
		l.dirty = true
		return err
	}
	return nil
}

func (l *chunkLedger) flushLocked() error {
	if len(l.entries) == 0 {
		if err := os.Remove(l.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		l.dirty = false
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
	if err := atomicFile(l.path, append(b, '\n'), 0600); err != nil {
		return err
	}
	l.dirty = false
	return nil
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
	parent := item.resource.parent
	f, err := parent.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil && item.overwrite {
		if err = checkReplacementACL(parent, item.resource.target, f); err != nil {
			_ = f.Close()
			if removeErr := parent.Remove(name); removeErr != nil {
				return nil, "", "", errors.Join(err, removeErr)
			}
		}
	}
	if err != nil {
		t.removeChunkEntry(path)
		t.flushChunkLedger()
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
	createdStage := resource.staged == ""
	if createdStage {
		f, name, path, err := t.createChunkStage(item)
		if err != nil {
			if errors.Is(err, errReplacementACL) {
				http.Error(w, errReplacementACL.Error(), http.StatusConflict)
			} else {
				http.Error(w, "staging unavailable", 500)
			}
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
	rollback := func() {
		if createdStage {
			// No bytes accepted yet. Release the stage and length so this
			// ticket can retry with a different Upload-Length or a PUT.
			resource.closeStage()
			t.flushChunkLedger()
			item.total = 0
			t.mu.Lock()
			t.tickets[id] = item
			t.mu.Unlock()
		} else if err := f.Truncate(off); err != nil {
			t.forgetLocked(id)
			return
		}
		w.Header().Set("Upload-Offset", strconv.FormatInt(off, 10))
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		rollback()
		http.Error(w, "staging unavailable", 500)
		return
	}
	body := t.newUploadBodyReader(w, r.Body, min(chunkLimit, total-off))
	n, err := io.Copy(f, body)
	if err == nil {
		body.clear()
	}
	if status := uploadReadStatus(err, n > total-off, n == 0); status != http.StatusOK {
		rollback()
		if err != nil {
			w.Header().Set("Connection", "close")
		}
		http.Error(w, "chunk interrupted, oversized or empty", status)
		return
	}
	if err = f.Sync(); err != nil {
		rollback()
		http.Error(w, "disk sync failed", 500)
		return
	}
	createdStage = false // Publication failures still retry from the last acknowledged offset.
	if off+n < item.total {
		item.offset = off + n
		item.expiry = time.Now().Add(transferTicketTTL)
		t.mu.Lock()
		t.tickets[id] = item
		t.mu.Unlock()
		w.Header().Set("Upload-Offset", strconv.FormatInt(item.offset, 10))
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, "accepted=%d next_offset=%d", n, item.offset)
		return
	}
	// Keep the last acknowledged offset until the whole file is published.
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		rollback()
		http.Error(w, "checksum failed", 500)
		return
	}
	h := sha256.New()
	hashed, err := io.Copy(h, io.LimitReader(f, item.total+1))
	if err != nil || hashed != item.total {
		rollback()
		http.Error(w, "checksum failed", 500)
		return
	}
	if err = commitTransferFile(resource.parent, resource.staged, resource.target, item.overwrite); err != nil {
		rollback()
		if errors.Is(err, os.ErrExist) {
			http.Error(w, "destination already exists; upload did not overwrite it", 409)
		} else if errors.Is(err, errReplacementACL) {
			http.Error(w, errReplacementACL.Error(), http.StatusConflict)
		} else {
			http.Error(w, "finalize failed", 500)
		}
		return
	}
	t.forgetLocked(id)
	w.Header().Set("Upload-Offset", strconv.FormatInt(item.total, 10))
	w.Header().Set("Content-Type", "text/plain")
	fmt.Fprintf(w, "saved_bytes=%d sha256=%s", item.total, hex.EncodeToString(h.Sum(nil)))
}
func (t *TransferManager) sweepExpired() {
	var expired []*transferResource
	t.mu.Lock()
	for id, item := range t.tickets {
		if _, resource := t.expireLocked(id, item); resource != nil {
			expired = append(expired, resource)
		}
	}
	t.mu.Unlock()
	for _, resource := range expired {
		resource.close()
	}
	t.flushChunkLedger()
}
