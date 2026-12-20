package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const MaxScreenshot = 12 << 20

// GUI execution shares the regular sandbox boundary and execution slots.
// It never captures the host desktop or accepts input-control requests.
type guiRunner interface {
	Isolated() bool
	RunGUI(context.Context, string, int, int, string, io.Writer, io.Writer) (int, error)
}
type GUIManager struct {
	mu     sync.Mutex
	parent context.Context
	cancel context.CancelFunc
	runner guiRunner
	job    *guiJob
}
type guiJob struct {
	dir           string
	width, height int
	cancel        context.CancelFunc
	done          chan struct{}
	out, stderr   limitedBuffer
	code          int
	err           error
	finished      bool
}
type GUIRequest struct {
	Cmd     string `json:"cmd"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	Timeout int    `json:"timeout"`
}
type GUIStatus struct {
	State     string `json:"state"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	ExitCode  *int   `json:"exit_code,omitempty"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated,omitempty"`
}

func NewGUIManager(parent context.Context, r guiRunner) (*GUIManager, error) {
	if !r.Isolated() {
		return nil, errors.New("GUI requires Bubblewrap")
	}
	ctx, cancel := context.WithCancel(parent)
	return &GUIManager{parent: ctx, cancel: cancel, runner: r}, nil
}

func (m *GUIManager) Start(input GUIRequest) error {
	if strings.TrimSpace(input.Cmd) == "" || len(input.Cmd) > 64<<10 {
		return errors.New("cmd is required (maximum 64 KiB)")
	}
	if input.Width == 0 {
		input.Width = 1280
	}
	if input.Height == 0 {
		input.Height = 720
	}
	if input.Timeout == 0 {
		input.Timeout = 300
	}
	if input.Width < 320 || input.Width > 1920 || input.Height < 240 || input.Height > 1080 || input.Timeout < 1 || input.Timeout > 1800 {
		return errors.New("width 320..1920, height 240..1080, timeout 1..1800 seconds required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.parent.Err() != nil {
		return m.parent.Err()
	}
	if m.job != nil && !m.job.finished {
		return errGUIBusy
	}
	dir, err := os.MkdirTemp("", "arena-jail-gui-")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(m.parent, time.Duration(input.Timeout)*time.Second)
	j := &guiJob{dir: dir, width: input.Width, height: input.Height, cancel: cancel, done: make(chan struct{})}
	m.job = j
	go func() {
		code, err := m.runner.RunGUI(ctx, input.Cmd, input.Width, input.Height, dir, &j.out, &j.stderr)
		cancel()
		if err != nil {
			_, _ = j.stderr.Write([]byte(err.Error() + "\n"))
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		// Remove all export state before marking done, including attacker-created
		// symlinks (RemoveAll unlinks them; it does not traverse their targets).
		_ = removeGUIExport(j.dir)
		j.code = code
		j.err = err
		j.finished = true
		close(j.done)
	}()
	return nil
}

var errGUIBusy = errors.New("a GUI job is already running; stop it first")

func (b *limitedBuffer) snapshot() (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String(), b.truncated
}
func (m *GUIManager) Status() GUIStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.job == nil {
		return GUIStatus{State: "idle"}
	}
	j := m.job
	out, a := j.out.snapshot()
	stderr, b := j.stderr.snapshot()
	s := GUIStatus{State: "running", Width: j.width, Height: j.height, Stdout: out, Stderr: stderr, Truncated: a || b}
	if j.finished {
		s.State = "exited"
		code := j.code
		s.ExitCode = &code
	}
	return s
}

func (m *GUIManager) Stop(ctx context.Context) error {
	m.mu.Lock()
	j := m.job
	if j != nil {
		j.cancel()
	}
	m.mu.Unlock()
	if j == nil {
		return nil
	}
	select {
	case <-j.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (m *GUIManager) Close() { m.cancel(); _ = m.Stop(context.Background()) }

// Open with NOFOLLOW and NONBLOCK: a sandboxed app can forge the export file.
// Never follow symlinks into host files or hang on a FIFO/device. Only bounded,
// dimension-checked PNG bytes may be returned to the authenticated caller.
func (m *GUIManager) Screenshot() ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.job == nil || m.job.finished {
		return nil, errors.New("no running GUI job")
	}
	fd, err := syscall.Open(filepath.Join(m.job.dir, "frame.png"), syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, errors.New("screenshot not ready; poll /gui/status and retry")
	}
	f := os.NewFile(uintptr(fd), "frame.png")
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > MaxScreenshot {
		return nil, errors.New("invalid screenshot export")
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxScreenshot+1))
	if err != nil || len(data) > MaxScreenshot {
		return nil, errors.New("invalid screenshot size")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != m.job.width || cfg.Height != m.job.height {
		return nil, errors.New("invalid screenshot dimensions or format")
	}
	return data, nil
}

// registerGUI is called on the SAME bearer-protected mux as /exec. GUI routes
// do not exist unless explicitly enabled by the local user with --gui.
func registerGUI(mux *http.ServeMux, m *GUIManager) {
	mux.HandleFunc("/gui/start", func(w http.ResponseWriter, r *http.Request) {
		if !method(w, r, "POST") {
			return
		}
		var input GUIRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid JSON body", 400)
			return
		}
		if err := m.Start(input); err != nil {
			code := 400
			if errors.Is(err, errGUIBusy) {
				code = 409
			}
			http.Error(w, err.Error(), code)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]string{"state": "starting", "status": "/gui/status", "screenshot": "/gui/screenshot"})
	})
	mux.HandleFunc("/gui/status", func(w http.ResponseWriter, r *http.Request) {
		if method(w, r, "GET") {
			_ = json.NewEncoder(w).Encode(m.Status())
		}
	})
	mux.HandleFunc("/gui/screenshot", func(w http.ResponseWriter, r *http.Request) {
		if !method(w, r, "GET") {
			return
		}
		data, err := m.Screenshot()
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		_, _ = w.Write(data)
	})
	mux.HandleFunc("/gui/stop", func(w http.ResponseWriter, r *http.Request) {
		if !method(w, r, "POST") {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := m.Stop(ctx); err != nil {
			http.Error(w, "GUI stop timed out", 503)
			return
		}
		_ = json.NewEncoder(w).Encode(m.Status())
	})
}
func method(w http.ResponseWriter, r *http.Request, want string) bool {
	if r.Method != want {
		w.Header().Set("Allow", want)
		http.Error(w, "method not allowed", 405)
		return false
	}
	return true
}

// The app can chmod its export directory. Restore owner access on directories
// only after the whole sandbox is dead, without following symlinks or changing
// regular-file permissions (which could affect project hardlinks).
func removeGUIExport(dir string) error {
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if d != nil && d.IsDir() {
			if e := os.Chmod(path, 0700); e != nil {
				return e
			}
		}
		return err
	})
	return os.RemoveAll(dir)
}
