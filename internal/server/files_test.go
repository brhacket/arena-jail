package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func digest(data []byte) string { s := sha256.Sum256(data); return hex.EncodeToString(s[:]) }

type fileFixture struct {
	m   *FileManager
	h   http.Handler
	dir string
}

func newFileFixture(t *testing.T, cfg FileConfig) *fileFixture {
	t.Helper()
	dir := t.TempDir()
	if cfg.Audit == nil {
		cfg.Audit = log.New(&bytes.Buffer{}, "", 0)
	}
	m, err := NewFileManager(context.Background(), dir, "token", cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return &fileFixture{m, NewHTTPHandlerWithFiles(context.Background(), testRunner(t), "token", m), dir}
}
func (f *fileFixture) req(method, path string, body []byte, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer token")
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}
func (f *fileFixture) init(t *testing.T, path string, data []byte) string {
	t.Helper()
	b, _ := json.Marshal(uploadInit{Path: path, Size: int64(len(data)), SHA256: digest(data)})
	w := f.req("POST", "/files/upload/init", b)
	if w.Code != 201 {
		t.Fatalf("init %d %s", w.Code, w.Body.String())
	}
	var out map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out["upload_id"]
}
func (f *fileFixture) chunk(id string, offset int, data []byte) *httptest.ResponseRecorder {
	return f.req("PUT", fmt.Sprintf("/files/upload/%s?offset=%d", id, offset), data, "X-Chunk-Sha256", digest(data))
}
func TestFileUploadIdempotencyAndAtomicComplete(t *testing.T) {
	f := newFileFixture(t, DefaultFileConfig())
	data := []byte("abcdefgh")
	id := f.init(t, "/workspace/output.bin", data)
	for i := 0; i < 2; i++ {
		if w := f.chunk(id, 0, data[:4]); w.Code != 200 {
			t.Fatalf("chunk: %d %s", w.Code, w.Body.String())
		}
	}
	if w := f.chunk(id, 7, data[:1]); w.Code != 409 || !strings.Contains(w.Body.String(), `"received_bytes":4`) {
		t.Fatalf("gap %d %s", w.Code, w.Body.String())
	}
	if w := f.chunk(id, 0, []byte("xxxx")); w.Code != 409 {
		t.Fatalf("different replay %d", w.Code)
	}
	if w := f.chunk(id, 2, data[2:]); w.Code != 200 {
		t.Fatalf("overlap recovery %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(f.dir, "output.bin")); !os.IsNotExist(err) {
		t.Fatal("destination visible before complete")
	}
	for i := 0; i < 2; i++ {
		if w := f.req("POST", "/files/upload/"+id+"/complete", nil); w.Code != 200 {
			t.Fatalf("complete %d %s", w.Code, w.Body.String())
		}
	}
	got, err := os.ReadFile(filepath.Join(f.dir, "output.bin"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("%q %v", got, err)
	}
	entries, _ := os.ReadDir(filepath.Join(f.dir, stagingDir))
	if len(entries) != 0 {
		t.Fatalf("staging leftovers: %v", entries)
	}
	w := f.req("GET", "/files/download?path=output.bin&offset=2&length=3", nil)
	if w.Code != 200 || w.Body.String() != "cde" || w.Header().Get("X-Total-Size") != "8" || w.Header().Get("X-File-Sha256") != digest(data) {
		t.Fatalf("download %d %v %s", w.Code, w.Header(), w.Body.String())
	}
	if w = f.req("GET", "/files/list?path=/workspace", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "output.bin") || strings.Contains(w.Body.String(), stagingDir) {
		t.Fatalf("list %d %s", w.Code, w.Body.String())
	}
}
func TestFileChecksumsAndSizeLimits(t *testing.T) {
	cfg := DefaultFileConfig()
	cfg.MaxChunkSize = 4
	cfg.MaxUploadSize = 8
	f := newFileFixture(t, cfg)
	id := f.init(t, "file", []byte("good"))
	w := f.req("PUT", "/files/upload/"+id+"?offset=0", []byte("bad"), "X-Chunk-Sha256", digest([]byte("not bad")))
	if w.Code != 400 {
		t.Fatal(w.Code)
	}
	if w = f.chunk(id, 0, []byte("12345")); w.Code != 413 {
		t.Fatal(w.Code)
	}
	if w = f.chunk(id, 0, []byte("oops")); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w = f.req("POST", "/files/upload/"+id+"/complete", nil); w.Code != 409 {
		t.Fatal(w.Code)
	}
	if _, err := os.Stat(filepath.Join(f.dir, stagingDir, id+".part")); err != nil {
		t.Fatal("checksum mismatch deleted staging")
	}
	body, _ := json.Marshal(uploadInit{Path: "large", Size: 9, SHA256: digest(nil)})
	if w = f.req("POST", "/files/upload/init", body); w.Code != 413 {
		t.Fatal(w.Code)
	}
	id2 := f.init(t, "small", []byte("hi"))
	if w = f.chunk(id2, 0, []byte("abc")); w.Code != 413 {
		t.Fatal(w.Code)
	}
	if w = f.req("GET", "/files/download?path=file&offset=-1", nil); w.Code == 200 {
		t.Fatal("negative range accepted")
	}
}
func TestFilePathsAndStagingSymlinks(t *testing.T) {
	f := newFileFixture(t, DefaultFileConfig())
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret")
	_ = os.WriteFile(secret, []byte("secret"), 0600)
	_ = os.Symlink(outside, filepath.Join(f.dir, "escape"))
	_ = os.Symlink(secret, filepath.Join(f.dir, "link"))
	for _, path := range []string{"../secret", "nested/../../secret", secret, "escape/secret", "link", stagingDir + "/x", "/workspace/../secret"} {
		body, _ := json.Marshal(uploadInit{Path: path, Size: 0, SHA256: digest(nil)})
		if w := f.req("POST", "/files/upload/init", body); w.Code < 400 {
			t.Fatalf("init allowed %s", path)
		}
		for _, endpoint := range []string{"/files/download?path=", "/files/list?path="} {
			if w := f.req("GET", endpoint+url.QueryEscape(path), nil); w.Code < 400 {
				t.Fatalf("read allowed %s", path)
			}
		}
	}
	_ = os.WriteFile(filepath.Join(f.dir, "inside"), []byte("safe"), 0600)
	_ = os.Symlink("inside", filepath.Join(f.dir, "safe-link"))
	if w := f.req("GET", "/files/download?path=safe-link", nil); w.Code != 200 || w.Body.String() != "safe" {
		t.Fatalf("inside symlink %d %s", w.Code, w.Body.String())
	}
	id := f.init(t, "target", []byte("x"))
	part := filepath.Join(f.dir, stagingDir, id+".part")
	_ = os.Remove(part)
	_ = os.Symlink(secret, part)
	if w := f.chunk(id, 0, []byte("x")); w.Code < 400 {
		t.Fatal("followed staging symlink")
	}
	if got, _ := os.ReadFile(secret); string(got) != "secret" {
		t.Fatal("modified host file")
	}
}
func TestFileAuthOnEveryRoute(t *testing.T) {
	f := newFileFixture(t, DefaultFileConfig())
	id := strings.Repeat("a", 32)
	for _, tc := range []struct{ method, path string }{{"POST", "/files/upload/init"}, {"PUT", "/files/upload/" + id + "?offset=0"}, {"GET", "/files/upload/" + id}, {"POST", "/files/upload/" + id + "/complete"}, {"DELETE", "/files/upload/" + id}, {"GET", "/files/download?path=x"}, {"GET", "/files/list?path=."}} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Fatalf("%s: %d", tc.path, w.Code)
		}
	}
}
func TestUploadLimitsAbortAndInitReplay(t *testing.T) {
	cfg := DefaultFileConfig()
	cfg.MaxOpenUploads = 1
	f := newFileFixture(t, cfg)
	b, _ := json.Marshal(uploadInit{Path: "target", Size: 0, SHA256: digest(nil)})
	key := strings.Repeat("a", 32)
	a := f.req("POST", "/files/upload/init", b, "Idempotency-Key", key)
	replay := f.req("POST", "/files/upload/init", b, "Idempotency-Key", key)
	if a.Code != 201 || replay.Code != 200 || a.Body.String() != replay.Body.String() {
		t.Fatalf("init replay %d %d", a.Code, replay.Code)
	}
	if w := f.req("POST", "/files/upload/init", b); w.Code != 429 {
		t.Fatal(w.Code)
	}
	var out map[string]string
	_ = json.Unmarshal(a.Body.Bytes(), &out)
	if w := f.req("DELETE", "/files/upload/"+out["upload_id"], nil); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if w := f.req("POST", "/files/upload/init", b); w.Code != 201 {
		t.Fatal(w.Code)
	}
}
func TestExpiredUploadsStartupAndPeriodic(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultFileConfig()
	cfg.Audit = log.New(ioDiscard{}, "", 0)
	m, err := NewFileManager(context.Background(), dir, "token", cfg)
	if err != nil {
		t.Fatal(err)
	}
	f := &fileFixture{m, NewHTTPHandlerWithFiles(context.Background(), testRunner(t), "token", m), dir}
	id := f.init(t, "old", []byte("x"))
	m.mu.Lock()
	m.uploads[id].Activity = time.Now().Add(-25 * time.Hour)
	_ = m.save(m.uploads[id])
	m.mu.Unlock()
	m.Close()
	m, err = NewFileManager(context.Background(), dir, "token", cfg)
	if err != nil {
		t.Fatal(err)
	}
	m.Close()
	entries, _ := os.ReadDir(filepath.Join(dir, stagingDir))
	if len(entries) != 0 {
		t.Fatal("startup did not expire staging")
	}
	cfg.UploadTTL = 20 * time.Millisecond
	cfg.CleanupInterval = 5 * time.Millisecond
	f = newFileFixture(t, cfg)
	id = f.init(t, "periodic", nil)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, err = os.Stat(filepath.Join(f.dir, stagingDir, id+".part")); os.IsNotExist(err) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("periodic cleanup did not run")
}

type ioDiscard struct{}

func (ioDiscard) Write(p []byte) (int, error) { return len(p), nil }
func TestFilePathSwapCannotReadHost(t *testing.T) {
	f := newFileFixture(t, DefaultFileConfig())
	outside := filepath.Join(t.TempDir(), "host")
	_ = os.WriteFile(outside, []byte("HOST SECRET"), 0600)
	path := filepath.Join(f.dir, "race")
	_ = os.WriteFile(path, []byte("safe"), 0600)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			_ = os.Remove(path)
			_ = os.Symlink(outside, path)
			_ = os.Remove(path)
			_ = os.WriteFile(path, []byte("safe"), 0600)
		}
	}()
	for i := 0; i < 50; i++ {
		w := f.req("GET", "/files/download?path=race", nil)
		if strings.Contains(w.Body.String(), "HOST SECRET") {
			close(done)
			wg.Wait()
			t.Fatal("host escape")
		}
	}
	close(done)
	wg.Wait()
}

