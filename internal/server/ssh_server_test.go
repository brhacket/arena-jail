package server

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestSSHExecAuthAndShutdown(t *testing.T) {
	s, err := NewSSHServer(testRunner(t), "agent", "password")
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln) }()
	config := &ssh.ClientConfig{User: "agent", Auth: []ssh.AuthMethod{ssh.Password("wrong")}, HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: time.Second}
	if c, err := ssh.Dial("tcp", ln.Addr().String(), config); err == nil {
		c.Close()
		t.Fatal("accepted bad password")
	}
	config.Auth = []ssh.AuthMethod{ssh.Password("password")}
	client, err := ssh.Dial("tcp", ln.Addr().String(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	session.Stdout = &out
	session.Stderr = &stderr
	err = session.Run("printf hello; printf error >&2; exit 5")
	exit, ok := err.(*ssh.ExitError)
	if !ok || exit.ExitStatus() != 5 || out.String() != "hello" || stderr.String() != "error" {
		t.Fatalf("%v %q %q", err, out.String(), stderr.String())
	}
	session.Close()
	if _, _, err := client.SendRequest("tcpip-forward", true, nil); err != nil {
		t.Fatal(err)
	}
	session, err = client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err = session.Start("sleep 30"); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("SSH shutdown hung")
	}
}
