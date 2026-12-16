package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type TransferInput struct {
	Direction string `json:"direction" jsonschema:"upload or download"`
	Scope     string `json:"scope,omitempty"`
	Path      string `json:"path" jsonschema:"VPS target path; absolute, or relative to the configured default working directory."`
	Overwrite bool   `json:"overwrite,omitempty" jsonschema:"For upload only: explicitly allow replacing an existing file. False by default to protect data."`
}
type TransferOutput struct {
	Method         string `json:"method"`
	URL            string `json:"url"`
	MaxBytes       int64  `json:"max_bytes"`
	ExpiresMinutes int    `json:"expires_minutes"`
	Note           string `json:"note"`
}
type ticket struct {
	direction        string
	path             string
	overwrite        bool
	expiry           time.Time
	maxBytes         int64
	tempPath         string // Private export snapshot identity, also used by MCP resources.
	name             string
	mimeType         string
	offset           int64
	total            int64
	resource         *transferResource
	downloadIdentity os.FileInfo // Direct workspace downloads; nil for private owner snapshots.
}

// Uploads and private snapshots pin their containing directory. Direct downloads
// retain the workspace root and verify each opened file against the identity
// observed during preparation. In-place content changes are not a snapshot.
type transferResource struct {
	parent       *os.Root
	target       string
	staged       string
	stagedPath   string // Absolute path of a chunk staging file, for the crash-recovery ledger.
	file         *os.File
	removeTarget bool
	// onStageRemoved is called with stagedPath after a chunk staging entry is
	// removed, committed, or abandoned, so the in-flight ledger can drop it.
	onStageRemoved func(string)
}

func (r *transferResource) close() {
	if r == nil {
		return
	}
	if r.file != nil {
		_ = r.file.Close()
		r.file = nil
	}
	if r.parent != nil {
		if r.staged != "" {
			_ = r.parent.Remove(r.staged)
			if r.onStageRemoved != nil && r.stagedPath != "" {
				r.onStageRemoved(r.stagedPath)
			}
			r.staged = ""
			r.stagedPath = ""
		}
		if r.removeTarget {
			_ = r.parent.Remove(r.target)
		}
		_ = r.parent.Close()
		r.parent = nil
	}
}

type TransferManager struct {
	mu                sync.Mutex
	tickets           map[string]ticket
	uploadLocks       map[string]*sync.Mutex
	uploadIdleTimeout time.Duration // 0 uses transferUploadIdleTimeout
	uploadMaxDuration time.Duration // 0 uses transferUploadMaxDuration
	chunkLedger       *chunkLedger
	startupErr        error
}

const (
	// transferTicketTTL is the lifetime of a transfer ticket from creation or
	// the last committed chunk.
	transferTicketTTL = 20 * time.Minute
	// transferUploadIdleTimeout is the maximum silence allowed between
	// successful body reads on an upload request (PUT or PATCH chunk).
	transferUploadIdleTimeout = 60 * time.Second
	// transferUploadMaxDuration caps a single upload request (PUT or PATCH
	// chunk) even while bytes keep arriving, aligned below Nginx's 900s
	// client_body_timeout to prevent indefinite slow-drip resource tie-up.
	transferUploadMaxDuration = 600 * time.Second
)

func (t *TransferManager) uploadReadTimeouts() (idle, maxDur time.Duration) {
	idle = t.uploadIdleTimeout
	if idle <= 0 {
		idle = transferUploadIdleTimeout
	}
	maxDur = t.uploadMaxDuration
	if maxDur <= 0 {
		maxDur = transferUploadMaxDuration
	}
	return idle, maxDur
}

// uploadDeadlineReader extends the connection read deadline after each Read
// that makes progress, while enforcing a hard per-request duration ceiling.
type uploadDeadlineReader struct {
	src      io.Reader
	rc       *http.ResponseController
	idle     time.Duration
	hardStop time.Time
}

func (t *TransferManager) newUploadBodyReader(w http.ResponseWriter, body io.ReadCloser, maxBytes int64) *uploadDeadlineReader {
	idle, maxDur := t.uploadReadTimeouts()
	now := time.Now()
	r := &uploadDeadlineReader{
		src:      http.MaxBytesReader(w, body, maxBytes),
		rc:       http.NewResponseController(w),
		idle:     idle,
		hardStop: now.Add(maxDur),
	}
	r.arm(now)
	return r
}

func (r *uploadDeadlineReader) arm(now time.Time) {
	d := now.Add(r.idle)
	if d.After(r.hardStop) {
		d = r.hardStop
	}
	_ = r.rc.SetReadDeadline(d)
}

func (r *uploadDeadlineReader) clear() {
	_ = r.rc.SetReadDeadline(time.Time{})
}

