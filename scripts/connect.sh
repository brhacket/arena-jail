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
mode=auto
dir=.
account=
create=false
install_ts=false
gui=false
gui_arg=
network_arg=
port=2222
max_upload=2147483648
max_chunk=4194304
upload_ttl=24h
max_open=8
while [ "$#" -gt 0 ]; do
    case "$1" in
        --mode|--dir|--as-user|--port|--max-upload-size|--max-chunk-size|--upload-ttl|--max-open-uploads)
            [ "$#" -ge 2 ] || fail "$1 needs a value"
            case "$1" in --mode) mode=$2;; --dir) dir=$2;; --as-user) account=$2;; --port) port=$2;; --max-upload-size) max_upload=$2;; --max-chunk-size) max_chunk=$2;; --upload-ttl) upload_ttl=$2;; --max-open-uploads) max_open=$2;; esac
            shift 2 ;;
        --allow-network) network_arg=--allow-network; shift ;;
        --gui) gui=true; gui_arg=--gui; shift ;;
        --create-user) create=true; shift ;;
        --install-tailscale) install_ts=true; shift ;;
        --help) echo 'Usage: jail-arena [--mode auto|cloudflared|tailscale|funnel|local] [--dir PATH] [--port 2222] [--as-user USER] [--create-user] [--install-tailscale] [--gui] [--allow-network] [--max-upload-size BYTES] [--max-chunk-size BYTES] [--upload-ttl DURATION] [--max-open-uploads N] (default: auto, current folder/account)'; exit 0 ;;
        *) fail "Unknown option: $1" ;;
    esac
done
case "$mode" in auto|cloudflared|tailscale|funnel|local) ;; *) fail 'Invalid mode.';; esac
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
        sudo -H -u "$account" env PATH="/usr/local/bin:/usr/bin:/bin" sh -s -- --mode "$mode" --dir "$dir" --port "$port" --max-upload-size "$max_upload" --max-chunk-size "$max_chunk" --upload-ttl "$upload_ttl" --max-open-uploads "$max_open" $gui_arg $network_arg < "$0"
    else
        sudo -v </dev/tty
        sudo -n -H -u "$account" env PATH="/usr/local/bin:/usr/bin:/bin" sh -s -- --mode "$mode" --dir "$dir" --port "$port" --max-upload-size "$max_upload" --max-chunk-size "$max_chunk" --upload-ttl "$upload_ttl" --max-open-uploads "$max_open" $gui_arg $network_arg < "$0"
    fi
    exit "$?"
fi
[ "$(id -u)" -ne 0 ] || fail 'Run as your regular user, or select --as-user USER.'
[ -r "$dir" ] && [ -w "$dir" ] && [ -x "$dir" ] || fail 'Selected user needs read/write/traverse permission on the project. Ownership/permissions were NOT changed.'
command -v arena-jail >/dev/null || fail 'Install arena-jail first (see README curl installer).'
command -v bwrap >/dev/null || fail 'Install Bubblewrap; this launcher never enables unsafe mode.'

# --gui is explicit permission to install ONLY virtual-display/rendering tools.
# No host display socket/session credentials are passed to the sandbox.
if [ "$gui" = true ]; then
    arena-jail --help 2>&1 | grep -q -- '-gui' || fail 'GUI needs arena-jail v0.4.0+; rerun the installer.'
    # Require Mesa EGL even if Xvfb/ImageMagick already
    # exist, as proprietary GPU stacks may have installed only NVIDIA vendors.
    mesa_ready=false
    if python3 -c 'import glob,os,sys; sys.exit(0 if any(os.access(p,os.R_OK) for p in glob.glob("/usr/share/glvnd/egl_vendor.d/*mesa*.json")) else 1) # __arena_mesa_probe__' 2>/dev/null; then mesa_ready=true; fi
    if ! command -v Xvfb >/dev/null 2>&1 || ! command -v import >/dev/null 2>&1 || [ "$mesa_ready" = false ]; then
        printf 'Installing private GUI display tools (may request sudo)…\n'
        if command -v dnf >/dev/null 2>&1; then
            root dnf install -y xorg-x11-server-Xvfb ImageMagick mesa-dri-drivers mesa-libGL mesa-libEGL
        elif command -v apt-get >/dev/null 2>&1; then
            root apt-get update
            root apt-get install -y xvfb imagemagick libgl1-mesa-dri libgl1 libegl-mesa0 libglx-mesa0
        elif command -v pacman >/dev/null 2>&1; then
            root pacman -S --needed --noconfirm xorg-server-xvfb imagemagick mesa
        else
            fail 'Install Xvfb, ImageMagick and Mesa with your package manager, then rerun --gui.'
        fi
    fi
    printf 'GUI: private virtual display only; no access to your actual desktop.\n'
fi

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

# Zero-option launcher: prefer the existing logged-in tailnet, otherwise use
# cloudflared (installed by our installer). Never install/login/change ACLs here.
if [ "$mode" = auto ]; then
    if command -v tailscale >/dev/null 2>&1 && command -v python3 >/dev/null 2>&1 &&
       tailscale status --json 2>/dev/null | python3 -c 'import json,sys; sys.exit(0 if json.load(sys.stdin).get("BackendState")=="Running" else 1)' 2>/dev/null; then
        mode=funnel
        printf 'Using your existing Tailscale connection (public HTTPS Funnel).\n'
    else
        mode=cloudflared
        printf 'Using Cloudflare for public HTTPS (no Tailscale login needed).\n'
    fi
