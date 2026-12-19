package sandbox

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fallback(t *testing.T) *Runner {
	t.Helper()
	return &Runner{Dir: t.TempDir(), slots: make(chan struct{}, 4)}
}
func TestValidateDirectory(t *testing.T) {
	if _, err := New("/", true, false); err == nil {
		t.Fatal("accepted host root")
	}
	if _, err := New(filepath.Join(t.TempDir(), "missing"), true, false); err == nil {
		t.Fatal("accepted missing directory")
	}
}
func TestFallbackGuard(t *testing.T) {
	for _, cmd := range []string{"cat /etc/passwd", "cd ../outside", "cat ~/secret"} {
		if CheckFallback(cmd) == nil {
			t.Fatalf("accepted %s", cmd)
		}
	}
	if err := CheckFallback("printf hello > hello.txt"); err != nil {
		t.Fatal(err)
	}
}
func TestRunAndTimeout(t *testing.T) {
	r := fallback(t)
	var out, stderr bytes.Buffer
	code, err := r.RunIO(context.Background(), "printf hello; printf error >&2; exit 7", false, nil, &out, &stderr)
	if err != nil || code != 7 || out.String() != "hello" || stderr.String() != "error" {
		t.Fatalf("%d %v %q %q", code, err, out.String(), stderr.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	code, err = r.RunIO(ctx, "sleep 20 & wait", false, nil, &out, &stderr)
	if code != 124 || err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("timeout: %d %v", code, err)
	}
}
func TestBuilder(t *testing.T) {
	r := fallback(t)
	args := strings.Join(r.Args("pwd", false), " ")
	for _, want := range []string{"--unshare-all", "--die-with-parent", "--clearenv", "--tmpfs /home", "--bind " + r.Dir + " /workspace", "--chdir /workspace"} {
		if !strings.Contains(args, want) {
			t.Fatalf("missing %s: %s", want, args)
		}
	}
	if strings.Contains(args, "--share-net") {
		t.Fatal("network enabled")
	}
}

// Runs on Linux hosts with usable unprivileged user namespaces; CI also has a
// separate required integration job with Bubblewrap installed.
func TestBubblewrapIntegration(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		if os.Getenv("ARENA_REQUIRE_BWRAP") == "1" {
			t.Fatal("bwrap not installed")
		}
		t.Skip("bwrap not installed")
	}
	r, err := New(t.TempDir(), false, false)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	code, err := r.RunIO(context.Background(), "true", false, nil, &out, &out)
	if code != 0 || err != nil {
		if os.Getenv("ARENA_REQUIRE_BWRAP") == "1" {
			t.Fatalf("bwrap unavailable: %v %s", err, out.String())
		}
		t.Skipf("user namespaces unavailable: %s", out.String())
	}
	secretDir := t.TempDir()
	secret := filepath.Join(secretDir, "host-secret")
	if err := os.WriteFile(secret, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(r.Dir, "escape")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	cmd := "test \"$(pwd)\" = /workspace && test ! -e '" + secret + "' && test ! -e escape && test ! -e /home/$(id -un)/.ssh && printf ok > result"
	code, err = r.RunIO(context.Background(), cmd, false, nil, &out, &out)
	if code != 0 || err != nil {
		t.Fatalf("isolation: %d %v %s", code, err, out.String())
	}
	b, err := os.ReadFile(filepath.Join(r.Dir, "result"))
	if err != nil || string(b) != "ok" {
		t.Fatalf("workspace write: %q %v", b, err)
	}
}
