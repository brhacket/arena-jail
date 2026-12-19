#!/bin/sh
# Foreground session launcher. Works from a file or piped into sh.
set -eu
fail() { printf 'arena-jail: %s\n' "$*" >&2; exit 1; }
root() {
    if [ "$(id -u)" -eq 0 ]; then "$@"; else
        command -v sudo >/dev/null || fail 'sudo is required for this optional setup step.'
        sudo "$@" </dev/tty
    fi
}
mode=cloudflared
dir=.
account=
create=false
install_ts=false
port=2222
while [ "$#" -gt 0 ]; do
    case "$1" in
        --mode|--dir|--as-user|--port)
            [ "$#" -ge 2 ] || fail "$1 needs a value"
            case "$1" in --mode) mode=$2;; --dir) dir=$2;; --as-user) account=$2;; --port) port=$2;; esac
            shift 2 ;;
        --create-user) create=true; shift ;;
        --install-tailscale) install_ts=true; shift ;;
        --help) echo 'Usage: connect.sh [--mode cloudflared|tailscale|funnel|local] [--dir PATH] [--port 2222] [--as-user USER] [--create-user] [--install-tailscale]'; exit 0 ;;
        *) fail "Unknown option: $1" ;;
    esac
done
case "$mode" in cloudflared|tailscale|funnel|local) ;; *) fail 'Invalid mode.';; esac
case "$port" in ''|*[!0-9]*) fail 'Port must be numeric.';; esac
[ "$port" -ge 1 ] && [ "$port" -le 65535 ] || fail 'Port must be 1..65535.'
dir=$(cd -- "$dir" && pwd -P) || fail 'Project folder does not exist.'
[ "$dir" != / ] || fail 'Do not share the host root.'
[ "$install_ts" = false ] || [ -z "$account" ] || fail 'Run --install-tailscale separately, before --as-user.'
[ "$create" = false ] || [ -n "$account" ] || fail '--create-user requires --as-user USER.'
if [ -n "$account" ]; then
    case "$account" in -*|*[!a-zA-Z0-9_-]*|'') fail 'Invalid Linux username.';; esac
    if ! id "$account" >/dev/null 2>&1; then
        [ "$create" = true ] || fail 'Account missing; use --create-user to explicitly create it.'
        printf 'Creating a password-locked account with its own home: %s\n' "$account"
        root useradd --create-home --shell /bin/sh --password '!' "$account"
    fi
    [ "$(id -u "$account")" != 0 ] || fail 'Refusing to run the jail as root.'
    command -v arena-jail >/dev/null || fail 'Install arena-jail first.'
    binary=$(command -v arena-jail)
    root test -x "$binary" || fail 'arena-jail is not executable.'
    # Re-execute this file under the selected account. Downloaded/piped use is
    # supported by the bootstrap command in README (which saves the script).
    [ -f "$0" ] || fail '--as-user requires running connect.sh from a saved file.'
    if [ "$(id -u)" -eq 0 ]; then
        sudo -H -u "$account" env PATH="/usr/local/bin:/usr/bin:/bin" sh -s -- --mode "$mode" --dir "$dir" --port "$port" < "$0"
    else
        sudo -v </dev/tty
        sudo -n -H -u "$account" env PATH="/usr/local/bin:/usr/bin:/bin" sh -s -- --mode "$mode" --dir "$dir" --port "$port" < "$0"
    fi
    exit "$?"
fi
[ "$(id -u)" -ne 0 ] || fail 'Run as your regular user, or select --as-user USER.'
[ -r "$dir" ] && [ -w "$dir" ] && [ -x "$dir" ] || fail 'Selected user needs read/write/traverse permission on the project. Ownership/permissions were NOT changed.'
command -v arena-jail >/dev/null || fail 'Install arena-jail first (see README curl installer).'
command -v bwrap >/dev/null || fail 'Install Bubblewrap; this launcher never enables unsafe mode.'

if [ "$install_ts" = true ]; then
    [ -z "$account" ] || fail 'Install Tailscale before selecting --as-user.'
    if ! command -v tailscale >/dev/null; then
        tmp=$(mktemp -d)
        trap 'rm -rf "$tmp"' EXIT
        printf 'Installing Tailscale using its official installer (requires sudo)…\n'
        curl -fsSL --proto '=https' --proto-redir '=https' https://tailscale.com/install.sh -o "$tmp/install.sh"
        root sh "$tmp/install.sh"
        rm -rf "$tmp"
        trap - EXIT
    fi
    root systemctl enable --now tailscaled
    if ! tailscale status >/dev/null 2>&1; then
        printf 'Follow the Tailscale login link if requested.\n'
        root tailscale up
    fi
