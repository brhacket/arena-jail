package sandbox

import (
	"context"
	"errors"
	"io"
	"strconv"
)

type guiOptions struct {
	dir           string
	width, height int
}

// RunGUI creates a private X server INSIDE the same Bubblewrap instance as the
// app. No host display socket, session bus, GPU, input device or credential is
// mounted. The export directory carries only untrusted screenshot bytes out.
func (r *Runner) RunGUI(ctx context.Context, command string, width, height int, exportDir string, out, errOut io.Writer) (int, error) {
	if !r.Isolated() {
		return 126, errors.New("GUI requires Bubblewrap; no unsafe fallback")
	}
	if width < 320 || width > 1920 || height < 240 || height > 1080 {
		return 126, errors.New("invalid virtual display dimensions")
	}
	return r.runIO(ctx, command, false, nil, out, errOut, &guiOptions{exportDir, width, height})
}

func (r *Runner) guiArgs(command string, g *guiOptions) []string {
	args := r.Args("", false)
	// A GUI X server must never publish an abstract Unix socket into the host
	// network namespace, even if ordinary /exec networking was opted in.
	filtered := make([]string, 0, len(args))
	for _, a := range args {
		if a != "--share-net" {
			filtered = append(filtered, a)
		}
	}
	args = filtered
	for i, a := range args {
		if a == "--" {
			args = append(args[:i], append([]string{"--dir", "/run", "--bind", g.dir, "/run/arena-gui", "--tmpfs", "/dev/shm"}, args[i:]...)...)
			break
		}
	}
	args[len(args)-1] = guiScript
	// Untrusted application command is a positional shell argument, never
	// concatenated into the trusted supervisor source.
	return append(args, "arena-gui", command, strconv.Itoa(g.width), strconv.Itoa(g.height))
}

const guiScript = `set -eu
export DISPLAY=:77
# Software rendering alone does NOT constrain GLVND vendor discovery. On
# mixed NVIDIA/Mesa hosts Xvfb can otherwise dlopen NVIDIA EGL and crash before
# the app starts. Pin both the server and its child app to the system Mesa ICD.
mesa_egl=
for candidate in /usr/share/glvnd/egl_vendor.d/*mesa*.json; do
 if test -r "$candidate"; then mesa_egl=$candidate; break; fi
done
test -n "$mesa_egl" || { echo 'Mesa EGL manifest missing: install mesa-libEGL (Fedora) or libegl-mesa0 (Debian/Ubuntu), then rerun jail-arena --gui.' >&2; exit 126; }
export __EGL_VENDOR_LIBRARY_FILENAMES="$mesa_egl"
export __EGL_VENDOR_LIBRARY_DIRS=/tmp/mesa-egl-only
mkdir -m 700 "$__EGL_VENDOR_LIBRARY_DIRS"
export __GLX_VENDOR_LIBRARY_NAME=mesa
export LIBGL_ALWAYS_SOFTWARE=1 GALLIUM_DRIVER=llvmpipe MESA_LOADER_DRIVER_OVERRIDE=swrast
export __NV_PRIME_RENDER_OFFLOAD=0 DRI_PRIME=0
printf 'Private GUI renderer: Mesa llvmpipe; EGL manifest: %s\n' "$mesa_egl" >&2
export GDK_BACKEND=x11 QT_QPA_PLATFORM=xcb SDL_VIDEODRIVER=x11
export XDG_RUNTIME_DIR=/tmp/runtime
mkdir -m 700 "$XDG_RUNTIME_DIR"
app=
xpid=
trap 'test -z "$app" || kill "$app" 2>/dev/null || :; test -z "$xpid" || kill "$xpid" 2>/dev/null || :' EXIT
# -ac applies only to this namespace-private server; no host socket is bound.
Xvfb "$DISPLAY" -screen 0 "${2}x${3}x24" -nolisten tcp -ac -noreset &
xpid=$!
capture() {
 import -quiet -limit memory 64MiB -limit map 128MiB -display "$DISPLAY" -window root -depth 8 PNG:/run/arena-gui/frame.tmp &&
 mv -f /run/arena-gui/frame.tmp /run/arena-gui/frame.png
}
n=0
until capture 2>/dev/null; do
 kill -0 "$xpid" 2>/dev/null || { echo 'Private X server failed' >&2; exit 126; }
 n=$((n+1)); test "$n" -lt 100 || { echo 'Private X display did not initialize' >&2; exit 126; }
 sleep 0.1
done
/bin/sh -c "$1" &
app=$!
while kill -0 "$app" 2>/dev/null; do
 kill -0 "$xpid" 2>/dev/null || { echo 'Private X server exited' >&2; exit 126; }
 capture || { echo 'Screenshot capture failed' >&2; exit 126; }
 sleep 1
done
wait "$app"
`
