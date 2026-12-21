// arena-jail serves an explicitly selected workspace. Linux only.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/brhacket/arena-jail/internal/prompt"
	"github.com/brhacket/arena-jail/internal/sandbox"
	"github.com/brhacket/arena-jail/internal/server"
	"github.com/brhacket/arena-jail/internal/tunnel"
)

func secret(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "arena-jail:", err)
		os.Exit(1)
	}
}

func run() error {
	dir := flag.String("dir", ".", "project directory mounted at /workspace")
	port := flag.Int("port", 2222, "local HTTP port (0 selects a free port)")
	sshPort := flag.Int("ssh-port", 2223, "local SSH port (0 disables SSH)")
	host := flag.String("listen", "127.0.0.1", "local bind address; use 0.0.0.0 only on trusted networks")
	publicURL := flag.String("public-url", "", "HTTPS origin supplied by an external tunnel; requires --tunnel none")
	mode := flag.String("tunnel", "cloudflared", "cloudflared, bore (unencrypted), or none")
	unsafe := flag.Bool("unsafe-no-sandbox", false, "allow NO filesystem/process isolation if bwrap is absent")
	network := flag.Bool("allow-network", false, "allow sandbox commands to access the host network (including localhost)")
	insecure := flag.Bool("allow-insecure-tunnel", false, "allow plaintext bore tunnel (exposes credentials and commands)")
	guiEnabled := flag.Bool("gui", false, "enable isolated Xvfb apps and screenshot API (no host desktop access)")
	maxUpload := flag.Int64("max-upload-size", server.DefaultMaxUploadSize, "maximum transferred file size in bytes")
	maxChunk := flag.Int64("max-chunk-size", server.DefaultMaxChunkSize, "upload chunk limit in bytes (at most 4 MiB)")
	uploadTTL := flag.Duration("upload-ttl", server.DefaultUploadTTL, "idle upload lifetime")
	maxUploads := flag.Int("max-open-uploads", 8, "maximum simultaneous open uploads per session token")
	noClipboard := flag.Bool("no-clipboard", false, "do not copy the agent prompt to the clipboard")
	flag.Parse()
	if runtime.GOOS != "linux" {
		return errors.New("Linux is required")
	}
	if flag.NArg() != 0 {
		return errors.New("unexpected positional arguments; use --help")
	}
	if *port < 0 || *port > 65535 || *sshPort < 0 || *sshPort > 65535 {
		return errors.New("ports must be between 0 and 65535")
	}
	if *mode != "cloudflared" && *mode != "bore" && *mode != "none" {
		return errors.New("--tunnel must be cloudflared, bore or none")
	}
	if *mode == "bore" && !*insecure {
		return errors.New("bore provides TCP, not HTTPS: use cloudflared, or explicitly accept plaintext with --allow-insecure-tunnel")
	}
	if err := validatePublicURL(*publicURL, *mode); err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	r, err := sandbox.New(*dir, *unsafe, *network)
	if err != nil {
		return err
	}
	if *guiEnabled && !r.Isolated() {
		return errors.New("--gui requires working Bubblewrap; unsafe fallback is forbidden")
	}
	if !r.Isolated() {
		fmt.Fprintln(os.Stderr, "\n!!! SECURITY WARNING: BUBBLEWRAP MISSING — NO SANDBOX !!!\nCommands run with YOUR full host permissions. Path checks are bypassable.\nOnly connect a fully trusted agent; NEVER treat this mode as confinement.")
	}
	if *network {
		fmt.Fprintln(os.Stderr, "WARNING: sandbox network enabled, including host services and internet.")
	}
	// Fail closed when bubblewrap exists but user namespaces are unavailable.
	if r.Isolated() {
		check, stop := context.WithTimeout(ctx, 5*time.Second)
		var output strings.Builder
		preflight := "true"
		if *guiEnabled {
			preflight = "command -v Xvfb >/dev/null && command -v import >/dev/null && set -- /usr/share/glvnd/egl_vendor.d/*mesa*.json && test -r \"$1\""
		}
		code, e := r.RunIO(check, preflight, false, nil, &output, &output)
		stop()
		if e != nil || code != 0 {
			return fmt.Errorf("bubblewrap preflight failed (exit %d): %v %s; check distro namespace policy; for GUI install Xvfb, ImageMagick and Mesa EGL (jail-arena --gui)", code, e, output.String())
		}
	}
	user, err := secret(8)
	if err != nil {
		return err
	}
	user = "arena-" + user
	password, err := secret(32)
	if err != nil {
		return err
	}
	token, err := secret(32)
	if err != nil {
		return err
	}
	httpLn, err := net.Listen("tcp", net.JoinHostPort(*host, strconv.Itoa(*port)))
	if err != nil {
		return fmt.Errorf("HTTP listen: %w", err)
	}
	defer httpLn.Close()
	actualPort := httpLn.Addr().(*net.TCPAddr).Port
	var guiManager *server.GUIManager
	if *guiEnabled {
		guiManager, err = server.NewGUIManager(ctx, r)
		if err != nil {
			return err
		}
		defer guiManager.Close()
	}
	fileConfig := server.DefaultFileConfig()
	fileConfig.MaxUploadSize = *maxUpload
	fileConfig.MaxChunkSize = *maxChunk
	fileConfig.UploadTTL = *uploadTTL
	fileConfig.MaxOpenUploads = *maxUploads
	fileManager, err := server.NewFileManager(ctx, r.Dir, token, fileConfig)
	if err != nil {
		return err
	}
	defer fileManager.Close()
	httpServer := &http.Server{Handler: server.NewHTTPHandlerWithFiles(ctx, r, token, fileManager, guiManager), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 310 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	errs := make(chan error, 2)
	go func() {
		if e := httpServer.Serve(httpLn); e != nil && !errors.Is(e, http.ErrServerClosed) {
			errs <- e
		}
	}()
	defer func() {
		cancel()
		closeCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = httpServer.Shutdown(closeCtx)
		_ = httpServer.Close()
	}()
	sshAddress := "disabled"
	fingerprint := ""
	var sshDone chan struct{}
	if *sshPort != 0 {
		sshServer, e := server.NewSSHServer(r, user, password)
		if e != nil {
			return e
		}
		ln, e := net.Listen("tcp", net.JoinHostPort(*host, strconv.Itoa(*sshPort)))
		if e != nil {
			return fmt.Errorf("SSH listen: %w", e)
		}
		sshAddress = ln.Addr().String()
		fingerprint = sshServer.Fingerprint
		sshDone = make(chan struct{})
		go func() {
			defer close(sshDone)
			if e := sshServer.Serve(ctx, ln); e != nil {
				errs <- e
			}
		}()
		defer func() { cancel(); _ = ln.Close(); <-sshDone }()
	}
	clientHost := *host
	if clientHost == "0.0.0.0" || clientHost == "::" {
		clientHost = "127.0.0.1"
	}
	url := "http://" + net.JoinHostPort(clientHost, strconv.Itoa(actualPort))
	if *publicURL != "" {
		url = strings.TrimRight(*publicURL, "/")
	}
	var tunnelDone <-chan struct{}
	if *mode != "none" {
		fmt.Fprintf(os.Stderr, "Starting %s tunnel…\n", *mode)
		t, e := tunnel.Start(ctx, *mode, actualPort)
		if e != nil {
			return e
		}
		defer t.Close()
		url = t.URL
		tunnelDone = t.Done()
	}
	workspace := "/workspace"
	isolation := "Bubblewrap (network disabled)"
	if *network {
		isolation = "Bubblewrap (HOST NETWORK ENABLED)"
	}
	if !r.Isolated() {
		workspace = r.Dir
		isolation = "UNSAFE — NO ISOLATION"
	}
	fmt.Printf("\nARENA JAIL — session ready\n\n  URL:        %s\n  Directory:  %s\n  Isolation:  %s\n  SSH:        %s (not exposed by HTTP tunnel)\n", url, r.Dir, isolation, sshAddress)
	if *sshPort != 0 {
		fmt.Printf("  Username:   %s\n  Password:   %s\n  Host key:   %s\n", user, password, fingerprint)
	}
	fmt.Printf("  Bearer:     %s\n\n", token)
	if *mode == "none" && *publicURL == "" {
		fmt.Println("Local-only URL: remote agents need their own secure HTTPS tunnel.")
	}
	if *mode == "bore" {
		fmt.Println("WARNING: PLAINTEXT TCP tunnel — not HTTPS. Do not use on untrusted networks.")
	}
	text := prompt.Generate(url, token, workspace) + "\n\n" + prompt.FileInstructions(url, *maxUpload, *maxChunk)
	if *guiEnabled {
		fmt.Println("GUI: isolated virtual display enabled; screenshots only, NO host desktop/input access.")
		text += "\n\n" + prompt.GUIInstructions(url)
	}
	if !r.Isolated() {
		text = "WARNING: THIS SESSION HAS NO ISOLATION. Commands have full host access.\n" + text
	}
	fmt.Println(prompt.Box(text))
	if !*noClipboard {
		if name := copyClipboard(ctx, text); name != "" {
			fmt.Printf("\nAgent prompt copied using %s. Clipboard contains a secret; clear it after use.\n", name)
		}
	}
	fmt.Println("\nPress Ctrl+C to revoke credentials and stop all services.")
	select {
	case <-ctx.Done():
		fmt.Println("\nShutting down…")
		return nil
	case err := <-errs:
		return err
	case <-tunnelDone:
		return errors.New("tunnel exited; session closed")
	}
}

func copyClipboard(parent context.Context, text string) string {
	for _, candidate := range []struct {
		name string
		args []string
	}{{"wl-copy", nil}, {"xclip", []string{"-selection", "clipboard"}}, {"xsel", []string{"--clipboard", "--input"}}} {
		path, err := exec.LookPath(candidate.name)
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(parent, 2*time.Second)
		cmd := exec.CommandContext(ctx, path, candidate.args...)
		cmd.Stdin = strings.NewReader(text)
		err = cmd.Run()
		cancel()
		if err == nil {
			return candidate.name
		}
	}
	return ""
}

// Only an HTTPS origin is accepted; credentials and shell syntax must never
// become part of the generated curl example. This does not configure a tunnel.
func validatePublicURL(raw, mode string) error {
	if raw == "" {
		return nil
	}
	if mode != "none" {
		return errors.New("--public-url requires --tunnel none")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("--public-url must be an HTTPS origin without credentials, query, fragment or path")
	}
	for _, c := range raw {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-.:/[]", c) {
			return errors.New("invalid character in --public-url")
		}
	}
	return nil
}
