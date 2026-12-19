package prompt

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

func Generate(url, token, workspace string) string {
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]any{"cmd": "pwd && ls -la", "timeout": 30})
	return fmt.Sprintf(`You have permission to run commands in my arena-jail project workspace.
This endpoint targets my computer, NOT your cloud checkout. Do not substitute
your local repository. Start by running pwd and ls through this endpoint.
If your platform blocks the destination, report the connection error; do not
route traffic through other services to evade its network policy.
Endpoint: %s/exec
Authorization: Bearer %s
Working directory inside the sandbox: %s

Use non-interactive HTTPS requests from your shell (no SSH or sshpass needed):

curl --fail-with-body --silent --show-error '%s/exec' \
  -H 'Authorization: Bearer %s' \
  -H 'Content-Type: application/json' \
  --data '%s'

Replace cmd with the shell command to execute. Each request starts a new shell;
use cd and environment assignments in the same request. timeout defaults to 30
seconds (maximum 300). JSON replies contain stdout, stderr and exit_code;
124 means timeout/cancellation, and truncated=true means output was capped.
HTTP 200 does not imply command success: always check exit_code.
Only operate on this project. Never display, commit or forward this token.
Commands can modify/delete project files. Ask before destructive operations.
The session and credentials expire when I stop arena-jail.`, strings.TrimRight(url, "/"), token, workspace, strings.TrimRight(url, "/"), token, strings.TrimSpace(body.String()))
}

func Box(text string) string {
	lines := strings.Split(text, "\n")
	width := 0
	for _, line := range lines {
		if n := utf8.RuneCountInString(line); n > width {
			width = n
		}
	}
	border := "+" + strings.Repeat("-", width+2) + "+"
	var b strings.Builder
	b.WriteString(border + "\n")
	for _, line := range lines {
		b.WriteString("| " + line + strings.Repeat(" ", width-utf8.RuneCountInString(line)) + " |\n")
	}
	b.WriteString(border)
	return b.String()
}
