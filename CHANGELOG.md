# Changelog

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
