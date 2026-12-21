package server

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/brhacket/arena-jail/internal/sandbox"
)

const MaxOutput = 1 << 20
const MaxTimeout = 300

type ExecRequest struct {
	Cmd     string `json:"cmd"`
	Timeout int    `json:"timeout"`
}
type ExecResponse struct {
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	ExitCode  int    `json:"exit_code"`
	Truncated bool   `json:"truncated,omitempty"`
}

// limitedBuffer drains excess output so a noisy command cannot exhaust memory.
type limitedBuffer struct {
	mu        sync.Mutex
	b         bytes.Buffer
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	left := MaxOutput - b.b.Len()
	if len(p) > left {
		p = p[:left]
		b.truncated = true
	}
	_, _ = b.b.Write(p)
	return n, nil
}

func NewHTTPHandler(parent context.Context, r *sandbox.Runner, token string, gui ...*GUIManager) http.Handler {
	return newHTTPHandler(parent, r, token, nil, gui...)
}

// NewHTTPHandlerWithFiles installs file routes under the same auth middleware
// and listener as exec/GUI. The caller owns and closes the FileManager.
func NewHTTPHandlerWithFiles(parent context.Context, r *sandbox.Runner, token string, files *FileManager, gui ...*GUIManager) http.Handler {
	return newHTTPHandler(parent, r, token, files, gui...)
}
func newHTTPHandler(parent context.Context, r *sandbox.Runner, token string, files *FileManager, gui ...*GUIManager) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/exec", func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "method not allowed", 405)
			return
		}
		req.Body = http.MaxBytesReader(w, req.Body, 64<<10)
		var input ExecRequest
		dec := json.NewDecoder(req.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&input); err != nil {
			http.Error(w, "invalid JSON body", 400)
			return
		}
		if err := dec.Decode(new(any)); err != io.EOF {
			http.Error(w, "expected one JSON object", 400)
			return
		}
		if strings.TrimSpace(input.Cmd) == "" || input.Timeout < 0 || input.Timeout > MaxTimeout {
			http.Error(w, "cmd required; timeout must be 0..300 seconds", 400)
			return
		}
		if input.Timeout == 0 {
			input.Timeout = 30
		}
		ctx, cancel := context.WithTimeout(req.Context(), time.Duration(input.Timeout)*time.Second)
		defer cancel()
		stop := context.AfterFunc(parent, cancel)
		defer stop()
		var stdout, stderr limitedBuffer
		code, err := r.RunIO(ctx, input.Cmd, false, nil, &stdout, &stderr)
		if err != nil {
			_, _ = stderr.Write([]byte(err.Error() + "\n"))
		}
		_ = json.NewEncoder(w).Encode(ExecResponse{stdout.b.String(), stderr.b.String(), code, stdout.truncated || stderr.truncated})
	})
	if files != nil {
		files.register(mux)
	}
	if len(gui) > 0 && gui[0] != nil {
		registerGUI(mux, gui[0])
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if subtle.ConstantTimeCompare([]byte(req.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, req)
	})
}
