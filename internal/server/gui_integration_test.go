package server

import (
	"bytes"
	"context"
	"image/png"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/brhacket/arena-jail/internal/sandbox"
)

func TestGUIBubblewrapIntegration(t *testing.T) {
	for _, tool := range []string{"bwrap", "Xvfb", "import", "xlogo", "glxinfo"} {
		if _, err := exec.LookPath(tool); err != nil {
			if os.Getenv("ARENA_REQUIRE_GUI") == "1" {
				t.Fatalf("missing %s", tool)
			}
			t.Skipf("%s unavailable", tool)
		}
	}
	r, err := sandbox.New(t.TempDir(), false, false)
	if err != nil {
		t.Fatal(err)
	}
	check, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var logs bytes.Buffer
	code, err := r.RunIO(check, "true", false, nil, &logs, &logs)
	if code != 0 || err != nil {
		if os.Getenv("ARENA_REQUIRE_GUI") == "1" {
			t.Fatalf("bwrap: %d %v %s", code, err, logs.String())
		}
		t.Skip("unprivileged namespaces unavailable")
	}
	m, err := NewGUIManager(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err = m.Start(GUIRequest{Cmd: `test "$DISPLAY" = :77 && test ! -S /run/user/1000/wayland-0 && test "$__GLX_VENDOR_LIBRARY_NAME" = mesa && test -r "$__EGL_VENDOR_LIBRARY_FILENAMES" && glxinfo -B && xlogo -geometry 120x120+10+10`, Width: 320, Height: 240, Timeout: 20}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	visible := false
	for time.Now().Before(deadline) {
		if status := m.Status(); status.State == "exited" {
			t.Fatalf("GUI exited early: %+v", status)
		}
		if data, e := m.Screenshot(); e == nil {
			img, e := png.Decode(bytes.NewReader(data))
			if e != nil {
				t.Fatal(e)
			}
			for y := 0; y < 240 && !visible; y++ {
				for x := 0; x < 320; x++ {
					red, green, blue, _ := img.At(x, y).RGBA()
					if red+green+blue > 0 {
						visible = true
						break
					}
				}
			}
			if visible {
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !visible {
		t.Fatalf("no app pixels appeared: %+v", m.Status())
	}
	status := m.Status()
	if !strings.Contains(strings.ToLower(status.Stdout), "llvmpipe") {
		t.Fatalf("expected actual software renderer, got: %+v", status)
	}
	if !strings.Contains(status.Stderr, "Private GUI renderer: Mesa llvmpipe;") {
		t.Fatalf("missing Mesa selection diagnostic: %+v", status)
	}
	if err = m.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Screenshot(); err == nil {
		t.Fatal("snapshot accessible after shutdown")
	}
}
