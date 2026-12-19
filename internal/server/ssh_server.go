package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/brhacket/arena-jail/internal/sandbox"
	"golang.org/x/crypto/ssh"
)

type SSHServer struct {
	runner      *sandbox.Runner
	config      *ssh.ServerConfig
	Fingerprint string
}

func NewSSHServer(r *sandbox.Runner, user, password string) (*SSHServer, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		return nil, err
	}
	cfg := &ssh.ServerConfig{MaxAuthTries: 3, PasswordCallback: func(meta ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
		a := subtle.ConstantTimeCompare([]byte(meta.User()), []byte(user))
		b := subtle.ConstantTimeCompare(pass, []byte(password))
		if a&b != 1 {
			return nil, fmt.Errorf("authentication failed")
		}
		return nil, nil
	}}
	cfg.AddHostKey(signer)
	return &SSHServer{r, cfg, ssh.FingerprintSHA256(signer.PublicKey())}, nil
}

// Serve closes all accepted connections and waits for session cleanup on shutdown.
func (s *SSHServer) Serve(ctx context.Context, ln net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	var mu sync.Mutex
	conns := map[net.Conn]bool{}
	var wg sync.WaitGroup
	stop := context.AfterFunc(ctx, func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for c := range conns {
			_ = c.Close()
		}
	})
	defer stop()
	defer func() {
		cancel()
		_ = ln.Close()
		mu.Lock()
		for c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
		wg.Wait()
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		mu.Lock()
		if ctx.Err() != nil {
			mu.Unlock()
			_ = c.Close()
			continue
		}
		conns[c] = true
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { _ = c.Close(); mu.Lock(); delete(conns, c); mu.Unlock() }()
			s.connection(ctx, c)
		}()
	}
}

func (s *SSHServer) connection(ctx context.Context, c net.Conn) {
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	conn, chans, requests, err := ssh.NewServerConn(c, s.config)
	if err != nil {
		return
	}
	defer conn.Close()
	_ = c.SetDeadline(time.Time{})
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go ssh.DiscardRequests(requests)
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, 4)
	for incoming := range chans {
		if incoming.ChannelType() != "session" {
			_ = incoming.Reject(ssh.UnknownChannelType, "only sessions supported")
			continue
		}
		select {
		case slots <- struct{}{}:
		default:
			_ = incoming.Reject(ssh.ResourceShortage, "too many sessions")
			continue
		}
		ch, reqs, err := incoming.Accept()
		if err != nil {
			<-slots
			continue
		}
		wg.Add(1)
		go func() { defer wg.Done(); defer func() { <-slots }(); s.session(ctx, ch, reqs) }()
	}
	cancel()
}

func (s *SSHServer) session(parent context.Context, ch ssh.Channel, reqs <-chan *ssh.Request) {
	var runWG sync.WaitGroup
	ctx, cancel := context.WithTimeout(parent, MaxTimeout*time.Second)
	defer func() { cancel(); _ = ch.Close(); runWG.Wait() }()
	stop := context.AfterFunc(ctx, func() { _ = ch.Close() })
	defer stop()
	done := make(chan uint32, 1)
	started := false
	for {
		select {
		case code := <-done:
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
			return
		case <-ctx.Done():
			return
		case req, ok := <-reqs:
			if !ok {
				return
			}
			if started || (req.Type != "exec" && req.Type != "shell") {
				_ = req.Reply(false, nil)
				continue
			}
			command := ""
			shell := req.Type == "shell"
			if shell {
				if len(req.Payload) != 0 {
					_ = req.Reply(false, nil)
					continue
				}
			} else {
				var payload struct{ Command string }
				if ssh.Unmarshal(req.Payload, &payload) != nil || len(payload.Command) > 64<<10 {
					_ = req.Reply(false, nil)
					continue
				}
				command = payload.Command
			}
			started = true
			_ = req.Reply(true, nil)
			runWG.Add(1)
			go func() {
				defer runWG.Done()
				code, err := s.runner.RunIO(ctx, command, shell, ch, ch, ch.Stderr())
				if err != nil {
					_, _ = io.WriteString(ch.Stderr(), err.Error()+"\n")
				}
				done <- uint32(code)
			}()
		}
	}
}
