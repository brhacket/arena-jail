#!/usr/bin/env python3
"""Run from the AGENT runtime to test its actual access; never logs credentials."""
import argparse
import getpass
import json
import sys
import urllib.error
import urllib.parse
import urllib.request


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('url', help='HTTPS origin printed by arena-jail (no token)')
    parser.add_argument('--exec', action='store_true', dest='execute',
                        help='prompt privately for token and execute pwd && ls -la')
    args = parser.parse_args()
    url = urllib.parse.urlsplit(args.url)
    local = url.scheme == 'http' and url.hostname in ('localhost', '127.0.0.1', '::1')
    if (url.scheme != 'https' and not local) or not url.hostname or url.username or url.password or url.query or url.fragment or url.path not in ('', '/'):
        parser.error('Use an HTTPS origin (or loopback HTTP), without credentials/path/query.')
    headers = {}
    data = None
    if args.execute:
        try:
            token = getpass.getpass('Session token (hidden): ')
        except (EOFError, KeyboardInterrupt):
            print('No interactive secret input available; use your agent platform secret-input mechanism.', file=sys.stderr)
            return 1
        headers['Authorization'] = 'Bearer ' + token
        headers['Content-Type'] = 'application/json'
        data = json.dumps({'cmd': 'pwd && ls -la', 'timeout': 10}).encode()
    req = urllib.request.Request(args.url.rstrip('/') + '/exec', data=data, headers=headers)
    # Do not forward bearer credentials to redirects or alternate origins.
    class NoRedirect(urllib.request.HTTPRedirectHandler):
        def redirect_request(self, req, fp, code, msg, headers, newurl):
            return None
    opener = urllib.request.build_opener(NoRedirect)
    try:
        with opener.open(req, timeout=20) as response:
            result = json.load(response)
        if not args.execute:
            print('Unexpected unauthenticated success; check server authentication.')
            return 1
        print(json.dumps(result, indent=2))
        return 0 if result.get('exit_code') == 0 else 1
    except urllib.error.HTTPError as exc:
        if exc.code == 401 and not args.execute:
            print('HTTP 401: an authenticated endpoint is reachable. Now try --exec.')
            return 0
        print(f'HTTP {exc.code}. Check endpoint, credentials, and tunnel access policy.', file=sys.stderr)
    except (urllib.error.URLError, TimeoutError, OSError, ValueError):
        # Exception text can contain request details. Keep diagnostics token-free.
        print('Connection failed: check DNS, tunnel state, TLS and the agent network allowlist. '
              'A successful test on your laptop does not prove agent access.', file=sys.stderr)
    return 1


if __name__ == '__main__':
    sys.exit(main())