func TestFileAuditAndOverwrite(t *testing.T) {
	var logs bytes.Buffer
	cfg := DefaultFileConfig()
	cfg.Audit = log.New(&logs, "", 0)
	f := newFileFixture(t, cfg)
	if w := f.req("GET", "/files/download?path=missing", nil); w.Code != 404 {
		t.Fatalf("new-file probe must be 404, got %d", w.Code)
	}
	data := []byte("payload")
	id := f.init(t, "token-file", data)
	_ = f.chunk(id, 0, data)
	_ = f.req("POST", "/files/upload/"+id+"/complete", nil)
	_ = f.req("GET", "/files/download?path=token-file&length=0", nil)
	other := f.init(t, "abort-file", nil)
	_ = f.req("DELETE", "/files/upload/"+other, nil)
	text := logs.String()
	if strings.Contains(text, "token") {
		t.Fatalf("token leaked: %s", text)
	}
	for _, action := range []string{"init", "chunk", "complete", "download", "abort"} {
		if !strings.Contains(text, "action="+action) {
			t.Fatalf("missing audit %s", action)
		}
	}
	next := []byte("replacement")
	body, _ := json.Marshal(uploadInit{Path: "token-file", Size: int64(len(next)), SHA256: digest(next), Overwrite: true})
	w := f.req("POST", "/files/upload/init", body)
	if w.Code != 201 {
		t.Fatal(w.Body.String())
	}
	var out map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	_ = f.chunk(out["upload_id"], 0, next)
	w = f.req("POST", "/files/upload/"+out["upload_id"]+"/complete", nil)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	got, _ := os.ReadFile(filepath.Join(f.dir, "token-file"))
	if !bytes.Equal(got, next) {
		t.Fatal("overwrite failed")
	}
}
func TestFileStageDirectoryCannotBeSymlink(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, stagingDir)); err != nil {
		t.Fatal(err)
	}
	if m, err := NewFileManager(context.Background(), dir, "token", DefaultFileConfig()); err == nil {
		m.Close()
		t.Fatal("symlink staging directory allowed")
	}
}