func (r *uploadDeadlineReader) Read(p []byte) (int, error) {
	if !time.Now().Before(r.hardStop) {
		_ = r.rc.SetReadDeadline(r.hardStop)
		return 0, os.ErrDeadlineExceeded
	}
	n, err := r.src.Read(p)
	if n > 0 && err == nil {
		r.arm(time.Now())
	}
	return n, err
}

func newTransferManager() *TransferManager {
	return &TransferManager{tickets: map[string]ticket{}, uploadLocks: map[string]*sync.Mutex{}}
}

// NewTransferManagerWithState builds the process-local transfer registry and
// holds the StateDir chunk-ledger lock for its lifetime. Only one process may
// own a StateDir; a second instance fails startup instead of deleting the
// first instance's live staging files.
func NewTransferManagerWithState(stateDir string) (*TransferManager, error) {
	t := newTransferManager()
	if stateDir == "" {
		return t, nil
	}
	t.chunkLedger = newChunkLedger(stateDir)
	if err := t.chunkLedger.recover(); err != nil {
		t.chunkLedger.close()
		t.chunkLedger = nil
		return nil, err
	}
	return t, nil
}

// NewTransferManager keeps the historical zero-or-one state-directory
// signature used by package tests. Production startup uses
// NewTransferManagerWithState so lock/ledger errors are returned directly.
func NewTransferManager(stateDirs ...string) *TransferManager {
	if len(stateDirs) > 1 {
		t := newTransferManager()
		t.startupErr = errors.New("NewTransferManager accepts at most one state directory")
		return t
	}
	stateDir := ""
	if len(stateDirs) == 1 {
		stateDir = stateDirs[0]
	}
	t, err := NewTransferManagerWithState(stateDir)
	if err != nil {
		t = newTransferManager()
		t.startupErr = err
	}
	return t
}

// close releases the optional StateDir lock. Process exit also releases it.
func (t *TransferManager) close() {
	if t != nil && t.chunkLedger != nil {
		t.chunkLedger.close()
	}
}

func (t *TransferManager) flushChunkLedger() {
	if t != nil && t.chunkLedger != nil {
		_ = t.chunkLedger.flush()
	}
}

// Called with the map lock held; never wait for an active upload here.
func (t *TransferManager) expireLocked(id string, item ticket) bool {
	if !time.Now().After(item.expiry) {
		return false
	}
	if lock := t.uploadLocks[id]; lock != nil {
		if !lock.TryLock() {
			return true
		}
		defer lock.Unlock()
	}
	item.resource.close()
	delete(t.tickets, id)
	delete(t.uploadLocks, id)
	return true
}
func (t *TransferManager) lockUpload(id string) (func(), bool) {
	t.mu.Lock()
	lock := t.uploadLocks[id]
	t.mu.Unlock()
	if lock == nil {
		return nil, false
	}
	lock.Lock()
	return lock.Unlock, true
}
func (t *TransferManager) addTicket(item ticket) (string, error) {
	t.mu.Lock()
	defer func() {
		t.mu.Unlock()
		t.flushChunkLedger()
	}()
	for id, item := range t.tickets {
		t.expireLocked(id, item)
	}
	if len(t.tickets) >= 128 {
		item.resource.close()
		return "", errors.New("too many pending transfers")
	}
	id, err := randomID()
	if err != nil {
		item.resource.close()
		return "", err
	}
	if t.tickets == nil {
		t.tickets = map[string]ticket{}
	}
	if t.uploadLocks == nil {
		t.uploadLocks = map[string]*sync.Mutex{}
	}
	item.expiry = time.Now().Add(transferTicketTTL)
	t.tickets[id] = item
	t.uploadLocks[id] = &sync.Mutex{}
	return id, nil
}

// Internal callers that already own an absolute private path (and old test
// fixtures) grant authority over its parent. Client paths use prepareWorkspace.
func (t *TransferManager) create(direction, path string, maxBytes int64) (string, error) {
	return t.createWithOverwrite(direction, path, maxBytes, false)
}
func (t *TransferManager) createWithOverwrite(direction, path string, maxBytes int64, overwrite bool) (string, error) {
	parent, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return t.addTicket(ticket{direction: direction, path: path, maxBytes: maxBytes, overwrite: overwrite, resource: &transferResource{parent: parent, target: filepath.Base(path), onStageRemoved: t.removeChunkEntry}})
}

// openTransferParent resolves and creates only beneath the workspace root,
// then pins the destination directory so later aliases cannot redirect IO.
func openTransferParent(c Config, path string) (*os.Root, string, error) {
	root, rel, err := openWorkspaceRoot(c, path)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	if rel == "." {
		return nil, "", errors.New("destination must name a file")
	}
	dir, name := filepath.Split(rel)
	dir = filepath.Clean(dir)
	if err = root.MkdirAll(dir, 0700); err != nil {
		return nil, "", err
	}
	parent, err := root.OpenRoot(dir)
	return parent, name, err
}
func createTransferStage(parent *os.Root, prefix string) (*os.File, string, error) {
	id, err := randomID()
	if err != nil {
		return nil, "", err
	}
	name := prefix + id
	file, err := parent.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	return file, name, err
}

