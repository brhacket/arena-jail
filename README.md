# arena-jail

A Linux CLI that gives an AI agent authenticated, session-scoped shell access to
one local project through a public HTTPS tunnel. Written in Go; MIT licensed.
The project is mounted at `/workspace` inside **Bubblewrap**. An HTTP API works
with `curl` or Python even when an agent cannot use raw SSH. An independent,
embedded SSH server supports non-PTY `exec` and `shell` sessions.

> **Security boundary:** install Bubblewrap. A shell cannot be confined by `cd`
> or path filtering. Without `bwrap`, arena-jail refuses to start unless you
> explicitly pass `--unsafe-no-sandbox`; that mode has **full host access**.
> This is not a VM, a resource quota system, or a defense against kernel exploits.

## Install — one command

On Fedora, Ubuntu/Debian, or Arch Linux (x86_64 or ARM64):

```sh
curl -fsSL https://raw.githubusercontent.com/brhacket/arena-jail/main/scripts/install.sh | sh
```

Then run **one command** inside your project folder:

```sh
jail-arena
```

It uses the current folder and account, starts Bubblewrap plus HTTPS forwarding,
prints/copies the ready-to-paste agent prompt, and stops both on **Ctrl+C**.
No second terminal, manual URL replacement, or separate Funnel command is needed.
If you already have a logged-in Tailscale connection it uses public Funnel;
otherwise it uses Cloudflare. Tailscale can ask for sudo **only for forwarding**;
the jail always stays unprivileged. A first-time Tailscale policy/HTTPS approval
may still require your action. It never bypasses platform network restrictions.

Stop any old manually started jail/Funnel session before using this launcher.
Extra flags, connection checks and separate accounts below are **optional**.

The installer downloads **only published binaries**, not the GitHub repository.
No Git, Go compiler, or build tools are required. It:

1. Downloads the latest arena-jail release and verifies its SHA-256 checksum.
2. Installs missing Bubblewrap/system prerequisites through `dnf`, `apt-get`,
   or `pacman` (asks for sudo when needed).
3. Downloads the official cloudflared binary if missing, and verifies its
   SHA-256 digest against GitHub release metadata.
4. Installs `jail-arena`, `arena-jail`, `arena-connect`, and `arena-check-connection` in
   `/usr/local/bin`, ready to run (`jail-arena` automatic mode requires v0.3.0+).

**Availability:** this command requires a published GitHub release and the
installer script on `main`. Adding the code alone does not publish a release.
The release workflow builds Linux AMD64/ARM64 binaries and `SHA256SUMS` when a
maintainer pushes a version tag such as `v0.1.0`.

Run the command in an interactive terminal so sudo can ask for permission.
The script never changes SELinux/AppArmor policy or enables unsafe mode. Your
Linux installation must permit Bubblewrap user namespaces. Fedora is supported
via `dnf`; immutable Fedora variants may require manual dependency setup.
Running arena-jail itself does not require root.

Piping a script to a shell trusts the publisher. To inspect it first:

```sh
curl -fsSLo /tmp/arena-jail-install.sh \
  https://raw.githubusercontent.com/brhacket/arena-jail/main/scripts/install.sh
less /tmp/arena-jail-install.sh
sh /tmp/arena-jail-install.sh
```

Optional settings (applied to `sh`, not the `curl` process):

```sh
curl -fsSL https://raw.githubusercontent.com/brhacket/arena-jail/main/scripts/install.sh \
  | ARENA_VERSION=v0.1.0 INSTALL_DIR="$HOME/.local/bin" sh
```

A user-owned install directory avoids sudo for binary installation, but missing
system packages still require sudo. Add custom installation directories to PATH.
Checksums detect corruption; since they come from the same release publisher,
they are not an independent signature or protection against publisher compromise.
Existing cloudflared installations are reused, not updated.

### Build from source (developers only)

Requires Linux, Go **1.25+**, Git and Make. Install Bubblewrap with
`sudo dnf install bubblewrap`, `sudo apt install bubblewrap`, or
`sudo pacman -S bubblewrap`. Install cloudflared separately for public HTTPS.

```sh
git clone https://github.com/brhacket/arena-jail.git
cd arena-jail
make install                 # defaults to ~/.local/bin
export PATH="$HOME/.local/bin:$PATH"
arena-jail --dir /path/to/project
```

## File transfer (next version / unreleased)

Large files use raw binary HTTP, **not** base64 or shell stdout. The next release
installs the stdlib-only `arena-transfer` client alongside the other commands
(Python 3.8+; no pip dependencies). It is also `scripts/arena-transfer.py` in this
checkout. Start the jail normally; file routes share its listener, bind address,
HTTPS proxy and bearer authentication. Existing releases do not have these APIs.

