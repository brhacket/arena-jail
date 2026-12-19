package main

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecrets(t *testing.T) {
	a, err := secret(32)
	if err != nil {
		t.Fatal(err)
	}
	b, err := secret(32)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := hex.DecodeString(a)
	if err != nil || len(decoded) != 32 || a == b {
		t.Fatal("invalid session secrets")
	}
}
func TestClipboard(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "clipboard")
	script := "#!/bin/sh\ncat > '" + output + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "wl-copy"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	if got := copyClipboard(context.Background(), "test prompt"); got != "wl-copy" {
		t.Fatal(got)
	}
	b, err := os.ReadFile(output)
	if err != nil || strings.TrimSpace(string(b)) != "test prompt" {
		t.Fatalf("%q %v", b, err)
	}
}

func TestPublicURL(t *testing.T) {
	for _, raw := range []string{"https://machine.example.ts.net", "https://machine.example.ts.net/", "https://example.com:8443"} {
		if err := validatePublicURL(raw, "none"); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	for _, raw := range []string{"http://example.com", "https://example.com/exec", "https://user:pass@example.com", "https://example.com?token=secret", "https://example.com#x", "https://example.com'$(id)", "https://"} {
		if err := validatePublicURL(raw, "none"); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	if validatePublicURL("https://example.com", "cloudflared") == nil {
		t.Fatal("conflicting tunnel mode accepted")
	}
}
