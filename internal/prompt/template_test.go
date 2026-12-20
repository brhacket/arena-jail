package prompt

import (
	"strings"
	"testing"
)

func TestGenerate(t *testing.T) {
	p := Generate("https://test.trycloudflare.com/", "abc123", "/workspace")
	for _, want := range []string{"https://test.trycloudflare.com/exec", "Authorization: Bearer abc123", "/workspace", `"cmd":"pwd && ls -la"`, "exit_code"} {
		if !strings.Contains(p, want) {
			t.Fatalf("missing %s", want)
		}
	}
	if strings.Contains(p, "com//exec") {
		t.Fatal("double slash")
	}
	if !strings.HasPrefix(Box(p), "+") {
		t.Fatal("missing border")
	}
}

func TestGUIInstructions(t *testing.T) {
	text := GUIInstructions("https://machine.example.ts.net/")
	for _, want := range []string{"https://machine.example.ts.net/gui/start", "/gui/status", "/gui/screenshot", "/gui/stop", "NO input-control APIs", "Godot must be installed separately"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %s", want)
		}
	}
}
