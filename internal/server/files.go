package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	DefaultMaxUploadSize int64 = 2 << 30
	DefaultMaxChunkSize  int64 = 4 << 20
	DefaultUploadTTL           = 24 * time.Hour
	stagingDir                 = ".arena-uploads"
)

type FileConfig struct {
	MaxUploadSize   int64
	MaxChunkSize    int64
	MaxOpenUploads  int
	UploadTTL       time.Duration
	CleanupInterval time.Duration
	Audit           *log.Logger
}

func DefaultFileConfig() FileConfig {
	return FileConfig{MaxUploadSize: DefaultMaxUploadSize, MaxChunkSize: DefaultMaxChunkSize, MaxOpenUploads: 8, UploadTTL: DefaultUploadTTL}
}

type upload struct {
	ID        string    `json:"upload_id"`
	Path      string    `json:"path"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	Overwrite bool      `json:"overwrite"`
	Owner     string    `json:"owner"`
	Key       string    `json:"idempotency_key,omitempty"`
	Activity  time.Time `json:"activity"`
}
type uploadInit struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	Overwrite bool   `json:"overwrite"`
}
type fileStamp struct {
	Dev, Ino           uint64
	Size, Mtime, Ctime int64
}
type fileDigest struct {
	Stamp fileStamp
	SHA   string
}

// FileManager owns session uploads but persists metadata for resumability and
// stale cleanup. All filesystem operations are anchored with os.Root (Go 1.25)
// to prevent symlink-swap escapes; lexical/EvalSymlinks checks alone are unsafe.
// The caller's shell can still modify project files: this is not a transaction
// against a malicious local process or a quota/backup system.
type FileManager struct {
	mu                 sync.Mutex
	root, stage        *os.Root
	dir, owner, token  string
	cfg                FileConfig
	uploads, completed map[string]*upload
	digestMu           sync.Mutex
	digests            map[string]fileDigest
	downloads          chan struct{}
	cancel             context.CancelFunc
	done               chan struct{}
}

func NewFileManager(parent context.Context, dir, token string, cfg FileConfig) (*FileManager, error) {
	if cfg.MaxUploadSize <= 0 || cfg.MaxChunkSize <= 0 || cfg.MaxChunkSize > DefaultMaxChunkSize || cfg.MaxOpenUploads <= 0 || cfg.UploadTTL <= 0 || token == "" {
		return nil, errors.New("invalid file-transfer limits (chunk must be 1..4 MiB)")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, err
	}
	fail := func(e error) (*FileManager, error) { _ = root.Close(); return nil, e }
	if err = root.Mkdir(stagingDir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fail(err)
	}
	st, err := root.Lstat(stagingDir)
	if err != nil || !st.IsDir() {
		return fail(errors.New(".arena-uploads must be a real directory, not a symlink"))
	}
	stage, err := root.OpenRoot(stagingDir)
	if err != nil {
		return fail(err)
	}
	if cfg.Audit == nil {
		cfg.Audit = log.New(os.Stderr, "", log.LstdFlags)
	}
	sum := sha256.Sum256([]byte(token))
	ctx, cancel := context.WithCancel(parent)
	m := &FileManager{root: root, stage: stage, dir: abs, owner: hex.EncodeToString(sum[:]), token: token, cfg: cfg, uploads: map[string]*upload{}, completed: map[string]*upload{}, digests: map[string]fileDigest{}, downloads: make(chan struct{}, 4), cancel: cancel, done: make(chan struct{})}
	if err = m.load(); err != nil {
		cancel()
		_ = stage.Close()
		return fail(err)
	}
	m.Cleanup(time.Now())
	interval := cfg.CleanupInterval
	if interval <= 0 {
		interval = min(cfg.UploadTTL/2, time.Minute)
	}
	if interval < time.Millisecond {
		interval = time.Millisecond
	}
	go func() {
		defer close(m.done)
		timer := time.NewTicker(interval)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-timer.C:
				m.Cleanup(now)
			}
		}
	}()
	return m, nil
}
func (m *FileManager) Close() {
	m.cancel()
	<-m.done
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = m.stage.Close()
	_ = m.root.Close()
}
func (m *FileManager) audit(action, path string, n int64, result string) {
	m.cfg.Audit.Printf("file_transfer action=%s path=%q bytes=%d result=%q", action, strings.ReplaceAll(path, m.token, "[REDACTED]"), n, result)
}
func validID(s string) bool {
	if len(s) != 32 {
		return false
	}
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 16 && strings.ToLower(s) == s
}
func validSHA(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size
}
func randomID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

var errMissingParent = errors.New("parent directory does not exist")

// Paths can be project-relative, /workspace/... or an absolute host path under
// this specific root. Reject traversal before cleaning, then resolve symlinks.
// Actual opens/renames ALSO use os.Root, so a check/use race cannot escape it.
func (m *FileManager) resolve(input string, missing bool) (string, error) {
	if strings.IndexByte(input, 0) >= 0 {
		return "", errors.New("invalid path")
	}
	for _, part := range strings.Split(filepath.ToSlash(input), "/") {
		if part == ".." || part == stagingDir {
			return "", errors.New("traversal or reserved staging path")
		}
	}
	path := input
	if path == "/workspace" {
		path = "."
	} else if strings.HasPrefix(path, "/workspace/") {
		path = strings.TrimPrefix(path, "/workspace/")
	} else if filepath.IsAbs(path) {
		var err error
		path, err = filepath.Rel(m.dir, path)
		if err != nil {
			return "", err
		}
	}
	path = filepath.Clean(path)
	if !filepath.IsLocal(path) {
		return "", errors.New("path outside workspace")
	}
	absolute := filepath.Join(m.dir, path)
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil && missing && errors.Is(err, fs.ErrNotExist) {
		if _, e := os.Lstat(absolute); e == nil {
			return "", err
		}
		parent, e := filepath.EvalSymlinks(filepath.Dir(absolute))
		if e != nil {
			if errors.Is(e, fs.ErrNotExist) {
				return "", fmt.Errorf("%w: %s", errMissingParent, filepath.Dir(path))
			}
			return "", e
		}
		resolved = filepath.Join(parent, filepath.Base(absolute))
		err = nil
	}
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(m.dir, resolved)
	if err != nil || !filepath.IsLocal(rel) {
		return "", errors.New("symlink resolves outside workspace")
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == stagingDir {
			return "", errors.New("reserved staging path")
		}
	}
	return rel, nil
}
func regularOpen(root *os.Root, path string, flags int) (*os.File, error) {
	f, err := root.OpenFile(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, errors.New("regular file required")
	}
	return f, nil
}
func (m *FileManager) save(u *upload) error {
	id, err := randomID()
	if err != nil {
		return err
	}
	temp := id + ".tmp"
	f, err := m.stage.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close(); _ = m.stage.Remove(temp) }()
	if err = json.NewEncoder(f).Encode(u); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return m.stage.Rename(temp, u.ID+".json")
}
func (m *FileManager) load() error {
	entries, err := fs.ReadDir(m.stage.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") || !validID(strings.TrimSuffix(name, ".json")) {
			continue
		}
		f, e := regularOpen(m.stage, name, os.O_RDONLY)
		if e != nil {
			continue
		}
		var u upload
		data, e := io.ReadAll(io.LimitReader(f, 64<<10))
		_ = f.Close()
		if e != nil || json.Unmarshal(data, &u) != nil || u.ID+".json" != name || !validSHA(u.SHA256) || u.Size < 0 || u.Size > m.cfg.MaxUploadSize || u.Activity.IsZero() {
			continue
		}
		if _, e = m.resolve(u.Path, true); e != nil {
			continue
		}
		if u.Activity.After(time.Now()) {
			u.Activity = time.Now()
		}
		m.uploads[u.ID] = &u
	}
	return nil
}

// Cleanup only touches generated, recognized staging names. Never traverse a
// staging symlink or delete unrelated files. Active operations hold mu.
func (m *FileManager) Cleanup(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, u := range m.uploads {
		if now.Sub(u.Activity) >= m.cfg.UploadTTL {
			_ = m.stage.Remove(id + ".part")
			_ = m.stage.Remove(id + ".json")
			delete(m.uploads, id)
			m.audit("expire", u.Path, u.Size, "expired")
		}
	}
	for id, u := range m.completed {
		if now.Sub(u.Activity) >= m.cfg.UploadTTL {
			delete(m.completed, id)
		}
	}
	entries, err := fs.ReadDir(m.stage.FS(), ".")
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		ext := filepath.Ext(name)
		id := strings.TrimSuffix(name, ext)
		if !validID(id) || (ext != ".part" && ext != ".json" && ext != ".tmp") {
			continue
		}
		if _, active := m.uploads[id]; active {
			continue
		}
		st, e := m.stage.Lstat(name)
		if e == nil && now.Sub(st.ModTime()) >= m.cfg.UploadTTL {
			_ = m.stage.Remove(name)
		}
	}
}
func decodeFileJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid JSON body", 400)
		return false
	}
	return true
}
func jsonReply(w http.ResponseWriter, status int, v any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func received(w http.ResponseWriter, n int64, status int) {
	jsonReply(w, status, map[string]int64{"received_bytes": n})
}

func (m *FileManager) register(mux *http.ServeMux) {
	mux.HandleFunc("/files/upload/init", m.init)
	mux.HandleFunc("/files/upload/", m.uploadRoute)
	mux.HandleFunc("/files/download", m.download)
	mux.HandleFunc("/files/list", m.list)
}
func (m *FileManager) init(w http.ResponseWriter, r *http.Request) {
	var in uploadInit
	result := "invalid"
	defer func() { m.audit("init", in.Path, in.Size, result) }()
	if !method(w, r, "POST") {
		return
	}
	if !decodeFileJSON(w, r, &in) {
		return
	}
	if in.Size < 0 || in.Size > m.cfg.MaxUploadSize {
		http.Error(w, "file size exceeds limit", 413)
		return
	}
	if !validSHA(in.SHA256) {
		http.Error(w, "SHA-256 must be 64 hex digits", 400)
		return
	}
	in.SHA256 = strings.ToLower(in.SHA256)
	dest, err := m.resolve(in.Path, true)
	if err != nil || dest == "." {
		if errors.Is(err, errMissingParent) {
			http.Error(w, err.Error(), 400)
		} else {
			http.Error(w, "invalid workspace path", 400)
		}
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key != "" && !validID(key) {
		http.Error(w, "Idempotency-Key must be 32 lowercase hex digits", 400)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, u := range m.uploads {
		if key != "" && u.Owner == m.owner && u.Key == key {
			if u.Path != dest || u.Size != in.Size || u.SHA256 != in.SHA256 || u.Overwrite != in.Overwrite {
				http.Error(w, "idempotency key conflict", 409)
				return
			}
			result = "resumed_init"
			jsonReply(w, 200, map[string]string{"upload_id": u.ID})
			return
		}
	}
	open := 0
	for _, u := range m.uploads {
		if u.Owner == m.owner {
			open++
		}
	}
	if open >= m.cfg.MaxOpenUploads {
		http.Error(w, "too many open uploads", 429)
		result = "open_limit"
		return
	}
	if st, e := m.root.Stat(dest); e == nil {
		if !in.Overwrite || !st.Mode().IsRegular() {
			http.Error(w, "destination exists; explicit overwrite required", 409)
			return
		}
	} else if !errors.Is(e, fs.ErrNotExist) {
		http.Error(w, "destination unavailable", 400)
		return
	}
	id, err := randomID()
	if err != nil {
		http.Error(w, "cannot allocate upload", 500)
		return
	}
	f, err := m.stage.OpenFile(id+".part", os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		http.Error(w, "cannot create staging file", 500)
		return
	}
	_ = f.Close()
	u := &upload{ID: id, Path: dest, Size: in.Size, SHA256: in.SHA256, Overwrite: in.Overwrite, Owner: m.owner, Key: key, Activity: time.Now()}
	if err = m.save(u); err != nil {
		_ = m.stage.Remove(id + ".part")
		http.Error(w, "cannot save upload", 500)
		return
	}
	m.uploads[id] = u
	result = "ok"
	jsonReply(w, 201, map[string]string{"upload_id": id})
}
func (m *FileManager) uploadRoute(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/files/upload/"), "/")
	if len(parts) > 2 || !validID(parts[0]) {
		http.NotFound(w, r)
		return
	}
	id := parts[0]
	m.mu.Lock()
	defer m.mu.Unlock()
	u := m.uploads[id]
	if u == nil || u.Owner != m.owner {
		if done := m.completed[id]; done != nil && done.Owner == m.owner && ((len(parts) == 2 && parts[1] == "complete" && r.Method == "POST") || (len(parts) == 1 && r.Method == "GET")) {
			if len(parts) == 2 {
				m.audit("complete", done.Path, done.Size, "idempotent_replay")
			}
			received(w, done.Size, 200)
			return
		}
		action := "status"
		switch r.Method {
		case "PUT":
			action = "chunk"
		case "DELETE":
			action = "abort"
		case "POST":
			action = "complete"
		}
		if action != "status" {
			m.audit(action, "upload:"+id, 0, "not_found")
		}
		http.NotFound(w, r)
		return
	}
	if len(parts) == 2 {
		if parts[1] != "complete" {
			http.NotFound(w, r)
			return
		}
		if !method(w, r, "POST") {
			return
		}
		m.complete(w, r, u)
		return
	}
	switch r.Method {
	case "GET":
		f, err := regularOpen(m.stage, id+".part", os.O_RDONLY)
		if err != nil {
			http.Error(w, "staging file unavailable", 409)
			return
		}
		defer f.Close()
		st, _ := f.Stat()
		u.Activity = time.Now()
		_ = m.save(u)
		received(w, st.Size(), 200)
	case "PUT":
		m.chunk(w, r, u)
	case "DELETE":
		result := "ok"
		defer func() { m.audit("abort", u.Path, u.Size, result) }()
		if err := m.stage.Remove(id + ".part"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			result = "error"
			http.Error(w, "cannot remove staging file", 500)
			return
		}
		_ = m.stage.Remove(id + ".json")
		delete(m.uploads, id)
		w.WriteHeader(204)
	default:
		w.Header().Set("Allow", "GET, PUT, DELETE")
		http.Error(w, "method not allowed", 405)
	}
}
func (m *FileManager) chunk(w http.ResponseWriter, r *http.Request, u *upload) {
	result := "invalid"
	var count int64
	defer func() { m.audit("chunk", u.Path, count, result) }()
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || offset < 0 {
		http.Error(w, "nonnegative offset required", 400)
		return
	}
	digest := r.Header.Get("X-Chunk-Sha256")
	if !validSHA(digest) {
		http.Error(w, "X-Chunk-Sha256 required (64 hex digits)", 400)
		return
	}
	// Server.ReadTimeout also covers request bodies. Allow slow tunnel chunks
	// a bounded two minutes without relaxing header deadlines or other routes.
	// Unsupported controllers (e.g. test recorders) retain their existing limit.
	if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(2 * time.Minute)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		result = "deadline_failed"
		http.Error(w, "cannot configure chunk read deadline", http.StatusInternalServerError)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, m.cfg.MaxChunkSize))
	count = int64(len(data))
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			result = "chunk_too_large"
			http.Error(w, "chunk exceeds configured maximum size", 413)
		} else {
			result = "body_read_failed"
			w.Header().Set("X-Arena-Error", "chunk_body_incomplete")
			// Do not echo transport errors: they may include untrusted details.
			http.Error(w, "could not read complete chunk body; query upload status before retrying", 400)
		}
		return
	}
	sum := sha256.Sum256(data)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), digest) {
		result = "checksum_mismatch"
		http.Error(w, "chunk checksum mismatch", 400)
		return
	}
	f, err := regularOpen(m.stage, u.ID+".part", os.O_RDWR)
	if err != nil {
		http.Error(w, "staging file unavailable", 409)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, "cannot stat staging file", 500)
		return
	}
	size := st.Size()
	if offset > size {
		result = "offset_gap"
		received(w, size, 409)
		return
	}
	if offset > u.Size || count > u.Size-offset {
		result = "size_limit"
		http.Error(w, "chunk exceeds declared file size", 413)
		return
	}
	overlap := min(count, size-offset)
	if overlap > 0 {
		old := make([]byte, int(overlap))
		if _, err = f.ReadAt(old, offset); err != nil || !bytes.Equal(old, data[:int(overlap)]) {
			result = "offset_conflict"
			received(w, size, 409)
			return
		}
	}
	if count > overlap {
		if _, err = f.WriteAt(data[int(overlap):], offset+overlap); err != nil {
			http.Error(w, "write failed; query status before resuming", 500)
			return
		}
		if err = f.Sync(); err != nil {
			http.Error(w, "sync failed", 500)
			return
		}
	}
	u.Activity = time.Now()
	if err = m.save(u); err != nil {
		http.Error(w, "metadata write failed; retry safely", 500)
		return
	}
	result = "ok"
	received(w, max(size, offset+count), 200)
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
func fileHash(ctx context.Context, f *os.File) (string, error) {
	if _, err := f.Seek(0, 0); err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(h, contextReader{ctx, f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func stamp(st os.FileInfo) fileStamp {
	s := fileStamp{Size: st.Size(), Mtime: st.ModTime().UnixNano()}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		s.Dev = uint64(sys.Dev)
		s.Ino = sys.Ino
		s.Ctime = sys.Ctim.Sec*1e9 + sys.Ctim.Nsec
	}
	return s
}
func (m *FileManager) complete(w http.ResponseWriter, r *http.Request, u *upload) {
	result := "mismatch"
	defer func() { m.audit("complete", u.Path, u.Size, result) }()
	f, err := regularOpen(m.stage, u.ID+".part", os.O_RDONLY)
	if err != nil {
		http.Error(w, "staging file unavailable", 409)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() != u.Size {
		http.Error(w, "total size mismatch; staging kept", 409)
		return
	}
	digest, err := fileHash(r.Context(), f)
	if err != nil {
		http.Error(w, "checksum read failed; staging kept", 500)
		return
	}
	after, err := f.Stat()
	if err != nil || stamp(st) != stamp(after) || digest != u.SHA256 {
		http.Error(w, "whole-file checksum mismatch; staging kept", 409)
		return
	}
	dest, err := m.resolve(u.Path, true)
	if err != nil || dest == "." {
		result = "path_rejected"
		http.Error(w, "destination path no longer safe", 400)
		return
	}
	part := filepath.Join(stagingDir, u.ID+".part")
	if u.Overwrite {
		err = m.root.Rename(part, dest)
	} else {
		err = m.root.Link(part, dest)
		if err == nil {
			_ = m.stage.Remove(u.ID + ".part")
		}
	}
	if err != nil {
		result = "publish_conflict"
		http.Error(w, "cannot atomically publish (existing target or different filesystem); staging kept", 409)
		return
	}
	_ = m.stage.Remove(u.ID + ".json")
	delete(m.uploads, u.ID)
	u.Activity = time.Now()
	if len(m.completed) >= 256 {
		for id := range m.completed {
			delete(m.completed, id)
			break
		}
	}
	m.completed[u.ID] = u
	result = "ok"
	jsonReply(w, 200, map[string]any{"path": dest, "size": u.Size, "sha256": digest})
}
func parseRangeValue(r *http.Request, key string, def int64) (int64, error) {
	s := r.URL.Query().Get(key)
	if s == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, errors.New("invalid range")
	}
	return n, nil
}
func (m *FileManager) download(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	var count int64
	result := "invalid"
	defer func() { m.audit("download", path, count, result) }()
	if !method(w, r, "GET") {
		return
	}
	rel, err := m.resolve(path, false)
	if err != nil {
		code := 400
		if errors.Is(err, fs.ErrNotExist) {
			code = 404
		}
		http.Error(w, "invalid workspace path", code)
		return
	}
	select {
	case m.downloads <- struct{}{}:
		defer func() { <-m.downloads }()
	case <-r.Context().Done():
		return
	}
	f, err := regularOpen(m.root, rel, os.O_RDONLY)
	if err != nil {
		http.Error(w, "file unavailable", 404)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, "stat failed", 500)
		return
	}
	if st.Size() > m.cfg.MaxUploadSize {
		http.Error(w, "file exceeds transfer size limit", 413)
		return
	}
	offset, err := parseRangeValue(r, "offset", 0)
	if err != nil || offset > st.Size() {
		http.Error(w, "invalid offset", 416)
		return
	}
	length, err := parseRangeValue(r, "length", st.Size()-offset)
	if err != nil || length > st.Size()-offset {
		http.Error(w, "invalid length", 416)
		return
	}
	before := stamp(st)
	m.digestMu.Lock()
	cached, ok := m.digests[rel]
	m.digestMu.Unlock()
	digest := cached.SHA
	if !ok || cached.Stamp != before {
		digest, err = fileHash(r.Context(), f)
		if err != nil {
			http.Error(w, "checksum failed", 500)
			return
		}
		after, e := f.Stat()
		if e != nil || stamp(after) != before {
			http.Error(w, "file changed during checksum; retry", 409)
			return
		}
		m.digestMu.Lock()
		if len(m.digests) >= 128 {
			clear(m.digests)
		}
		m.digests[rel] = fileDigest{before, digest}
		m.digestMu.Unlock()
	}
	if _, err = f.Seek(offset, 0); err != nil {
		http.Error(w, "seek failed", 500)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Total-Size", strconv.FormatInt(st.Size(), 10))
	w.Header().Set("X-File-Sha256", digest)
	w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	w.WriteHeader(200)
	count, err = io.CopyN(w, contextReader{r.Context(), f}, length)
	result = "ok"
	if err != nil {
		result = "stream_failed"
	}
}
func (m *FileManager) list(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "GET") {
		return
	}
	rel, err := m.resolve(r.URL.Query().Get("path"), false)
	if err != nil {
		http.Error(w, "invalid workspace path", 400)
		return
	}
	f, err := m.root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		http.Error(w, "directory unavailable", 404)
		return
	}
	defer f.Close()
	entries, err := f.ReadDir(10001)
	if err != nil && err != io.EOF {
		http.Error(w, "not a readable directory", 400)
		return
	}
	if len(entries) > 10000 {
		http.Error(w, "directory too large (maximum 10000 entries)", 413)
		return
	}
	type entry struct {
		Name      string    `json:"name"`
		Size      int64     `json:"size"`
		Mtime     time.Time `json:"mtime"`
		Directory bool      `json:"directory"`
	}
	out := make([]entry, 0, len(entries))
	for _, e := range entries {
		if e.Name() == stagingDir {
			continue
		}
		info, err := e.Info()
		if err == nil {
			out = append(out, entry{e.Name(), info.Size(), info.ModTime(), info.IsDir()})
		}
	}
	jsonReply(w, 200, out)
}