func TestFileManagerRestartResumesOnlySameToken(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultFileConfig()
	cfg.Audit = log.New(ioDiscard{}, "", 0)
	manager, err := NewFileManager(context.Background(), dir, "token", cfg)
	if err != nil {
		t.Fatal(err)
	}
	fixture := &fileFixture{manager, NewHTTPHandlerWithFiles(context.Background(), testRunner(t), "token", manager), dir}
	data := []byte("persisted upload")
	id := fixture.init(t, "saved", data)
	if w := fixture.chunk(id, 0, data[:4]); w.Code != 200 {
		t.Fatal(w.Code)
	}
	manager.Close()
	manager, err = NewFileManager(context.Background(), dir, "token", cfg)
	if err != nil {
		t.Fatal(err)
	}
	fixture = &fileFixture{manager, NewHTTPHandlerWithFiles(context.Background(), testRunner(t), "token", manager), dir}
	if w := fixture.req("GET", "/files/upload/"+id, nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"received_bytes":4`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	manager.Close()
	manager, err = NewFileManager(context.Background(), dir, "another-token", cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	h := NewHTTPHandlerWithFiles(context.Background(), testRunner(t), "another-token", manager)
	r := httptest.NewRequest("GET", "/files/upload/"+id, nil)
	r.Header.Set("Authorization", "Bearer another-token")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 404 {
		t.Fatal("new token must not own previous upload IDs")
	}
}

func TestFileUploadChunkBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name         string
		total, chunk int
	}{
		{"512KiB", 512 << 10, 256 << 10}, {"1MiB", 1 << 20, 256 << 10},
		{"4MiB", 4 << 20, 4 << 20}, {"unaligned", 1 << 20, 262143},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFileFixture(t, DefaultFileConfig())
			data := make([]byte, tc.total)
			if _, err := rand.Read(data); err != nil {
				t.Fatal(err)
			}
			id := f.init(t, "result", data)
			for offset := 0; offset < len(data); offset += tc.chunk {
				end := min(offset+tc.chunk, len(data))
				for replay := 0; replay < 2; replay++ {
					w := f.chunk(id, offset, data[offset:end])
					if w.Code != 200 {
						t.Fatalf("offset=%d replay=%d: %d %s", offset, replay, w.Code, w.Body.String())
					}
					var out struct {
						Received int64 `json:"received_bytes"`
					}
					if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Received != int64(end) {
						t.Fatalf("offset=%d response=%s err=%v", offset, w.Body.String(), err)
					}
				}
			}
			if w := f.req("POST", "/files/upload/"+id+"/complete", nil); w.Code != 200 {
				t.Fatalf("complete: %d %s", w.Code, w.Body.String())
			}
			got, err := os.ReadFile(filepath.Join(f.dir, "result"))
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("published bytes mismatch: %v", err)
			}
		})
	}
}

// Simulate a request terminated before the entire body arrives.
type interruptedChunkBody struct{ sent bool }

func (b *interruptedChunkBody) Read(p []byte) (int, error) {
	if b.sent {
		return 0, io.ErrUnexpectedEOF
	}
	b.sent = true
	return copy(p, []byte("ab")), nil
}
func (*interruptedChunkBody) Close() error { return nil }

func TestFileChunkReadAndChecksumFailuresWriteNothing(t *testing.T) {
	f := newFileFixture(t, DefaultFileConfig())
	id := f.init(t, "result", []byte("abcd"))
	endpoint := "/files/upload/" + id + "?offset=0"
	w := f.req("PUT", endpoint, []byte("abcd"))
	if w.Code != 400 || !strings.Contains(w.Body.String(), "X-Chunk-Sha256 required") {
		t.Fatalf("missing checksum: %d %s", w.Code, w.Body.String())
	}
	w = f.req("PUT", endpoint, []byte("abce"), "X-Chunk-Sha256", digest([]byte("abcd")))
	if w.Code != 400 || !strings.Contains(w.Body.String(), "checksum mismatch") {
		t.Fatalf("checksum: %d %s", w.Code, w.Body.String())
	}
	r := httptest.NewRequest("PUT", endpoint, nil)
	r.Body = &interruptedChunkBody{}
	r.ContentLength = 4
	r.Header.Set("Authorization", "Bearer token")
	r.Header.Set("X-Chunk-Sha256", digest([]byte("abcd")))
	w = httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != 400 || w.Header().Get("X-Arena-Error") != "chunk_body_incomplete" || !strings.Contains(w.Body.String(), "could not read complete chunk body") {
		t.Fatalf("interruption: %d %s", w.Code, w.Body.String())
	}
	st, err := os.Stat(filepath.Join(f.dir, stagingDir, id+".part"))
	if err != nil || st.Size() != 0 {
		t.Fatalf("failed chunk wrote data: %v %v", st, err)
	}
	if w = f.chunk(id, 0, []byte("abcd")); w.Code != 200 {
		t.Fatalf("recovery: %d %s", w.Code, w.Body.String())
	}
}

func TestFileUploadMissingParentMessage(t *testing.T) {
	f := newFileFixture(t, DefaultFileConfig())
	body, _ := json.Marshal(uploadInit{Path: ".arena-diag/test.bin", Size: 0, SHA256: digest(nil)})
	w := f.req("POST", "/files/upload/init", body)
	if w.Code != 400 || strings.TrimSpace(w.Body.String()) != "parent directory does not exist: .arena-diag" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestFileChunkExtendsServerReadDeadline(t *testing.T) {
	f := newFileFixture(t, DefaultFileConfig())
	data := []byte("slow chunk")
	id := f.init(t, "slow.bin", data)
	srv := httptest.NewUnstartedServer(f.h)
	srv.Config.ReadTimeout = 100 * time.Millisecond
	srv.Start()
	defer srv.Close()
	reader, writer := io.Pipe()
	defer reader.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer writer.Close()
		if _, err := writer.Write(data[:1]); err != nil {
			return
		}
		time.Sleep(300 * time.Millisecond)
		_, _ = writer.Write(data[1:])
	}()
	req, err := http.NewRequest("PUT", srv.URL+"/files/upload/"+id+"?offset=0", reader)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = int64(len(data))
	req.Header.Set("Authorization", "Bearer token")
	req.Header.Set("X-Chunk-Sha256", digest(data))
	client := srv.Client()
	client.Timeout = 5 * time.Second
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	<-done
	if resp.StatusCode != 200 {
		t.Fatalf("slow body: %d %s", resp.StatusCode, body)
	}
	if w := f.req("POST", "/files/upload/"+id+"/complete", nil); w.Code != 200 {
		t.Fatalf("complete: %d %s", w.Code, w.Body.String())
	}
}
