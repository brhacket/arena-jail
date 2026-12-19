package tunnel

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestURLParsing(t *testing.T) {
	line := "INF Visit https://my-123-tunnel.trycloudflare.com now"
	if got := cloudURL.FindString(line); got != "https://my-123-tunnel.trycloudflare.com" {
		t.Fatal(got)
	}
	if got := boreAddress.FindStringSubmatch("listening at bore.pub:12345"); len(got) != 2 || got[1] != "12345" {
		t.Fatal(got)
	}
}
func TestManagedProcess(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cloudflared")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho 'https://test-session.trycloudflare.com' >&2\nexec sleep 60\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tun, err := Start(ctx, "cloudflared", 2222)
	if err != nil {
		t.Fatal(err)
	}
	if tun.URL != "https://test-session.trycloudflare.com" {
		t.Fatal(tun.URL)
	}
	tun.Close()
	tun.Close()
	select {
	case <-tun.Done():
	default:
		t.Fatal("process still alive")
	}
}