Set the endpoint on the client machine. Supply the token with `ARENA_TOKEN` via
your secret-input mechanism, or leave it unset to get a hidden interactive prompt.
Never put it in command-line arguments or URLs. The following examples assume
`ARENA_URL` and the session token have been configured:

```sh
export ARENA_URL='https://YOUR-ENDPOINT'
arena-transfer put ./assets.zip /workspace/assets.zip
arena-transfer get /workspace/render.png ./render.png
arena-transfer status ./assets.zip
```

For the checked-out script, use `python3 scripts/arena-transfer.py` in place of
`arena-transfer`. Arguments before the subcommand can tune behavior:

```sh
arena-transfer --chunk-size 1048576 --retries 8 --timeout 60 put ./assets.zip assets.zip
arena-transfer --overwrite get assets.zip ./replacement.zip
```

Uploads are sequential (one request at a time), default to **1 MiB** chunks and
are limited to **4 MiB** per chunk. Smaller chunks help slow tunnels because the
HTTP server has a read deadline. Network resets, TLS failures, HTTP 5xx/408/429
are retried with exponential backoff (1, 2, 4, … seconds, capped at 60); TLS
verification is never disabled and redirects are refused. Other 4xx conflicts
are reported rather than blindly retried. Destinations must have an existing
parent directory. Replacing files requires explicit `--overwrite`.

The client writes `.arena-transfer-state.json` **beside the local file**, using
atomic mode-0600 checkpoints without the token. Rerun the same command after
Ctrl+C or killing the client: upload status comes from the server, so accepted
chunks whose reply was lost are not resent. Download partials have generated
`.NAME.arena-ID.part` names next to the destination; final files are published
only after checksum verification. SHA-256 is verified for local content, upload
chunks, the completed server file and the final download. `status [LOCAL]`
shows saved transfers and queries known upload IDs; without LOCAL it uses the
current directory's state file. Use **one client per local directory at a time**
to avoid concurrent writers replacing the shared checkpoint. Do not edit the
server's reserved staging directory or a source file during a transfer.

### File API

All endpoints use `Authorization: Bearer …`, with no cookie or query-token auth.
Paths may be project-relative, `/workspace/...`, or absolute host paths under
the selected project root. `..` components, reserved `.arena-uploads` paths,
outside absolute paths and escaping symlinks are rejected. In-root symlinks are
resolved; a dangling destination symlink is rejected. Go 1.25 `os.Root` also
confines actual opens/links/renames against path-check/use races.

| Endpoint | Body / response |
| --- | --- |
| `POST /files/upload/init` | JSON `{path,size,sha256,overwrite}` → `{upload_id}`; creates a private `.part` |
| `PUT /files/upload/{id}?offset=N` | Raw bytes with `X-Chunk-Sha256`; returns `{received_bytes}` |
| `GET /files/upload/{id}` | `{received_bytes}` for resume |
| `POST /files/upload/{id}/complete` | Verify size/hash and atomically publish; 409 keeps staging on mismatch/conflict |
| `DELETE /files/upload/{id}` | Abort and remove staging; HTTP 204 |
| `GET /files/download?path=...&offset=...&length=...` | Raw bytes, `X-Total-Size` and whole-file `X-File-Sha256` headers |
| `GET /files/list?path=...` | JSON entries: `name`, `size`, RFC3339 `mtime`, `directory` (up to 10,000 entries) |

Chunk replay is idempotent when overlapping bytes match; gaps or conflicting
bytes return 409 with the current `received_bytes`. Chunk hash mismatch returns
422; size limits return 413; the open-upload cap returns 429. Init optionally
accepts a 32-hex `Idempotency-Key` (the client uses it) so a lost init reply does
not leak another staging file. Successful complete retries are recognized for
this session with a bounded in-memory completion cache. If the session restarts,
the client can still recognize an already-published file by its checksum.

Download offset defaults to 0; omitted length streams the remaining file,
including the whole file if both are omitted. `length=0` fetches checksum/size
headers only. The client uses bounded ranges, not one giant tunnel request.
Whole-file digests are cached against device/inode/size/mtime/ctime to avoid
rehashing a 2 GiB file per range. Files must remain unchanged during download;
the final client checksum detects corruption or concurrent edits. Symlink,
FIFO/device and out-of-root accesses are not used to read host files.

### Limits and lifecycle

These flags work with both `arena-jail` and the `jail-arena` launcher:

| Flag | Default | Meaning |
| --- | --- | --- |
| `--max-upload-size` | `2147483648` | Max transferred file size, bytes (2 GiB) |
| `--max-chunk-size` | `4194304` | Upload request cap, bytes; configurable from 1 byte to 4 MiB |
| `--max-open-uploads` | `8` | Maximum open uploads per session token |
| `--upload-ttl` | `24h` | Idle upload expiration (Go duration syntax) |