fi

if [ "$mode" = cloudflared ]; then
    exec arena-jail --dir "$dir" --port "$port" --max-upload-size "$max_upload" --max-chunk-size "$max_chunk" --upload-ttl "$upload_ttl" --max-open-uploads "$max_open" --ssh-port 0 --tunnel cloudflared $gui_arg $network_arg
fi
if [ "$mode" = local ]; then
    exec arena-jail --dir "$dir" --port "$port" --max-upload-size "$max_upload" --max-chunk-size "$max_chunk" --upload-ttl "$upload_ttl" --max-open-uploads "$max_open" --ssh-port 0 --tunnel none $gui_arg $network_arg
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
# A stale AllowFunnel flag has no handler to overwrite. Permit only that
# exact shape on this node's 443 endpoint, not arbitrary/unknown configuration.
if ! printf '%s' "$config" | python3 -c '
import json,sys
c=json.load(sys.stdin) or {}
allowed=sys.argv[1]+":443"
safe=isinstance(c,dict) and all((k=="AllowFunnel" and isinstance(v,dict) and all(h==allowed and isinstance(on,bool) for h,on in v.items())) or (k in ("TCP","Web","Foreground") and v in ({},None)) for k,v in c.items())
sys.exit(0 if safe else 1)
' "$dns"; then
    printf 'Existing Tailscale routes left unchanged. Inspect with: tailscale serve status\n' >&2
    fail 'Existing configuration left unchanged. Stop your previous session or choose --mode cloudflared; unrelated routes will not be overwritten.'
fi
arena-jail --help 2>&1 | grep -q public-url || fail 'This launcher requires arena-jail v0.2.0+ with --public-url (v0.1.0 is too old).'
python3 - "$port" <<'PY'
import socket,sys
try:
    with socket.socket() as s:
        s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        s.bind(('127.0.0.1', int(sys.argv[1])))
except OSError:
    sys.exit('Port is already in use. Stop your previous jail-arena/arena-jail session, or choose --port NUMBER.')
PY
jail_pid=
ts_pid=
ts_log=
cleanup() {
    trap - EXIT INT TERM HUP
    [ -z "$ts_pid" ] || kill "$ts_pid" 2>/dev/null || sudo -n kill -TERM "$ts_pid" 2>/dev/null || :
    [ -z "$jail_pid" ] || kill "$jail_pid" 2>/dev/null || :
    [ -z "$ts_pid" ] || wait "$ts_pid" 2>/dev/null || :
    [ -z "$jail_pid" ] || wait "$jail_pid" 2>/dev/null || :
    [ -z "$ts_log" ] || rm -f "$ts_log"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' HUP TERM
# --public-url changes only the displayed prompt, not bind address or auth.
arena-jail --dir "$dir" --port "$port" --max-upload-size "$max_upload" --max-chunk-size "$max_chunk" --upload-ttl "$upload_ttl" --max-open-uploads "$max_open" --ssh-port 0 --tunnel none --public-url "https://$dns" $gui_arg $network_arg </dev/null &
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
ts_command=funnel
[ "$mode" != tailscale ] || ts_command=serve
ts_log=$(mktemp)
# Start unprivileged first. Retry with sudo only on an explicit daemon
# permission denial; never give the entire jail root or change operator rights.
tailscale "$ts_command" --https=443 "http://127.0.0.1:$port" </dev/null >"$ts_log" 2>&1 &
ts_pid=$!
sleep 1
if ! kill -0 "$ts_pid" 2>/dev/null; then
    wait "$ts_pid" 2>/dev/null || :
    ts_pid=
    if grep -qi 'Access denied\|permission denied\|serve config denied' "$ts_log"; then
        printf 'Tailscale needs permission. Sudo is for forwarding only; the jail stays unprivileged.\n'
        command -v sudo >/dev/null || fail 'sudo is required for Tailscale forwarding on this machine.'
        if ! sudo -n -v 2>/dev/null; then
            ( : </dev/tty ) 2>/dev/null || fail 'Run jail-arena in an interactive terminal to authorize Tailscale.'
            sudo -v </dev/tty
        fi
        sudo -n tailscale "$ts_command" --https=443 "http://127.0.0.1:$port" </dev/null >"$ts_log" 2>&1 &
        ts_pid=$!
        sleep 1
    else
        cat "$ts_log" >&2
        fail 'Tailscale could not start; jail closed. No routes were reset.'
    fi
fi
if ! kill -0 "$ts_pid" 2>/dev/null; then
    cat "$ts_log" >&2
    fail 'Tailscale forwarding failed; jail closed.'
fi
cat "$ts_log"
printf '\nReady: https://%s/exec\nPaste the agent prompt above. Ctrl+C stops this session and forwarding.\n' "$dns"
while kill -0 "$jail_pid" 2>/dev/null && kill -0 "$ts_pid" 2>/dev/null; do sleep 1; done
cat "$ts_log" >&2
fail 'A session process exited; closing both services.'
