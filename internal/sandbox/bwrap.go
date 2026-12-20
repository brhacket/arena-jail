// Package sandbox contains the shared execution boundary for every transport.
// The unsafe fallback is NOT a sandbox; lexical checks cannot secure a shell.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type Runner struct {
	Dir          string
	Bwrap        string
	AllowNetwork bool
	slots        chan struct{}
}

func New(dir string, allowUnsafe, network bool) (*Runner, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("not a directory: %s", abs)
	}
	if abs == "/" {
		return nil, errors.New("refusing to expose the host root as workspace")
	}
	bwrap, err := exec.LookPath("bwrap")
	if err != nil && !allowUnsafe {
		return nil, errors.New("bwrap not found: install bubblewrap (recommended), or explicitly accept NO isolation with --unsafe-no-sandbox")
	}
	r := &Runner{Dir: abs, Bwrap: bwrap, AllowNetwork: network, slots: make(chan struct{}, 4)}
	return r, nil
}

func (r *Runner) Isolated() bool { return r.Bwrap != "" }

// Args leaves the host home, devices, sockets and environment out of the jail.
// /workspace is the only persistent writable mount; /tmp and /home are ephemeral.
func (r *Runner) Args(command string, shell bool) []string {
	args := []string{"--die-with-parent", "--new-session", "--unshare-all", "--cap-drop", "ALL"}
	if r.AllowNetwork {
		args = append(args, "--share-net")
	}
	for _, p := range []string{"/usr", "/bin", "/sbin", "/lib", "/lib64"} {
		if _, err := os.Stat(p); err == nil {
			args = append(args, "--ro-bind", p, p)
		}
	}
	args = append(args, "--dir", "/etc")
	for _, p := range []string{"/etc/resolv.conf", "/etc/ssl", "/etc/alternatives"} {
		if _, err := os.Stat(p); err == nil {
			args = append(args, "--ro-bind", p, p)
		}
	}
	args = append(args, "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp", "--tmpfs", "/home", "--dir", "/home/agent", "--bind", r.Dir, "/workspace", "--chdir", "/workspace", "--clearenv", "--setenv", "PATH", "/usr/local/bin:/usr/bin:/bin", "--setenv", "HOME", "/home/agent", "--setenv", "TMPDIR", "/tmp", "--setenv", "LANG", "C.UTF-8", "--", "/bin/sh")
	if !shell {
		args = append(args, "-c", command)
	}
	return args
}

// CheckFallback is a best-effort guard against accidental traversal only.
// Encodings, interpreters, symlinks and shell expansion can bypass it.
func CheckFallback(command string) error {
	for _, word := range strings.FieldsFunc(command, func(r rune) bool { return strings.ContainsRune(" \t\n;|&<>\"'()=", r) }) {
		if strings.Contains(word, "..") || strings.HasPrefix(word, "/") || strings.HasPrefix(word, "~") {
			return errors.New("unsafe fallback: absolute paths, home expansion and traversal are rejected")
		}
	}
	return nil
}

func (r *Runner) RunIO(ctx context.Context, command string, shell bool, in io.Reader, out, errOut io.Writer) (int, error) {
	return r.runIO(ctx, command, shell, in, out, errOut, nil)
}

func (r *Runner) runIO(ctx context.Context, command string, shell bool, in io.Reader, out, errOut io.Writer, gui *guiOptions) (int, error) {
	if err := ctx.Err(); err != nil {
		return 124, err
	}
	select {
	case r.slots <- struct{}{}:
		defer func() { <-r.slots }()
	case <-ctx.Done():
		return 124, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return 124, err
	}
	if !r.Isolated() {
		if err := CheckFallback(command); err != nil {
			return 126, err
		}
		if shell {
			return 126, errors.New("interactive shells require bubblewrap")
		}
	}
	var cmd *exec.Cmd
	if r.Isolated() {
		args := r.Args(command, shell)
		if gui != nil {
			args = r.guiArgs(command, gui)
		}
		cmd = exec.CommandContext(ctx, r.Bwrap, args...)
	} else {
		cmd = exec.CommandContext(ctx, "/bin/sh", "-c", command)
	}
	cmd.Dir = r.Dir
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/tmp", "TMPDIR=/tmp", "LANG=C.UTF-8"}
	cmd.Stdin = in
	cmd.Stdout = out
	cmd.Stderr = errOut
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return 124, ctx.Err()
		}
		return 126, err
	}
	err := cmd.Wait()
	// Also kill background children after a successful shell exit.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if ctx.Err() != nil {
		return 124, ctx.Err()
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code := exit.ExitCode()
			if code < 0 {
				code = 128
				if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
					code += int(status.Signal())
				}
			}
			return code, nil
		}
		return 126, err
	}
	return 0, nil
}