`/exec` keeps its separate 64 KiB JSON limit. Staging data and private metadata
live **inside the workspace** at `.arena-uploads/`; they are not published to the
requested target until completion. Atomic publication requires the same
filesystem (no copy-and-delete fallback across submounts). No-overwrite uses an
atomic hard link; explicit overwrite uses atomic rename. Files are published
mode 0600; executable permissions can be set explicitly through `/exec` if needed.
Successful transfers leave no staging files, although the empty reserved
directory remains. Aborted transfers delete their part/metadata. Expired data
and orphaned generated staging files are cleaned at startup and periodically.

Resuming an active upload needs the **same running session/token**. Credentials
rotate on server restart: old-token IDs cannot be accessed with a new token;
their incomplete staging data expires by TTL. Confirmed progress refreshes TTL
(status queries do too). Staging is not a backup or a disk quota: several
uploads can consume more than one file limit, and callers with shell access can
modify workspace files directly. Do not run multiple servers against the same
workspace or manually change staging files/permissions while uploading.

Authorized init/chunk/complete/abort/download operations are audited to stderr
with quoted paths, byte counts and results, never the bearer. Add the following
to project ignores so temporary transfer data is not committed:

```gitignore
.arena-uploads/
.arena-transfer-state.json
.*.arena-*.part
```

### Release acceptance gate

Do **not tag** this feature until a maintainer has confirmed the 200 MiB transfer
and kill-at-50% resume through a **real HTTPS tunnel**, in addition to checksums,
outside-path refusal, empty staging after success, `make test` and green CI.
Local validation completed those functional checks with localhost HTTP (not a
public-tunnel substitute): 209,715,200 bytes; killed at 104,857,600 confirmed
bytes; server had accepted 105,906,176 bytes; resumed at 105,906,176 without
resending the first half; upload/download SHA-256 matched and staging was empty.
Real public-tunnel acceptance is still pending because the development sandbox
has a restricted outbound allowlist. No release has been tagged for this work.
CI attaches an **untagged Linux AMD64 preview archive** (`arena-jail-transfer-preview-linux-amd64`)
to the PR's workflow run so a maintainer can test through their actual tunnel
without a Go compiler. It includes the binary, launcher, transfer client, license
and README; extracting it preserves executable modes. This is a preview, not a
published release or a replacement for the required tunnel acceptance.

## Graphical apps and screenshots (v0.4.0+)

Use the same one-terminal launcher, with one opt-in flag:

```sh
jail-arena --gui
```

It installs missing **Xvfb, ImageMagick and software-rendering dependencies**
through your package manager (may ask for sudo). It then starts the normal jail
and HTTPS tunnel. The agent prompt includes the graphical API instructions.
Without `--gui`, these endpoints do not exist. The low-level binary also accepts
`arena-jail --gui` if you manage dependencies/tunneling yourself.

This is **not remote access to your actual desktop**. A private virtual X11
screen and the app run together **inside Bubblewrap**. No host X11/Wayland socket,
DBus session, real display credentials, input devices or GPU are mounted. This
mode provides screenshots only, with no mouse/keyboard endpoints. GUI networking
is always disabled, even when ordinary `/exec` networking was explicitly enabled.
`--unsafe-no-sandbox` cannot enable GUI without working Bubblewrap.

### NVIDIA/mixed-driver hosts

Use **v0.4.1 or newer**. Earlier builds could let Xvfb discover NVIDIA's EGL
vendor library despite `LIBGL_ALWAYS_SOFTWARE`, crashing before any frame existed.
The isolated job now pins `__EGL_VENDOR_LIBRARY_FILENAMES` to the system Mesa
manifest and `__GLX_VENDOR_LIBRARY_NAME=mesa`, with swrast/llvmpipe and PRIME
offload disabled. Both Xvfb and the app inherit this private software-rendering
environment. Your actual desktop/driver configuration is not changed.

`jail-arena --gui` also checks for Mesa EGL when Xvfb/ImageMagick are already
present, and installs the missing dependencies. Fedora needs `mesa-libEGL`,
`mesa-libGL` and `mesa-dri-drivers`; Debian/Ubuntu needs `libegl-mesa0`,
`libglx-mesa0` and the Mesa DRI drivers. Missing Mesa fails with an actionable
error instead of silently selecting another vendor. Do not uninstall NVIDIA
or disable host security features to work around a private-display crash.

If `/gui/screenshot` returns 409, inspect `/gui/status`: an **exited** job needs
the underlying error fixed and a new `/gui/start`, not endless screenshot
retries. After an update, stop and restart the jail so its supervisor uses the
new code. This fix is tested with a real Mesa llvmpipe renderer and simulated
NVIDIA-preferring configuration, not on every proprietary-driver version.

