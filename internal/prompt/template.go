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

// GUIInstructions carries no extra secret: all routes use the session bearer.
func GUIInstructions(url string) string {
	return fmt.Sprintf(`ISOLATED GRAPHICAL APPS (screenshots only; not my actual desktop)
Use the SAME Authorization header for every request below.
POST %s/gui/start with JSON such as:
{"cmd":"godot --editor --path /workspace --rendering-method gl_compatibility --display-driver x11","width":1280,"height":720,"timeout":300}
Use the installed app's actual executable name or a portable binary inside
/workspace. Godot must be installed separately; host Flatpak/home apps are not
exposed. GUI app shells start at /workspace. X11 DISPLAY and software rendering
are configured automatically. No host display, mouse or keyboard is accessible.
Start returns HTTP 202. GET /gui/status for stdout/stderr and exit status.
GET /gui/screenshot to download a PNG and open it with your image-viewing tool.
HTTP 409 from screenshot means no frame yet (or job ended); check status, wait
one second, then retry. The virtual screen refreshes about once per second;
initial frames may be blank while the app loads. POST /gui/stop to end the job.
One GUI job at a time; maximum 1800 seconds. Start a new job after exit/stop.
GUI processes are separate from /exec: its DISPLAY is not accessible there.
Use app scripts/CLI flags to automate actions; there are NO input-control APIs.
GUI networking is always disabled, even if ordinary command networking is on.
Screenshots may contain project secrets; keep them out of commits and logs.`, strings.TrimRight(url, "/"))
}

func FileInstructions(url string, maxSize, maxChunk int64) string {
	return fmt.Sprintf(`BINARY FILE TRANSFER
Files are scoped to the same /workspace directory. Prefer the stdlib-only
arena-transfer client (ARENA_URL and ARENA_TOKEN environment/hidden prompt)
for large files instead of base64 or /exec output.
API origin: %s (same bearer for every request)
POST /files/upload/init: {path,size,sha256,overwrite} -> upload_id.
PUT /files/upload/ID?offset=N: raw bytes + X-Chunk-Sha256 (hex SHA-256).
GET /files/upload/ID: received_bytes (resume from the server's offset).
POST /files/upload/ID/complete: verify and atomically publish.
DELETE /files/upload/ID: abort and remove staging.
GET /files/download?path=...&offset=...&length=...: raw bytes;
X-Total-Size and X-File-Sha256 describe the whole file.
GET /files/list?path=...: names, sizes, modification times.
Maximum file size: %d bytes; maximum upload chunk: %d bytes.
Use explicit overwrite=true only with permission to replace a file.
Never include the bearer token in URLs, transfer state, commits or logs.`, strings.TrimRight(url, "/"), maxSize, maxChunk)
}
