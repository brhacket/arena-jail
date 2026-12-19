package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/brhacket/arena-jail/internal/sandbox"
)

func testRunner(t *testing.T) *sandbox.Runner {
	t.Helper()
	r, err := sandbox.New(t.TempDir(), true, false)
	if err != nil {
		t.Fatal(err)
	}
	r.Bwrap = ""
	return r
}
func TestHTTPValidation(t *testing.T) {
	h := NewHTTPHandler(context.Background(), testRunner(t), "secret")
	for _, tc := range []struct {
		method, token, body string
		status              int
	}{
		{"POST", "", "{}", 401}, {"POST", "wrong", "{}", 401}, {"GET", "secret", "", 405}, {"POST", "secret", "{", 400}, {"POST", "secret", `{"cmd":"true","timeout":301}`, 400}, {"POST", "secret", `{"cmd":"true","timeout":-1}`, 400}, {"POST", "secret", `{"cmd":"true","extra":1}`, 400}, {"POST", "secret", `{"cmd":"true"} {}`, 400}, {"POST", "secret", `{}`, 400}, {"POST", "secret", strings.Repeat(" ", 65<<10), 400},
	} {
		t.Run(tc.method+tc.body[:min(len(tc.body), 30)], func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/exec", strings.NewReader(tc.body))
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("got %d want %d", w.Code, tc.status)
			}
		})
	}
}
func TestHTTPExec(t *testing.T) {
	h := NewHTTPHandler(context.Background(), testRunner(t), "secret")
	for _, tc := range []struct {
		cmd           string
		timeout, code int
		out, stderr   string
	}{
		{"printf hello; printf error >&2; exit 9", 0, 9, "hello", "error"},
		{"sleep 10", 1, 124, "", "context deadline exceeded\n"},
	} {
		data, _ := json.Marshal(ExecRequest{tc.cmd, tc.timeout})
		req := httptest.NewRequest("POST", "/exec", strings.NewReader(string(data)))
		req.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var got ExecResponse
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.ExitCode != tc.code || got.Stdout != tc.out || got.Stderr != tc.stderr {
			t.Fatalf("got %+v", got)
		}
	}
}
func TestOutputCap(t *testing.T) {
	var b limitedBuffer
	p := []byte(strings.Repeat("x", MaxOutput+100))
	n, err := b.Write(p)
	if err != nil || n != len(p) || b.b.Len() != MaxOutput || !b.truncated {
		t.Fatal("output not capped")
	}
	_, _ = b.Write(p)
	if b.b.Len() != MaxOutput {
		t.Fatal("cap grew")
	}
}
func TestCancelHTTP(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h := NewHTTPHandler(ctx, testRunner(t), "secret")
	req := httptest.NewRequest(http.MethodPost, "/exec", strings.NewReader(`{"cmd":"sleep 10"}`))
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var got ExecResponse
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.ExitCode != 124 {
		t.Fatalf("not cancelled: %+v", got)
	}
}