### Godot example

Install an X11-capable Godot executable using your distro, or place an extracted
portable Linux executable **inside the project** before starting the jail. The
launcher installs display tools, **not Godot itself**. Host Flatpak installations
and executables in your real home are deliberately not exposed. Godot 4 normally
needs OpenGL compatibility/software rendering rather than Vulkan in Xvfb.

The agent can start a persistent GUI job (use the actual executable name, e.g.
`godot`, `godot4` or `/workspace/tools/Godot`):

```sh
curl -sS "$ARENA_URL/gui/start" \
  -H "Authorization: Bearer $ARENA_TOKEN" \
  -H 'Content-Type: application/json' \
  --data '{"cmd":"godot --editor --path /workspace --rendering-method gl_compatibility --display-driver x11","width":1280,"height":720,"timeout":300}'
```

To run the project rather than the editor, omit `--editor`. Apps must be automated
with their own command flags/scripts; this release does not add remote input.
For engines that need interaction, prepare a test scene/script that performs
the desired actions automatically. A lightweight desktop/window manager is not
provided. Native Wayland-only apps and hardware/Vulkan-only rendering are not
supported by this Xvfb backend.

All GUI endpoints use **the same bearer authentication** as `/exec`:

| Endpoint | Result |
| --- | --- |
| `POST /gui/start` | JSON `cmd`, optional `width`, `height`, `timeout`; returns 202 |
| `GET /gui/status` | `idle`, `running` or `exited`, dimensions, bounded stdout/stderr and final `exit_code` |
| `GET /gui/screenshot` | `image/png` of the virtual display; 409 if not ready/no active job |
| `POST /gui/stop` | Cancel the app, X server and descendants; return status |

Download a screenshot on the **agent side**, then open it with the agent's
image-viewing tool:

```sh
curl --fail-with-body -sS "$ARENA_URL/gui/screenshot" \
  -H "Authorization: Bearer $ARENA_TOKEN" -o gui.png
```

Frames refresh about once per second and can initially be blank while the app
loads. Retry a 409 after checking `/gui/status`; an exited app cannot produce
new frames. One GUI job runs at a time; start another after stop/exit. Width is
320–1920, height 240–1080 (defaults 1280×720). Lifetime defaults to 300 seconds,
maximum 1800. GUI execution occupies one of the four shared execution slots.
A start response means accepted, not that the app has finished loading. App
failures/missing libraries appear in status logs. Stop and restart for a new
command. Each GUI job has a fresh display/home/tmp; project files persist.
Ordinary `/exec` shells cannot attach to this display—use `/gui/start` to launch
the app and its startup script together.

Screenshot bytes cross a private temporary export mount. The server refuses
symlinks, non-regular files, oversized exports and mismatched PNG dimensions.
Exports are removed after exit/stop/shutdown. Screenshots/logs may expose project
secrets: share only with the intended agent and do not commit them. As with
shell execution, there are no memory/disk/CPU quotas: graphical workloads can
exhaust host resources; use a VM/cgroups for hostile workloads.

For a separate Linux account, install display dependencies from your normal
administrator-enabled account first; a password-locked sandbox account should
not have package-manager sudo privileges.

## Tailscale and scripted connections (v0.2.0+)

Re-run the installer to update. The recommended command is simply:

```sh
jail-arena
```

`arena-jail` remains the low-level CLI, and `arena-connect` is a compatibility
name for the same launcher. Automatic mode (v0.3.0+) prefers a running, logged-in
Tailscale connection; otherwise it selects Cloudflare. Explicit selection is
optional:

```sh
jail-arena --mode funnel
jail-arena --mode cloudflared
jail-arena --dir /path/to/project
jail-arena --as-user existing-agent-user
```

Use `--mode tailscale` for private Serve, `--mode cloudflared` for Cloudflare,
or `--mode local` for a loopback-only test. Tailscale modes need v0.2.0+; v0.1.0
does not support `--public-url`. Release archives also include the scripts,
README and license. Standalone scripts are attached to each release.

Download just the launcher (not the repository) and run it from your terminal:

```sh
curl -fsSL https://raw.githubusercontent.com/brhacket/arena-jail/main/scripts/connect.sh \
  -o "$HOME/arena-connect.sh"

# Current account, Cloudflare (same default as arena-jail):
sh "$HOME/arena-connect.sh" --mode cloudflared --dir "$PWD"

# Local-only test; no exposure beyond loopback:
sh "$HOME/arena-connect.sh" --mode local --dir "$PWD"

# Private Tailscale Serve:
sh "$HOME/arena-connect.sh" --mode tailscale --dir "$PWD"

# Public Tailscale Funnel (explicit opt-in through this mode):
sh "$HOME/arena-connect.sh" --mode funnel --dir "$PWD"
```

