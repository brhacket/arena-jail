package server

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

type fakeGUI struct {
	started chan string
	finish  bool
}

func (f *fakeGUI) Isolated() bool { return true }
func (f *fakeGUI) RunGUI(ctx context.Context, cmd string, w, h int, dir string, out, stderr io.Writer) (int, error) {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(1, 1, color.White)
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	_ = os.WriteFile(filepath.Join(dir, "frame.png"), b.Bytes(), 0600)
	_, _ = io.WriteString(out, "gui output")
	f.started <- dir
	if f.finish {
		return 0, nil
	}
	<-ctx.Done()
	return 124, ctx.Err()
}
func guiFixture(t *testing.T) (*GUIManager, *fakeGUI, string) {
	t.Helper()
	f := &fakeGUI{started: make(chan string, 1)}
	m, err := NewGUIManager(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	if err = m.Start(GUIRequest{Cmd: "app", Width: 320, Height: 240}); err != nil {
		t.Fatal(err)
	}
	dir := <-f.started
	return m, f, dir
}
func TestGUIStartScreenshotStop(t *testing.T) {
	m, _, dir := guiFixture(t)
	if err := m.Start(GUIRequest{Cmd: "second"}); err != errGUIBusy {
		t.Fatalf("busy: %v", err)
	}
	data, err := m.Screenshot()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != 320 || cfg.Height != 240 {
		t.Fatalf("PNG %v %+v", err, cfg)
	}
	if got := m.Status(); got.State != "running" || got.Stdout != "gui output" {
		t.Fatalf("%+v", got)
	}
	if err = m.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := m.Status(); got.State != "exited" || got.ExitCode == nil || *got.ExitCode != 124 {
		t.Fatalf("%+v", got)
	}
	if _, err = os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("export remains: %v", err)
	}
	if _, err = m.Screenshot(); err == nil {
		t.Fatal("snapshot after stop")
	}
}
func TestGUIExportRejectsSymlinksFIFOsAndBadPNG(t *testing.T) {
	for _, kind := range []string{"symlink", "fifo", "bad", "oversize", "directory"} {
		t.Run(kind, func(t *testing.T) {
			m, _, dir := guiFixture(t)
			path := filepath.Join(dir, "frame.png")
			_ = os.Remove(path)
			var err error
			switch kind {
			case "symlink":
				secret := filepath.Join(t.TempDir(), "host-secret")
				_ = os.WriteFile(secret, []byte("secret"), 0600)
				err = os.Symlink(secret, path)
			case "fifo":
				err = syscall.Mkfifo(path, 0600)
			case "bad":
				err = os.WriteFile(path, []byte("not a PNG"), 0600)
			case "oversize":
				var f *os.File
				f, err = os.Create(path)
				if err == nil {
					err = f.Truncate(MaxScreenshot + 1)
					_ = f.Close()
				}
			case "directory":
				err = os.Mkdir(path, 0700)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = m.Screenshot(); err == nil {
				t.Fatal("unsafe export accepted")
			}
		})
	}
}
func TestGUIValidationAndParentCleanup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &fakeGUI{started: make(chan string, 1)}
	m, err := NewGUIManager(ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, in := range []GUIRequest{{}, {Cmd: "x", Width: 1}, {Cmd: "x", Height: 2000}, {Cmd: "x", Timeout: 1801}, {Cmd: "x", Timeout: -1}} {
		if m.Start(in) == nil {
			t.Fatalf("accepted %+v", in)
		}
	}
	if err = m.Start(GUIRequest{Cmd: "x", Width: 320, Height: 240}); err != nil {
		t.Fatal(err)
	}
	dir := <-f.started
	cancel()
	stopCtx, done := context.WithTimeout(context.Background(), time.Second)
	defer done()
	if err = m.Stop(stopCtx); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("parent shutdown leaked export")
	}
}
func TestGUIHTTPAuthenticationAndMethods(t *testing.T) {
	f := &fakeGUI{started: make(chan string, 1)}
	m, _ := NewGUIManager(context.Background(), f)
	defer m.Close()
	h := NewHTTPHandler(context.Background(), testRunner(t), "token", m)
	request := func(method, path, body, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	for _, path := range []string{"/exec", "/gui/start", "/gui/status", "/gui/screenshot", "/gui/stop"} {
		if w := request("GET", path, "", ""); w.Code != 401 {
			t.Fatalf("unauth %s: %d", path, w.Code)
		}
	}
	if w := request("GET", "/gui/start", "", "token"); w.Code != 405 {
		t.Fatal(w.Code)
	}
	if w := request("POST", "/gui/start", `{"cmd":"x","unknown":true}`, "token"); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if w := request("POST", "/gui/start", `{"cmd":"x","width":320,"height":240}`, "token"); w.Code != 202 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	<-f.started
	if w := request("GET", "/gui/screenshot", "", "token"); w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	if w := request("POST", "/gui/start", `{"cmd":"other"}`, "token"); w.Code != 409 {
		t.Fatal(w.Code)
	}
	if w := request("POST", "/gui/stop", "", "token"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	w := request("GET", "/gui/status", "", "token")
	var status GUIStatus
	_ = json.Unmarshal(w.Body.Bytes(), &status)
	if status.State != "exited" {
		t.Fatal(status)
	}
	if w = request("POST", "/gui/input", `{}`, "token"); w.Code != 404 {
		t.Fatal("input control must not exist")
	}
}
func TestGUIOffByDefault(t *testing.T) {
	h := NewHTTPHandler(context.Background(), testRunner(t), "token")
	req := httptest.NewRequest("GET", "/gui/status", nil)
	req.Header.Set("Authorization", "Bearer token")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}

func TestGUIExportCleanupHandlesPermissionsAndSymlinks(t *testing.T) {
	dir := t.TempDir()
	nested := filepath.Join(dir, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	secretDir := t.TempDir()
	secret := filepath.Join(secretDir, "keep")
	if err := os.WriteFile(secret, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretDir, filepath.Join(nested, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(nested, 0000); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0000); err != nil {
		t.Fatal(err)
	}
	if err := removeGUIExport(dir); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(secret); err != nil || string(data) != "keep" {
		t.Fatalf("followed host symlink: %s %v", data, err)
	}
}