// uploadPathNamesDirectory catches path spellings whose final component is a
// directory even when the raw string does not end in a separator. It runs
// before filepath.Clean so newdir/. and newdir/.. cannot become a file named
// newdir.
func uploadPathNamesDirectory(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	if os.IsPathSeparator(raw[len(raw)-1]) {
		return true
	}
	sep := string(os.PathSeparator)
	return raw == "." || raw == ".." ||
		strings.HasSuffix(raw, sep+".") || strings.HasSuffix(raw, sep+"..") ||
		strings.HasSuffix(raw, "/.") || strings.HasSuffix(raw, "/..")
}
func (t *TransferManager) prepareWorkspace(c Config, in TransferInput) (string, error) {
	if in.Direction != "upload" && in.Direction != "download" {
		return "", errors.New("direction must be upload or download")
	}
	if in.Direction == "upload" {
		if uploadPathNamesDirectory(in.Path) {
			return "", errors.New("upload destination must be a file, not a directory (remove the trailing path separator)")
		}
	}
	path, err := resolveConfigPath(c, in.Path)
	if err != nil {
		return "", err
	}
	item := ticket{direction: in.Direction, path: path, maxBytes: c.MaxFileBytes, overwrite: in.Direction == "upload" && in.Overwrite}
	if in.Direction == "download" {
		root, rel, err := openWorkspaceRoot(c, path)
		if err != nil {
			return "", err
		}
		item.resource = &transferResource{parent: root, target: rel}
		f, err := openTransferDownload(item)
		if err != nil {
			item.resource.close()
			return "", err
		}
		item.downloadIdentity, err = f.Stat()
		_ = f.Close()
		if err != nil {
			item.resource.close()
			return "", err
		}
	} else {
		parent, name, err := openTransferParent(c, path)
		if err != nil {
			return "", err
		}
		item.resource = &transferResource{parent: parent, target: name, onStageRemoved: t.removeChunkEntry}
		// Inspect the destination regardless of overwrite: an existing
		// directory can never be replaced by a file rename, so issue no ticket
		// that would only fail later at PUT/PATCH time.
		if info, statErr := parent.Lstat(name); statErr == nil {
			if info.IsDir() {
				item.resource.close()
				return "", errors.New("upload destination is an existing directory; provide a file path")
			}
			if !in.Overwrite {
				item.resource.close()
				return "", errors.New("upload destination already exists; use overwrite=true only when intentional")
			}
		} else if !os.IsNotExist(statErr) {
			item.resource.close()
			return "", statErr
		}
	}
	return t.addTicket(item)
}
func (t *TransferManager) get(id string) (ticket, bool) {
	t.mu.Lock()
	item, ok := t.tickets[id]
	if !ok || t.expireLocked(id, item) {
		t.mu.Unlock()
		t.flushChunkLedger()
		return ticket{}, false
	}
	t.mu.Unlock()
	return item, true
}

// getLocked looks up a ticket for callers that already hold lockUpload(id),
// avoiding expireLocked's non-blocking TryLock on the caller's own mutex.
func (t *TransferManager) getLocked(id string) (ticket, bool) {
	t.mu.Lock()
	item, ok := t.tickets[id]
	if !ok {
		t.mu.Unlock()
		return ticket{}, false
	}
	if time.Now().After(item.expiry) {
		delete(t.tickets, id)
		delete(t.uploadLocks, id)
		t.mu.Unlock()
		item.resource.close()
		t.flushChunkLedger()
		return ticket{}, false
	}
	t.mu.Unlock()
	return item, true
}

// forgetLocked is called while holding this ticket's mutex, never a body read
// under the registry mutex. Public forget waits outside the registry lock.
func (t *TransferManager) forgetLocked(id string) {
	t.mu.Lock()
	item, ok := t.tickets[id]
	delete(t.tickets, id)
	delete(t.uploadLocks, id)
	t.mu.Unlock()
	if ok {
		item.resource.close()
	}
	t.flushChunkLedger()
}
func (t *TransferManager) forget(id string) {
	unlock, ok := t.lockUpload(id)
	if !ok {
		return
	}
	defer unlock()
	t.forgetLocked(id)
}
func openTransferDownload(item ticket) (*os.File, error) {
	r := item.resource
	if r == nil || r.parent == nil {
		return nil, errors.New("download unavailable")
	}
	f, err := r.parent.OpenFile(r.target, os.O_RDONLY|nonblockReadFlag, 0)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > item.maxBytes {
		_ = f.Close()
		return nil, errors.New("not a regular file or exceeds max_file_bytes")
	}
	if item.downloadIdentity != nil && !os.SameFile(item.downloadIdentity, fi) {
		_ = f.Close()
		return nil, errors.New("download file identity changed")
	}
	return f, nil
}