Run **one mode at a time**, and press Ctrl+C before trying the next. SSH is
disabled in these launchers; the agent uses the authenticated HTTP API. Bore
remains available through the CLI's explicit insecure flags, not this launcher.

### Optional Tailscale setup

Already installed and logged in? Skip installation. Otherwise this explicit
option downloads and runs the **official Tailscale install script with sudo**,
enables `tailscaled`, and starts login if needed:

```sh
sh "$HOME/arena-connect.sh" --install-tailscale --mode tailscale --dir "$PWD"
```

This trusts Tailscale's installer and needs outbound access to their package
servers. It does not add devices to an agent's tailnet automatically. Serve must
be permitted by the local daemon, HTTPS certificate settings and tailnet policy;
Funnel also needs the applicable Funnel policy. Follow any Tailscale approval
links. On daemon permission denial, the launcher asks for sudo and retries only the
forwarding command; it never runs the jail as root or silently switches transport.
If you prefer not to use sudo per session, an administrator can explicitly
choose an operator (this grants **Tailscale management authority**, not just API
access):

```sh
sudo tailscale set --operator="$(id -un)"
```

The launcher never grants operator rights automatically. It refuses existing
Serve/Funnel **handlers**, but tolerates an orphaned AllowFunnel boolean for
this machine on port 443. It does not reset that pre-existing flag. Other
configuration is left untouched; use a dedicated node or manage it yourself; the script never calls `serve reset` or `funnel reset`.
Routes use foreground mode (no `--bg`); normal shutdown stops both the proxy and
the jail. SIGKILL/crashes may need manual inspection of `tailscale serve status`.
It intentionally leaves your Tailscale installation, login and daemon in place.

**Private Serve is only reachable if the agent runtime already has approved
private tailnet connectivity and ACL access. Funnel is public HTTPS, but an
agent's outbound allowlist may still block its `*.ts.net` hostname. Neither mode
bypasses platform restrictions.** Success on your computer does not establish
that Arena can connect. If all external destinations are blocked, you need a
platform-supported connector or a different agent runtime.

### Existing Funnel configuration or permission errors (manual setup)

The one-command launcher should handle normal setup, stale Funnel flags and
sudo prompting automatically. This manual flow is for troubleshooting only.
If unrelated Serve/Funnel handlers exist, the launcher refuses to overwrite them.
Inspect before changing anything:

```sh
tailscale serve status
tailscale funnel status
```

If there are unrelated handlers, stop and use a dedicated node or coordinate
with their owner. Do not blindly run a reset. For a node you control with no
unrelated handler, this two-terminal flow was verified by a user on Fedora:

**Terminal 1, as your regular user, in the project folder:**

```sh
arena-jail --dir . --tunnel none --ssh-port 0 \
  --public-url https://YOUR-MACHINE.YOUR-TAILNET.ts.net
```

Use the hostname shown by `tailscale funnel status`. `--public-url` automatically
puts it in the agent prompt. Keep this terminal open; do not add `&`.

**Terminal 2:**

```sh
sudo tailscale funnel --https=443 http://127.0.0.1:2222
```

Only the Tailscale forwarding command uses sudo, **not arena-jail**. This avoids
granting permanent operator privileges. Check the command's printed forwarding
URL; it must match `--public-url`. Stop if it reports a conflicting configuration.

**Terminal 3, unauthenticated check:**

```sh
arena-check-connection https://YOUR-MACHINE.YOUR-TAILNET.ts.net
```

Expected result is HTTP 401 (reachable, authentication required). Then run the
same check from the actual agent runtime, if its network policy permits it.
The user-reported test succeeded with Funnel from an agent runtime; this is not
a guarantee for every Arena session or network policy. After confirming access,
give only the intended agent the generated prompt and start with `pwd && ls -la`.
The target is your local `/workspace`, not the agent's cloud checkout.

Treat the prompt as a session password. Never commit it or include it in issue
reports. Press Ctrl+C in **both** terminals when finished. If you accidentally
started arena-jail in the background, use `jobs -l` to identify its job before
stopping it; Ctrl+C in the Funnel terminal does not stop that separate jail.
Stopping arena-jail revokes the token regardless of retained Tailscale state.

### Optional separate Linux user

By default the launcher runs as your **current account**; no user is created.
You can use an existing unprivileged account:

```sh
sh "$HOME/arena-connect.sh" --mode cloudflared --dir /srv/my-project \
  --as-user existing-agent-user
```

Or explicitly create a password-locked account with its own home:

```sh
sh "$HOME/arena-connect.sh" --mode cloudflared --dir /srv/my-project \
  --as-user arena-agent --create-user
```

