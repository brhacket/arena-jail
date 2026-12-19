// Package tunnel manages public tunnel subprocesses, never a shell command.
package tunnel

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"sync"
	"syscall"
	"time"
)

var cloudURL = regexp.MustCompile(`https://[a-zA-Z0-9-]+\.trycloudflare\.com`)
var boreAddress = regexp.MustCompile(`(?:bore\.pub|bore\.digital):([0-9]+)`)

type Tunnel struct {
	URL  string
	cmd  *exec.Cmd
	done chan struct{}
	once sync.Once
	err  error
}

func Start(ctx context.Context, kind string, port int) (*Tunnel, error) {
	var cmd *exec.Cmd
	switch kind {
	case "cloudflared":
		cmd = exec.CommandContext(ctx, "cloudflared", "tunnel", "--url", fmt.Sprintf("http://127.0.0.1:%d", port), "--no-autoupdate")
	case "bore":
		cmd = exec.CommandContext(ctx, "bore", "local", strconv.Itoa(port), "--to", "bore.pub")
	default:
		return nil, fmt.Errorf("unknown tunnel %q", kind)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); return err }
	cmd.WaitDelay = time.Second
	// Combine logs through one pipe; tunnel logs are not printed with secrets.
	reader, writer := io.Pipe()
	cmd.Stdout = writer
	cmd.Stderr = writer
	if err := cmd.Start(); err != nil {
		_ = reader.Close()
		_ = writer.Close()
		return nil, err
	}
	t := &Tunnel{cmd: cmd, done: make(chan struct{})}
	go func() { t.err = cmd.Wait(); _ = writer.Close(); close(t.done) }()
	urls := make(chan string, 1)
	go func() {
		defer reader.Close()
		scan := bufio.NewScanner(reader)
		scan.Buffer(make([]byte, 4096), 1<<20)
		for scan.Scan() {
			line := scan.Text()
			url := ""
			if kind == "cloudflared" {
				url = cloudURL.FindString(line)
			} else if match := boreAddress.FindStringSubmatch(line); len(match) > 1 {
				url = "http://bore.pub:" + match[1]
			}
			if url != "" {
				select {
				case urls <- url:
				default:
				}
			}
		}
	}()
	timer := time.NewTimer(45 * time.Second)
	defer timer.Stop()
	select {
	case t.URL = <-urls:
		return t, nil
	case <-t.done:
		return nil, fmt.Errorf("%s exited before opening tunnel: %v", kind, t.err)
	case <-ctx.Done():
		t.Close()
		return nil, ctx.Err()
	case <-timer.C:
		t.Close()
		return nil, errors.New("timed out waiting for tunnel URL")
	}
}
func (t *Tunnel) Done() <-chan struct{} { return t.done }
func (t *Tunnel) Close() {
	t.once.Do(func() {
		select {
		case <-t.done:
			return
		default:
		}
		_ = syscall.Kill(-t.cmd.Process.Pid, syscall.SIGKILL)
		<-t.done
	})
}