// The caller owns the returned descriptor. Root cleanup cannot close it and
// concurrent ranges have separate seek cursors. Only opening takes the lock.
func (t *TransferManager) openDownload(id string) (*os.File, ticket, error) {
	unlock, ok := t.lockUpload(id)
	if !ok {
		return nil, ticket{}, os.ErrNotExist
	}
	defer unlock()
	item, ok := t.getLocked(id)
	if !ok || item.direction != "download" {
		return nil, ticket{}, os.ErrNotExist
	}
	f, err := openTransferDownload(item)
	return f, item, err
}

func (t *TransferManager) handler(a *App) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/transfer/")
		if len(id) != 40 || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return
		}
		item, ok := t.get(id)
		if !ok {
			http.NotFound(w, r)
			return
		}
		if item.direction == "download" {
			if r.Method != "GET" && r.Method != "HEAD" {
				http.Error(w, "method not allowed", 405)
				return
			}
			file, item, err := t.openDownload(id)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			defer file.Close()
			fi, err := file.Stat()
			if err != nil || !fi.Mode().IsRegular() || fi.Size() > item.maxBytes {
				http.Error(w, "file unavailable or above limit", 413)
				return
			}
			name := item.name
			if name == "" {
				name = filepath.Base(item.path)
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Cache-Control", "no-store")
			http.ServeContent(w, r, name, fi.ModTime(), file)
			return
		}
		if r.Method == "PATCH" {
			t.chunkedUpload(w, r, id)
			return
		}
		if r.Method != "PUT" {
			http.Error(w, "method not allowed", 405)
			return
		}
		unlock, ok := t.lockUpload(id)
		if !ok {
			http.NotFound(w, r)
			return
		}
		defer unlock()
		item, ok = t.getLocked(id)
		if !ok || item.direction != "upload" || item.resource == nil {
			http.NotFound(w, r)
			return
		}
		resource := item.resource
		if resource.staged != "" {
			http.Error(w, "chunked upload already started", http.StatusConflict)
			return
		}
		if r.ContentLength > item.maxBytes {
			http.Error(w, "file above limit", 413)
			return
		}
		f, staged, stagedPath, err := t.createChunkStage(item)
		if err != nil {
			if errors.Is(err, errReplacementACL) {
				http.Error(w, errReplacementACL.Error(), http.StatusConflict)
			} else {
				http.Error(w, "upload staging unavailable", 500)
			}
			return
		}
		resource.file = f
		resource.staged = staged
		resource.stagedPath = stagedPath
		parent := resource.parent
		defer func() {
			_ = parent.Remove(staged)
			t.removeChunkEntry(stagedPath)
			t.flushChunkLedger()
			if resource.staged == staged {
				resource.staged = ""
				resource.stagedPath = ""
				if resource.file == f {
					resource.file = nil
				}
			}
		}()
		defer f.Close()
		h := sha256.New()
		body := t.newUploadBodyReader(w, r.Body, item.maxBytes)
		n, err := io.Copy(io.MultiWriter(f, h), body)
		if err != nil {
			w.Header().Set("Connection", "close")
			http.Error(w, "upload exceeds limit or interrupted", 413)
			return
		}
		body.clear()
		if err = f.Sync(); err != nil {
			http.Error(w, "disk sync failed", 500)
			return
		}
		if err = f.Close(); err != nil {
			http.Error(w, "disk close failed", 500)
			return
		}
		if err = commitTransferFile(resource.parent, staged, resource.target, item.overwrite); err != nil {
			if errors.Is(err, os.ErrExist) {
				http.Error(w, "destination already exists; upload did not overwrite it", 409)
			} else if errors.Is(err, errReplacementACL) {
				http.Error(w, errReplacementACL.Error(), http.StatusConflict)
			} else {
				http.Error(w, "save failed", 500)
			}
			return
		}
		// Remove before closing the authority root; the deferred Remove is harmless.
		_ = resource.parent.Remove(staged)
		t.forgetLocked(id)
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, "saved_bytes=%d sha256=%s\n", n, hex.EncodeToString(h.Sum(nil)))
	})
}
func commitTransferFile(parent *os.Root, staged, destination string, overwrite bool) error {
	if overwrite {
		workspacePublish.Lock()
		defer workspacePublish.Unlock()
		return replaceRootFile(parent, staged, destination)
	}
	if err := parent.Link(staged, destination); err != nil {
		return err
	}
	_ = parent.Remove(staged)
	return nil
}