The script uses sudo to switch accounts, then runs the **entire jail as that
account**, never as root. The installed binary must be system-accessible
(`/usr/local/bin` is the installer default). It never changes project ownership,
groups, ACLs or permissions. The selected account must already have permission
to traverse the parent folders and read/write the project, otherwise it stops
with an explanation. Avoid projects under a private home when sharing accounts;
use a dedicated project directory and administrator-approved permissions.
User creation persists after the session and is never silently removed.

For Tailscale with a separate account, install/login first, then run `--as-user`.
That account needs appropriate daemon/operator rights. Do not grant broad sudo
rights to the sandbox account. A separate user is defense in depth;
**Bubblewrap is still mandatory** in this launcher. SELinux/AppArmor policies
are never disabled. `--install-tailscale` cannot be combined with `--as-user`.

### Check from the actual agent runtime

Download the diagnostic script and run it **where the agent executes commands**:

```sh
curl -fsSL https://raw.githubusercontent.com/brhacket/arena-jail/main/scripts/check-connection.py \
  -o "$HOME/arena-check-connection.py"
python3 "$HOME/arena-check-connection.py" https://YOUR-ENDPOINT
# Optional authenticated test: reads the token privately, not from command args:
python3 "$HOME/arena-check-connection.py" https://YOUR-ENDPOINT --exec
```

The first check sends no credentials and expects HTTP 401. `--exec` prompts for
the token using `getpass` and executes `pwd && ls -la` with a ten-second command
timeout. It does not save or print the token and refuses redirects rather than
forwarding credentials. If your agent cannot use an interactive prompt, use
its supported secret-input mechanism; do not commit tokens into files. A real
agent with an outbound allowlist must respect that policy, not use other
services as relays. The diagnostic does not join a tailnet or change policy.

### Bring your own approved HTTPS proxy

`--public-url` only sets the URL in the generated prompt; it does **not** start
a tunnel, verify reachability, or change local authentication:

```sh
arena-jail --dir . --tunnel none --public-url https://machine.tail123.ts.net
```

The server stays on loopback by default. Only HTTPS origins without credentials,
query strings, fragments or paths are accepted. The prompt explicitly tells an
agent not to substitute its cloud checkout for your local machine's workspace.

## Usage

```sh
arena-jail --dir ./my-project --port 2222 --tunnel cloudflared
arena-jail --dir . --tunnel none --ssh-port 0 --no-clipboard
arena-jail --dir . --allow-network     # opt in to host networking
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--gui` | false | Private Xvfb app sessions and screenshot API; requires Bubblewrap |
| `--dir` | `.` | Existing project directory, resolved to an absolute real path |
| `--port` | `2222` | HTTP port; `0` chooses a free port |
| `--ssh-port` | `2223` | Separate SSH port; `0` disables SSH |
| `--listen` | `127.0.0.1` | Bind address for both servers |
| `--public-url` | unset | HTTPS origin for a separately managed tunnel; requires `--tunnel none` |
| `--tunnel` | `cloudflared` | `cloudflared`, `bore`, or `none` |
| `--allow-network` | false | Share host networking with sandbox commands |
| `--unsafe-no-sandbox` | false | If bwrap is missing, permit unconfined execution |
| `--allow-insecure-tunnel` | false | Permit plaintext Bore transport |
| `--no-clipboard` | false | Do not copy credentials/prompt to clipboard |

Every startup generates a random username, 256-bit SSH password, independent
256-bit bearer token, and in-memory Ed25519 host key. Credentials are reusable
**within this session only**, not persisted or valid after shutdown. The UI
prints the live tunnel URL, credentials, host-key fingerprint and a ready-to-paste
agent prompt. It tries `wl-copy`, `xclip`, then `xsel` if installed. Clipboard
contents include a secret; clear them after use and avoid clipboard managers.
Ctrl+C or SIGTERM cancels commands, closes listeners and SSH connections, and
kills the tunnel subprocess. No temporary keys or credential files are created.

### HTTP API

Cloudflared publishes the HTTP server at `https://*.trycloudflare.com` over port
443. It **does not tunnel the separate SSH port**. No WebSocket client is needed:
the authenticated synchronous HTTP endpoint is the browser-agent fallback.

```sh
export ARENA_URL='https://your-tunnel.trycloudflare.com'
# Use the session's printed token; do not put it in source control.
read -rs ARENA_TOKEN; echo
curl --fail-with-body -sS "$ARENA_URL/exec" \
  -H "Authorization: Bearer $ARENA_TOKEN" \
  -H 'Content-Type: application/json' \
  --data '{"cmd":"pwd && ls -la","timeout":30}'
```

```json
{"stdout":"/workspace\n...","stderr":"","exit_code":0}
```

