# Changelog

## v0.5.0-rc.5 — optional launcher networking

- Forward explicit --allow-network through jail-arena to all tunnel modes and
  optional account re-execution. Keep networking disabled by default.
- Preserve Tailscale Funnel; document host localhost/LAN exposure and unchanged
  GUI network isolation. Add launcher forwarding/default-off regression tests.


## v0.5.0-rc.4 — bounded transfer recovery

- Mark interrupted chunk-body reads with a machine-readable error code. The
  stock client retries only that specific 400, never arbitrary validation errors.
- Recover from forward offset conflicts by querying server status; stop on
  nonadvancing conflicts, retaining the checkpoint and staging.
- Increase client timeout to 150 seconds, above the server chunk deadline.
- Test bounded recovery, committed-offset recovery and checkpoint retention.
- TLS handshake failures remain subject to bounded retries; no TLS verification
  is disabled. Real-tunnel validation remains outstanding.


## Installer reliability (main script; no new binary tag)

- Retry internal asset/metadata downloads after TLS errors, resets, incomplete
  responses, HTTP 408/429 and 5xx; the outer curl retry flags do not cover them.
- Retry up to six attempts with backoff and clear filename/attempt diagnostics,
  restart each partial download cleanly, fail fast on 404, and keep mandatory
  checksum validation before replacing any installed executable.
- Add fault-injection tests for the second helper download, cloudflared, HTTP
  failures, partial bodies and retry exhaustion preserving existing binaries.

## v0.5.0-rc.1 — opt-in file-transfer preview

- Add session-authenticated, workspace-confined binary upload/download/list APIs,
  per-chunk and whole-file SHA-256 verification, offset replay/resume, atomic
  publication, configurable size/open-upload/TTL limits, startup/periodic expiry
  and token-free audit logging. Keep the exec JSON limit separate.
- Add stdlib-only `arena-transfer` put/get/status client with sequential chunks,
  atomic token-free checkpoints, retries/backoff and final checksum validation.
- Package/install the client, document APIs and retain older release compatibility.
- Require Go 1.25 for root-confined rename/link operations.
- Add file endpoint security/functional tests and network-drop, reset, TLS/5xx
  retry and killed-client resume tests.
- Local 200 MiB upload/resume/download checks passed. A real HTTPS-tunnel test is
  still required before a stable release; this opt-in prerelease is for acceptance.

## v0.4.1

- Pin the private Xvfb server and app to the system Mesa EGL manifest and Mesa
  GLX vendor, not just LIBGL_ALWAYS_SOFTWARE. Prevent GLVND from auto-selecting
  proprietary NVIDIA EGL on mixed-driver hosts. Force swrast/llvmpipe and disable
  PRIME offload in the isolated job only; leave host GPU configuration untouched.
- Require Mesa EGL during GUI dependency checks even when Xvfb/ImageMagick were
  already installed. Fail clearly if no system Mesa manifest exists.
- Test overridden NVIDIA-preferring environment variables and mixed-vendor
  manifests, and require real Mesa llvmpipe rendering via glxinfo in GUI CI.

## v0.4.0

- Add opt-in `jail-arena --gui`: a private Xvfb display runs with the app inside
  Bubblewrap, never connected to the host desktop, input devices or GPU.
- Add authenticated GUI start/status/PNG screenshot/stop endpoints, bounded
  logs/frames, one concurrent GUI job, timeouts, cancellation and cleanup.
- Force GUI network isolation even if ordinary command networking is enabled,
  preventing private X socket exposure through the host network namespace.
- Add on-demand virtual-display dependency installation and agent instructions
  for Godot/OpenGL software rendering. No keyboard/mouse control is exposed.
- Validate exported screenshots without following symlinks or blocking on FIFOs.
- Add real Bubblewrap/Xvfb screenshot integration in CI plus API and security
  regression tests. Godot itself must be installed separately.

## v0.3.0

- Add `jail-arena`: one foreground command from the project folder starts the
  sandbox and HTTPS forwarding, generates the external-URL prompt, and stops
  the session on Ctrl+C. No separate Funnel command required.
- Automatically prefer a running, logged-in Tailscale connection; otherwise use
  Cloudflare. Explicit modes remain available.
- On Tailscale daemon permission denial, request sudo for forwarding only. Never
  run the jail as root or change permanent operator privileges.
- Tolerate an orphaned AllowFunnel flag for this node on port 443; continue to
  refuse actual pre-existing handlers, unknown configuration and other nodes.
- Install the launcher through both the binary installer and `make install`.
- Add regression tests for automatic selection/fallback, stale flags, sudo retry
  and process cleanup. Security policy and user creation remain opt-in.

## v0.2.0

- Add private Tailscale Serve and public Tailscale Funnel launch modes, alongside
  Cloudflare and local-only modes, through `arena-connect`.
- Add `--public-url` for correct agent prompts with externally managed HTTPS
  proxies. Clarify that the agent must target the local computer, not substitute
  its cloud checkout.
- Allow optional switching to an existing Linux account, or explicit creation
  of a password-locked account. Never change project ownership or disable
  Bubblewrap. Current-account execution remains the default.
- Add token-safe connection diagnostics (`arena-check-connection`) and optional
  explicit Tailscale installation/login.
- Package helper scripts, README and license in release archives. Attach standalone
  scripts and checksums to the release; install helper commands with verified
  checksums, without a source checkout or Go compiler.
- Explain existing Funnel configuration and permission errors without Python
  assertion tracebacks or destructive resets. Document a user-verified Fedora
  two-terminal flow with an unprivileged jail and sudo only for Tailscale.
- Retain explicit v0.1.0 binary installation support.

Private tailnet connectivity and public endpoint reachability depend on the
agent runtime's network policy. No transport bypasses platform restrictions.
Do not publish real session tokens or tailnet credentials in bug reports.

## v0.1.0

Initial Linux release: Bubblewrap sandbox, authenticated HTTP execution, SSH
sessions, managed Cloudflare/Bore tunnels, generated session prompts, and
binary-only installation for Linux AMD64/ARM64.
