package sandbox

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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

// Exercise the exact environment preamble used by Xvfb/app, with mixed-vendor
// fixture manifests and deliberately NVIDIA-preferring inherited variables.
func TestGUIMesaOverridesVendorDiscovery(t *testing.T) {
	for _, mesaPresent := range []bool{true, false} {
		t.Run(fmt.Sprint(mesaPresent), func(t *testing.T) {
			dir := t.TempDir()
			vendors := filepath.Join(dir, "vendors")
			if err := os.Mkdir(vendors, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(vendors, "10_nvidia.json"), []byte(`{"ICD":{"library_path":"libEGL_nvidia.so.0"}}`), 0600); err != nil {
				t.Fatal(err)
			}
			if mesaPresent {
				if err := os.WriteFile(filepath.Join(vendors, "50_mesa.json"), []byte(`{"ICD":{"library_path":"libEGL_mesa.so.0"}}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			preamble := strings.Split(guiScript, "export GDK_BACKEND")[0]
			preamble = strings.ReplaceAll(preamble, "/usr/share/glvnd/egl_vendor.d", vendors)
			preamble = strings.ReplaceAll(preamble, "/tmp/mesa-egl-only", filepath.Join(dir, "mesa-only"))
			preamble += `printf '%s\n' "$__EGL_VENDOR_LIBRARY_FILENAMES" "$__EGL_VENDOR_LIBRARY_DIRS" "$__GLX_VENDOR_LIBRARY_NAME" "$LIBGL_ALWAYS_SOFTWARE" "$GALLIUM_DRIVER" "$MESA_LOADER_DRIVER_OVERRIDE" "$__NV_PRIME_RENDER_OFFLOAD" "$DRI_PRIME"`
			cmd := exec.Command("/bin/sh", "-c", preamble)
			cmd.Env = []string{"PATH=/usr/bin:/bin", "__EGL_VENDOR_LIBRARY_FILENAMES=" + filepath.Join(vendors, "10_nvidia.json"), "__GLX_VENDOR_LIBRARY_NAME=nvidia", "DRI_PRIME=1", "__NV_PRIME_RENDER_OFFLOAD=1"}
			out, err := cmd.CombinedOutput()
			if !mesaPresent {
				if err == nil || !strings.Contains(string(out), "Mesa EGL manifest missing") {
					t.Fatalf("missing Mesa must fail safely: %s %v", out, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("%s %v", out, err)
			}
			if strings.Contains(string(out), "nvidia") {
				t.Fatalf("NVIDIA vendor was not overridden: %s", out)
			}
			for _, want := range []string{filepath.Join(vendors, "50_mesa.json"), "mesa\n1\nllvmpipe\nswrast\n0\n0\n"} {
				if !strings.Contains(string(out), want) {
					t.Fatalf("missing %s in %s", want, out)
				}
			}
			if entries, err := os.ReadDir(filepath.Join(dir, "mesa-only")); err != nil || len(entries) != 0 {
				t.Fatal("fallback vendor directory must be empty")
			}
		})
	}
}
