#!/bin/sh
# Install published binaries, never clone the repository or compile source.
# Usage: curl -fsSL https://raw.githubusercontent.com/brhacket/arena-jail/main/scripts/install.sh | sh
set -eu

fail() { printf 'arena-jail installer: %s\n' "$*" >&2; exit 1; }
command -v curl >/dev/null 2>&1 || fail 'curl is required.'
[ "$(uname -s)" = Linux ] || fail 'Linux is required.'
case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) fail "Unsupported architecture: $(uname -m) (supported: x86_64, aarch64)." ;;
esac

version=${ARENA_VERSION:-latest}
case "$version" in latest) ;; v[0-9]*)
    case "$version" in *[!a-zA-Z0-9._-]*) fail 'Invalid ARENA_VERSION.' ;; esac ;;
    *) fail 'ARENA_VERSION must be latest or a release tag such as v0.1.0.' ;;
esac
bindir=${INSTALL_DIR:-/usr/local/bin}
case "$bindir" in /*) ;; *) fail 'INSTALL_DIR must be an absolute path.' ;; esac

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
trap 'exit 130' INT
trap 'exit 143' HUP TERM
# Retry the asset requests, not just the outer curl that fetches this script.
# Implement this explicitly so it also works with curl versions that do not
# support --retry-all-errors. A fresh partial file prevents appending corrupt
# bytes after a reset. No executable is installed until all verification passes.
fetch() {
    fetch_attempt=1
    fetch_delay=2
    fetch_name=${1##*/}
    while :; do
        printf 'Downloading %s (attempt %s/6)…\n' "$fetch_name" "$fetch_attempt" >&2
        rm -f "$2.download"
        if fetch_http=$(curl --fail --silent --show-error --location --connect-timeout 15 --max-time 180 --proto '=https' --proto-redir '=https' --write-out '%{http_code}' "$1" -o "$2.download"); then
            if mv -f "$2.download" "$2"; then return 0; fi
            rm -f "$2.download"
            return 1
        else
            fetch_status=$?
        fi
        rm -f "$2.download"
        fetch_retry=false
        case "$fetch_status" in
            # DNS/connect/timeout, incomplete body, SSL/TLS and HTTP2/3 resets.
            5|6|7|16|18|28|35|52|55|56|60|92|95|96) fetch_retry=true ;;
            22) case "$fetch_http" in 408|429|5??) fetch_retry=true ;; esac ;;
        esac
        if [ "$fetch_retry" != true ] || [ "$fetch_attempt" -ge 6 ]; then
            printf 'Download failed: %s (curl %s, HTTP %s). Existing arena-jail executables were not replaced.\n' "$fetch_name" "$fetch_status" "${fetch_http:-unknown}" >&2
            return "$fetch_status"
        fi
        printf 'Connection interrupted for %s (curl %s, HTTP %s); retrying in %ss…\n' "$fetch_name" "$fetch_status" "${fetch_http:-unknown}" "$fetch_delay" >&2
        sleep "$fetch_delay"
        fetch_attempt=$((fetch_attempt + 1))
        fetch_delay=$((fetch_delay * 2))
    done
}
as_root() {
    if [ "$(id -u)" -eq 0 ]; then "$@"; else
        command -v sudo >/dev/null 2>&1 || fail 'sudo is required to install dependencies/system binaries.'
        [ -r /dev/tty ] || fail 'Run from an interactive terminal so sudo can request permission.'
        sudo "$@" </dev/tty
    fi
}

printf 'Installing arena-jail for Linux/%s into %s\n' "$arch" "$bindir"
printf 'This installs Bubblewrap if missing, plus cloudflared for HTTPS tunneling.\n'

# Resolve the release once, avoiding mismatched "latest" binary/checksum fetches.
if [ "$version" = latest ]; then
    fetch https://api.github.com/repos/brhacket/arena-jail/releases/latest "$tmp/release.json" ||
        fail 'No published release available (or GitHub is unreachable). No source checkout was downloaded.'
else
    fetch "https://api.github.com/repos/brhacket/arena-jail/releases/tags/$version" "$tmp/release.json" ||
        fail "Release $version is unavailable."
fi

# Fedora includes Python by default. Other supported distros can install it here.
if ! command -v bwrap >/dev/null 2>&1 || ! command -v python3 >/dev/null 2>&1 || ! command -v tar >/dev/null 2>&1 || ! command -v sha256sum >/dev/null 2>&1; then
    printf 'Installing system dependencies (may request sudo)…\n'
    if command -v dnf >/dev/null 2>&1; then
        as_root dnf install -y bubblewrap python3 tar coreutils
    elif command -v apt-get >/dev/null 2>&1; then
        as_root apt-get update
        as_root apt-get install -y bubblewrap python3 tar coreutils
    elif command -v pacman >/dev/null 2>&1; then
        as_root pacman -S --needed --noconfirm bubblewrap python tar coreutils
    else
        fail 'Install bubblewrap, python3, tar and sha256sum with your package manager, then rerun.'
    fi