Python (using `requests`):

```python
import os
import requests
response = requests.post(
    os.environ["ARENA_URL"] + "/exec",
    headers={"Authorization": "Bearer " + os.environ["ARENA_TOKEN"]},
    json={"cmd": "git status --short", "timeout": 30},
    timeout=40,
)
response.raise_for_status()
result = response.json()
print(result["stdout"], end="")
print(result["stderr"], end="")
assert result["exit_code"] == 0, result
```

`cmd` is passed to `/bin/sh -c` intentionally: the authenticated caller has shell
execution authority. Each request starts a fresh shell in `/workspace`; changes
to files persist, but `cd` and environment assignments do not persist between
requests. `timeout` is an integer in seconds, defaults to 30 (including `0`), and
has a maximum of 300. The timeout includes waiting for an execution slot. Four
commands may execute concurrently across both transports. HTTP stdout and stderr
are each capped at 1 MiB; excess data is drained/discarded and `truncated: true`
is added. Use files and pagination for larger results. The JSON body is limited
to 64 KiB; unknown fields, trailing JSON and invalid timeouts are rejected.

HTTP 401 means bad/missing credentials, 405 wrong method, 400 invalid input.
Execution failures are HTTP 200 with nonzero `exit_code`; always inspect it.
Exit 124 indicates cancellation/timeout and 126 a launch/policy failure. Programs
can also return those codes themselves. Disconnecting the HTTP client cancels its
command. There is no CORS permission or cookie-based authentication.

### SSH

```sh
ssh -T -p 2223 arena-PRINTED_USERNAME@127.0.0.1 'pwd && ls -la'
# A non-PTY shell is also supported (requires Bubblewrap):
ssh -T -p 2223 arena-PRINTED_USERNAME@127.0.0.1
```

Enter the printed password. Compare the presented host key against the printed
SHA256 fingerprint. Keys change every startup; use a session-specific
`UserKnownHostsFile` rather than disabling host verification. PTYs, SFTP/SCP,
environment injection, agent forwarding, X11 forwarding and TCP forwarding are
not supported. Sessions have a 300-second maximum lifetime; disconnection and
server shutdown cancel their commands. Raw SSH is only reachable on the bind
address; use an independently secured TCP transport if remote SSH is needed.

### Bore (explicitly insecure alternative)

