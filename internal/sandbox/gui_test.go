package sandbox

import (
	"context"
	"io"
	"strings"
	"testing"
)

func TestGUIArgsKeepHostDisplayPrivate(t *testing.T) {
	r := fallback(t)
	r.AllowNetwork = true
	args := r.guiArgs("printf 'app'", &guiOptions{t.TempDir(), 320, 240})
	joined := strings.Join(args, " ")
	for _, want := range []string{"--unshare-all", "--tmpfs /tmp", "--tmpfs /home", "--tmpfs /dev/shm", "/run/arena-gui", "Xvfb", "-nolisten tcp"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %s", want)
		}
	}
	if strings.Contains(joined, "--share-net") {
		t.Fatal("GUI must never share host abstract X sockets")
	}
	if args[len(args)-3] != "printf 'app'" {
		t.Fatalf("cmd not passed positionally: %v", args[len(args)-4:])
	}
}
func TestGUINoUnsafeFallback(t *testing.T) {
	r := fallback(t)
	if code, err := r.RunGUI(context.Background(), "x", 320, 240, t.TempDir(), io.Discard, io.Discard); err == nil || code != 126 {
		t.Fatal("unsafe GUI allowed")
	}
}