fi
version=$(python3 -c 'import json,sys,re; v=json.load(open(sys.argv[1]))["tag_name"]; assert re.fullmatch(r"v[0-9][a-zA-Z0-9._-]*",v), "invalid release tag"; print(v)' "$tmp/release.json")
asset="arena-jail_linux_${arch}.tar.gz"
base="https://github.com/brhacket/arena-jail/releases/download/$version"
fetch "$base/$asset" "$tmp/$asset"
fetch "$base/SHA256SUMS" "$tmp/SHA256SUMS"
# Check only the selected archive; never pass arbitrary checksum paths to tools.
verify() {
    expected=$(python3 -c 'import re,sys; lines=open(sys.argv[1]).read().splitlines(); matches=[l.split()[0] for l in lines if len(l.split())==2 and l.split()[1]==sys.argv[2]]; assert len(matches)==1 and re.fullmatch("[0-9a-f]{64}",matches[0]), "missing/invalid checksum"; print(matches[0])' "$tmp/SHA256SUMS" "$1")
    printf '%s  %s\n' "$expected" "$tmp/$1" | sha256sum -c -
}
verify "$asset"
# v0.2.0+ publishes launchers alongside binaries. Retain explicit old-release
# installation support without pretending v0.1.0 contains these features.
with_scripts=false
if [ "$version" != v0.1.0 ]; then
    for script in arena-connect.sh arena-check-connection.py; do
        fetch "$base/$script" "$tmp/$script"
        verify "$script"
    done
    with_scripts=true
fi
# Old releases have no transfer client; never fetch an unverified script.
with_transfer=false
if grep -q '  arena-transfer.py$' "$tmp/SHA256SUMS"; then
    fetch "$base/arena-transfer.py" "$tmp/arena-transfer.py"
    verify arena-transfer.py
    with_transfer=true
fi
# Extract only the expected executable, not arbitrary paths from the archive.
tar -xzf "$tmp/$asset" -C "$tmp" arena-jail
[ -f "$tmp/arena-jail" ] && [ ! -L "$tmp/arena-jail" ] || fail 'Invalid release archive.'

cloud_install=false
if ! command -v cloudflared >/dev/null 2>&1 && [ ! -x "$bindir/cloudflared" ]; then
    printf 'Downloading official cloudflared binary…\n'
    fetch https://api.github.com/repos/cloudflare/cloudflared/releases/latest "$tmp/cloudflared.json"
    # GitHub publishes SHA-256 digests for release assets. Require a digest;
    # never silently skip integrity verification if metadata is unavailable.
    python3 - "$tmp/cloudflared.json" "$arch" > "$tmp/cloudflared-meta" <<'PY'
import json, re, sys
release = json.load(open(sys.argv[1]))
tag = release['tag_name']
assert re.fullmatch(r'[a-zA-Z0-9._-]+', tag), 'invalid cloudflared release tag'
asset = next(a for a in release['assets'] if a['name'] == 'cloudflared-linux-' + sys.argv[2])
digest = asset.get('digest') or ''
assert re.fullmatch(r'sha256:[0-9a-f]{64}', digest), 'cloudflared asset has no GitHub SHA-256 digest'
print(tag)
print(digest.split(':')[1])
PY
    cloud_version=$(sed -n '1p' "$tmp/cloudflared-meta")
    cloud_sha=$(sed -n '2p' "$tmp/cloudflared-meta")
    fetch "https://github.com/cloudflare/cloudflared/releases/download/$cloud_version/cloudflared-linux-$arch" "$tmp/cloudflared"
    printf '%s  %s\n' "$cloud_sha" "$tmp/cloudflared" | sha256sum -c -
    cloud_install=true
fi

# Use sudo only for system paths. User-owned INSTALL_DIR needs no root here.
if { [ -d "$bindir" ] && [ -w "$bindir" ]; } || { [ ! -e "$bindir" ] && [ -w "$(dirname "$bindir")" ]; }; then
    mkdir -p "$bindir"
    install -m 0755 "$tmp/arena-jail" "$bindir/arena-jail"
    if [ "$with_scripts" = true ]; then
        install -m 0755 "$tmp/arena-connect.sh" "$bindir/arena-connect"
        install -m 0755 "$tmp/arena-connect.sh" "$bindir/jail-arena"
        install -m 0755 "$tmp/arena-check-connection.py" "$bindir/arena-check-connection"
    fi
    if [ "$with_transfer" = true ]; then install -m 0755 "$tmp/arena-transfer.py" "$bindir/arena-transfer"; fi
    if [ "$cloud_install" = true ]; then install -m 0755 "$tmp/cloudflared" "$bindir/cloudflared"; fi
else
    as_root install -d "$bindir"
    as_root install -m 0755 "$tmp/arena-jail" "$bindir/arena-jail"
    if [ "$with_scripts" = true ]; then
        as_root install -m 0755 "$tmp/arena-connect.sh" "$bindir/arena-connect"
        as_root install -m 0755 "$tmp/arena-connect.sh" "$bindir/jail-arena"
        as_root install -m 0755 "$tmp/arena-check-connection.py" "$bindir/arena-check-connection"
    fi
    if [ "$with_transfer" = true ]; then as_root install -m 0755 "$tmp/arena-transfer.py" "$bindir/arena-transfer"; fi
    if [ "$cloud_install" = true ]; then as_root install -m 0755 "$tmp/cloudflared" "$bindir/cloudflared"; fi
fi
printf '\nInstalled arena-jail %s. No repository checkout or Go compiler needed.\n' "$version"
case ":$PATH:" in *":$bindir:"*) ;; *) printf 'Add this directory to PATH: %s\n' "$bindir" ;; esac
if [ "$with_scripts" = true ]; then
    printf '\nReady. From your project folder, run:\n\n  jail-arena\n\n'
    printf 'Starts the sandbox and HTTPS forwarding together; Ctrl+C stops the session.\n'
else
    printf '\nRun in your project folder:\n  arena-jail --dir .\n\n'
fi
printf 'The installer does not disable SELinux/AppArmor or enable unsafe fallback mode.\n'
