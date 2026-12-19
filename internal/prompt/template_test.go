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