Install [bore](https://github.com/ekzhang/bore), then:

```sh
arena-jail --dir . --tunnel bore --allow-insecure-tunnel
```

Bore is a raw TCP forwarder, **not an HTTPS service**. The generated URL uses
`http://bore.pub:PORT` and exposes the HTTP API, not SSH. Bearer credentials,
commands and results travel unencrypted; public endpoints may be blocked by
agent networks. Use Cloudflare for the requested public HTTPS/443 workflow.

## Security model and limitations

* Bubblewrap gets new user, PID, mount, IPC, UTS, network and cgroup namespaces
  (`--unshare-all`), drops capabilities, starts a new session, and dies with its
  parent. Commands and descendants are killed on timeout/session completion.
* Only the selected directory is mounted persistently writable, at `/workspace`.
  `/usr`, `/bin`, `/sbin`, `/lib`, `/lib64` (when present) and essential TLS/DNS
  configuration are mounted read-only. System executables/libraries are visible
  **by design**; this is project-write confinement, not invisibility of all host
  system files. `/etc/alternatives` is included for distro executable symlinks.
* `/tmp` and `/home` are fresh ephemeral mounts, `/proc` is the new PID namespace,
  and `/dev` is a minimal device filesystem. The host home, runtime directory,
  SSH keys, Docker socket and host environment are not mounted. Network access
  is **off by default**. `--allow-network` gives access to host localhost/LAN/
  internet: do not enable it around sensitive services. No host proxy variables,
  API keys or session credentials are passed to commands.
* The project is fully writable, including `.git`, secrets and executable hooks
  present there. Choose a dedicated, backed-up directory. Do not mount your home
  or a directory containing secrets, hardlinks to outside files, nested host
  mounts, Unix sockets or other privileged IPC endpoints. Such objects can
  broaden the boundary. Workspace symlinks resolve within the isolated root,
  but hardlinks reference the same underlying host inode.
* There are no CPU/memory/disk quotas or seccomp syscall policy. Fork bombs,
  memory exhaustion, disk filling, kernel vulnerabilities and denial of service
  are outside this tool's guarantees. Use a VM and cgroup quotas for hostile
  workloads. Keep Linux, Bubblewrap, Go and dependencies updated. Do not run as
  root. This code is not independently security audited.
* Missing Bubblewrap fails closed by default. The explicit unsafe fallback sets
  the working directory and rejects obvious `..`, absolute paths and `~` tokens.
  These checks are **accident prevention only**: shell expansion, interpreters,
  symlinks and many other mechanisms bypass them. It disables interactive shell
  sessions but still grants arbitrary host execution via `exec`. Never expose
  unsafe mode to an untrusted agent. If installed Bubblewrap fails preflight,
  startup fails even with `--unsafe-no-sandbox` (no silent downgrade).
* Cloudflare terminates TLS and can observe traffic. Treat the URL/token as a
  capability; tunnel-provider trust is required. Local HTTP and SSH listeners
  default to loopback; binding HTTP to a public interface does not add TLS.
  Quick tunnels have no availability guarantee; tunnel exit closes the session.
  Traffic/connection-level DoS protection is not provided by this tool.
* Terminal output, clipboard history, screenshots, shell history and an agent's
  conversation can expose credentials. Do not share the generated prompt beyond
  the intended agent. SIGKILL cannot run Go cleanup, though Linux parent-death
  handling kills Bubblewrap and managed subprocesses are normally cleaned up on
  SIGINT/SIGTERM. No claim is made about cleanup after host crashes or SIGKILL.

## Troubleshooting

* **Installer `curl: (35)` or `(56)` reset after a checksum succeeds:** that is
  an internal asset request, not the outer command fetching the installer. The
  current main installer retries transient internal downloads up to six attempts
  (2/4/8/16/32-second delays), printing the asset filename and attempt. It restarts
  incomplete downloads cleanly; TLS verification, HTTPS-only redirects and every
  checksum check remain enabled. Re-run the same one-command installer; flags
  on the outer curl alone cannot fix failures inside an older installer. HTTP
  404 fails fast rather than being retried. If all attempts fail, existing
  arena-jail executables are not replaced; report the final asset name/error.


* **Bubblewrap preflight fails:** check that your kernel and distro policy allow
  unprivileged user namespaces; Ubuntu/AppArmor or a containing container may
  restrict them. Ask your administrator for a supported Bubblewrap profile;
  do not disable system security policy merely to suppress the error.
* **Tunnel timeout:** install `cloudflared`, verify outbound access to Cloudflare,
  and try `--tunnel none` to test local HTTP first. Tunnel discovery waits 45s.
* **Command cannot reach internet:** expected by default; opt in with
  `--allow-network` only after considering the host-network implications.
* **A binary needs extra config:** the sandbox deliberately has a minimal `/etc`.
  Put non-secret project-specific configuration under the project. Do not bind
  the host's entire `/etc` or home into the jail as a workaround.

## Development

```sh
make test                    # go test -race ./...
make vet
make build
make install PREFIX="$HOME/.local"
make clean
# Require actual bwrap integration (normal tests skip when unavailable):
ARENA_REQUIRE_BWRAP=1 go test -v ./internal/sandbox
```

`cmd/arena-jail` handles flags, lifecycle, terminal UI and clipboard integration.
`internal/sandbox` owns the execution boundary; `internal/server` implements HTTP
and SSH; `internal/tunnel` supervises tunnel processes; `internal/prompt` builds
the agent instructions. Tests cover authentication, request validation, output
bounds, timeout cancellation, SSH exit status/shutdown, URL parsing, tunnel
cleanup, and (on capable hosts) actual workspace/symlink isolation. CI includes
a dedicated Bubblewrap integration job. Contributions and security-focused
reviews are welcome; do not publish live credentials in issues.

### Opt-in file-transfer preview update

The transfer build is available as `v0.5.0-rc.1` for real-tunnel acceptance.
It is a prerelease, not the default stable release. Install/update with one command:

```sh
curl -fsSL https://raw.githubusercontent.com/brhacket/arena-jail/main/scripts/install.sh | ARENA_VERSION=v0.5.0-rc.1 sh
```

Let active transfers finish or stop them safely before restarting `jail-arena`.
Existing running processes keep the old binary until restarted. The new session
prompt documents `/files/*`; the installed `arena-transfer` client supports
put/get/status. Preserve old upload parts until the new transfer is verified.
Real-tunnel acceptance is still pending; this preview does not claim it passed.
The ordinary installer without ARENA_VERSION continues to select stable.

### Enable dependency downloads (opt-in)

With v0.5.0-rc.5 or later, keep your existing Tailscale Funnel setup:

```sh
jail-arena --gui --mode funnel --allow-network --dir /path/to/project
```

`--allow-network` lets `/exec` commands use the PC's host network, including
localhost and LAN services, not just public internet. Downloads run directly on
that PC rather than carrying bulk data through Funnel. No bandwidth cap is
added, but actual speeds depend on the network and source. Filesystem isolation,
authentication and GUI network isolation remain unchanged. Networking stays off
by default; use project-local dependency installs rather than sudo/system changes.