fi

if [ "$mode" = cloudflared ]; then
    exec arena-jail --dir "$dir" --port "$port" --ssh-port 0 --tunnel cloudflared
fi
if [ "$mode" = local ]; then
    exec arena-jail --dir "$dir" --port "$port" --ssh-port 0 --tunnel none
fi
command -v tailscale >/dev/null || fail 'Tailscale missing. Run this script with --install-tailscale first.'
command -v python3 >/dev/null || fail 'python3 is required to inspect Tailscale status safely.'
command -v curl >/dev/null || fail 'curl is required for the local readiness check.'
printf 'Tailscale does not bypass an agent platform network allowlist.\n'
if [ "$mode" = tailscale ]; then
    printf 'PRIVATE mode: the agent runtime must already have approved tailnet connectivity.\n'
else
    printf 'PUBLIC Funnel mode: your authenticated /exec API will be internet reachable.\n'
fi
status=$(tailscale status --json) || fail 'Tailscale daemon unavailable; run --install-tailscale or check tailscaled.'
dns=$(printf '%s' "$status" | python3 -c 'import json,sys,re; s=json.load(sys.stdin); assert s.get("BackendState")=="Running", "Tailscale is not logged in; run sudo tailscale up"; d=s["Self"]["DNSName"].rstrip("."); assert re.fullmatch(r"[a-zA-Z0-9-]+(?:\.[a-zA-Z0-9-]+)*\.ts\.net",d), "missing/invalid tailnet DNS name"; print(d)') || fail 'Tailscale is not ready.'
# Refuse existing configurations rather than replacing another service. Never
# use `serve reset` or `funnel reset`: they could destroy user-owned routes.
config=$(tailscale serve status --json) || fail 'Cannot read Serve configuration.'
if ! printf '%s' "$config" | python3 -c 'import json,sys; sys.exit(0 if not json.load(sys.stdin) else 1)'; then
    printf 'Existing Tailscale configuration left unchanged. Inspect with:\n  tailscale serve status\n  tailscale funnel status\n' >&2
    fail 'Existing configuration left unchanged. See README manual Funnel setup; do not reset unrelated services.'
fi
arena-jail --help 2>&1 | grep -q public-url || fail 'This launcher requires arena-jail v0.2.0+ with --public-url (v0.1.0 is too old).'
python3 - "$port" <<'PY'
import socket,sys
with socket.socket() as s:
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind(('127.0.0.1', int(sys.argv[1])))
PY
jail_pid=
ts_pid=
cleanup() {
    trap - EXIT INT TERM HUP
    [ -z "$ts_pid" ] || kill "$ts_pid" 2>/dev/null || :
    [ -z "$jail_pid" ] || kill "$jail_pid" 2>/dev/null || :
    [ -z "$ts_pid" ] || wait "$ts_pid" 2>/dev/null || :
    [ -z "$jail_pid" ] || wait "$jail_pid" 2>/dev/null || :
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' HUP TERM
# --public-url changes only the displayed prompt, not bind address or auth.
arena-jail --dir "$dir" --port "$port" --ssh-port 0 --tunnel none --public-url "https://$dns" </dev/null &
jail_pid=$!
n=0
while :; do
    kill -0 "$jail_pid" 2>/dev/null || fail 'arena-jail exited during startup.'
    code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 "http://127.0.0.1:$port/exec" || :)
    [ "$code" != 401 ] || break
    n=$((n+1)); [ "$n" -lt 15 ] || fail 'Local API did not become ready.'
    sleep 1
done
# Foreground Serve/Funnel owns a temporary config and removes it on exit.
# Never --bg: no intentionally persistent exposure after the launcher exits.
if [ "$mode" = tailscale ]; then
    tailscale serve --https=443 "http://127.0.0.1:$port" </dev/null &
else
    tailscale funnel --https=443 "http://127.0.0.1:$port" </dev/null &
fi
ts_pid=$!
printf '\nEndpoint: https://%s/exec\nStop with Ctrl+C. If Serve/Funnel denies permission, configure a narrowly scoped Tailscale operator/policy; do not run arena-jail as root.\n' "$dns"
while kill -0 "$jail_pid" 2>/dev/null && kill -0 "$ts_pid" 2>/dev/null; do sleep 1; done
fail 'A session process exited; closing both services.'
