#!/usr/bin/env python3
"""Sequential, resumable arena-jail transfers. Standard library only; no token arguments."""
import argparse
import getpass
import hashlib
import http.client
import json
import os
from pathlib import Path
import ssl
import stat
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid

STATE_NAME = '.arena-transfer-state.json'


class TransferError(Exception):
    pass


class HTTPFailure(TransferError):
    def __init__(self, status):
        self.status = status
        super().__init__(f'HTTP {status} (check path, limits, credentials, or destination conflicts)')


def sha_file(path):
    h = hashlib.sha256()
    with open(path, 'rb') as source:
        for block in iter(lambda: source.read(1024 * 1024), b''):
            h.update(block)
    return h.hexdigest()


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None  # Never forward the bearer to a different location.


class Client:
    def __init__(self, url, token, chunk_size=1024 * 1024, retries=8, backoff=1, timeout=150):
        try:
            u = urllib.parse.urlsplit(url)
            _ = u.port
        except ValueError as exc:
            raise TransferError('Invalid endpoint URL') from exc
        local = u.scheme == 'http' and u.hostname in ('localhost', '127.0.0.1', '::1')
        if (u.scheme != 'https' and not local) or not u.hostname or u.username or u.password or u.path not in ('', '/') or '?' in url or '#' in url:
            raise TransferError('Use an HTTPS origin without credentials/path/query (loopback HTTP allowed for testing)')
        if not token:
            raise TransferError('A session token is required')
        if not 1 <= chunk_size <= 4 * 1024 * 1024 or retries < 0 or not 0 <= backoff <= 60 or timeout <= 0:
            raise TransferError('Invalid chunk/retry/timeout configuration (chunk limit: 4 MiB)')
        self.url, self.token = url.rstrip('/'), token
        self.chunk_size, self.retries, self.backoff, self.timeout = chunk_size, retries, backoff, timeout
        self.opener = urllib.request.build_opener(NoRedirect)

    def request(self, method, path, body=None, headers=None, limit=65536):
        headers = dict(headers or {}, Authorization='Bearer ' + self.token)
        for attempt in range(self.retries + 1):
            req = urllib.request.Request(self.url + path, data=body, headers=headers, method=method)
            try:
                with self.opener.open(req, timeout=self.timeout) as response:
                    data = response.read(limit + 1)
                    if len(data) > limit:
                        raise TransferError('Oversized server response')
                    expected = response.headers.get('Content-Length')
                    if expected is not None and len(data) != int(expected):
                        raise http.client.IncompleteRead(data)
                    return data, {k.lower(): v for k, v in response.headers.items()}
            except urllib.error.HTTPError as exc:
                code = exc.code
                # Only this machine-readable server error is safe to replay:
                # the handler has not written any bytes. Never retry arbitrary
                # 400s (checksum/path/validation) or authentication failures.
                incomplete_chunk = (method == 'PUT' and path.startswith('/files/upload/')
                                    and code == 400
                                    and exc.headers.get('X-Arena-Error') == 'chunk_body_incomplete')
                exc.close()
                if not incomplete_chunk and code not in (408, 429) and not 500 <= code < 600:
                    raise HTTPFailure(code) from None
            except (urllib.error.URLError, OSError, ssl.SSLError, http.client.HTTPException):
                pass  # Includes resets, EOF, timeouts and TLS errors; never disable TLS validation.
            if attempt == self.retries:
                raise TransferError('Request failed after retries; progress is saved. Check connection/TLS/server and rerun.')
            delay = min(60, self.backoff * 2 ** min(attempt, 20))
            print(f'Retrying request in {delay:g}s…', file=sys.stderr, flush=True)
            time.sleep(delay)
        raise AssertionError('unreachable')

    def json(self, method, path, value=None, headers=None):
        if value is not None:
            headers = dict(headers or {}, **{'Content-Type': 'application/json'})
        data, _ = self.request(method, path, None if value is None else json.dumps(value).encode(), headers)
        try:
            return json.loads(data)
        except (ValueError, UnicodeError) as exc:
            raise TransferError('Invalid JSON response') from exc

    def metadata(self, remote):
        _, headers = self.request('GET', '/files/download?' + urllib.parse.urlencode({'path': remote, 'length': 0}), limit=0)
        try:
            size, digest = int(headers['x-total-size']), headers['x-file-sha256'].lower()
            if size < 0 or len(digest) != 64 or len(bytes.fromhex(digest)) != 32:
                raise ValueError()
        except (KeyError, ValueError) as exc:
            raise TransferError('Missing/invalid download checksum headers') from exc
        return size, digest


class State:
    """Atomic checkpoints; never stores a token. Use one client per directory."""
    def __init__(self, local):
        self.path = local.parent / STATE_NAME
        if self.path.is_symlink():
            raise TransferError('Refusing a symlink state file')
        if self.path.exists():
            if self.path.stat().st_size > 1024 * 1024:
                raise TransferError('State file too large')
            self.data = json.loads(self.path.read_text())
        else:
            self.data = {'version': 1, 'transfers': {}}
        if not isinstance(self.data, dict) or self.data.get('version') != 1 or not isinstance(self.data.get('transfers'), dict):
            raise TransferError('Unsupported state file')
        if not all(isinstance(k,str) and isinstance(v,dict) for k,v in self.data['transfers'].items()):
            raise TransferError('Invalid transfer records')

    def key(self, client, local, remote, direction):
        return hashlib.sha256('\0'.join((client.url, str(local), remote, direction)).encode()).hexdigest()

    def save(self):
        if not self.data['transfers']:
            self.path.unlink(missing_ok=True)
            return
        temp = self.path.with_name(self.path.name + '.' + uuid.uuid4().hex + '.tmp')
        fd = os.open(temp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        try:
            with os.fdopen(fd, 'w') as f:
                json.dump(self.data, f, indent=2)
                f.flush()
                os.fsync(f.fileno())
            os.replace(temp, self.path)
        finally:
            temp.unlink(missing_ok=True)

    def finish(self, key):
        self.data['transfers'].pop(key, None)
        self.save()


def local_path(raw):
    # Resolve the parent, not the destination: publishing must not follow an
    # existing destination symlink into an unrelated file.
    p = Path(os.path.abspath(raw))
    if not p.parent.is_dir():
        raise TransferError('Local parent directory must exist')
    p = p.parent.resolve() / p.name
    if p.is_symlink():
        raise TransferError('Refusing a symlink local file')
    return p


def remote_matches(client, remote, size, digest):
    try:
        return client.metadata(remote) == (size, digest)
    except HTTPFailure as exc:
        if exc.status in (404, 413):
            return False
        raise


def put(client, raw_local, remote, overwrite=False):
    local = local_path(raw_local)
    if not local.is_file():
        raise TransferError('Local source must be a regular file')
    size, digest = local.stat().st_size, sha_file(local)
    state = State(local)
    key = state.key(client, local, remote, 'put')
    record = state.data['transfers'].get(key)
    if record and (record.get('sha256'), record.get('size')) != (digest, size):
        if record.get('upload_id'):
            try:
                client.request('DELETE', '/files/upload/' + checked_id(record['upload_id']))
            except HTTPFailure as exc:
                if exc.status != 404:
                    raise
        record = None
    if remote_matches(client, remote, size, digest):
        if record and record.get('upload_id'):
            try:
                client.request('DELETE', '/files/upload/' + checked_id(record['upload_id']))
            except HTTPFailure as exc:
                if exc.status != 404:
                    raise
        state.finish(key)
        print(f'Upload verified: {size} bytes; SHA-256 {digest}', flush=True)
        return
    if not record:
        record = {'direction': 'put', 'local': str(local), 'remote': remote, 'url': client.url,
                  'size': size, 'sha256': digest, 'received': 0, 'init_key': uuid.uuid4().hex}
        state.data['transfers'][key] = record
        state.save()  # Persist init idempotency key before any network side effect.
    received = None
    if record.get('upload_id'):
        try:
            received = client.json('GET', '/files/upload/' + checked_id(record['upload_id']))['received_bytes']
        except HTTPFailure as exc:
            if exc.status != 404:
                raise
            record.pop('upload_id')
            record['init_key'] = uuid.uuid4().hex
    if not record.get('upload_id'):
        result = client.json('POST', '/files/upload/init',
                             {'path': remote, 'size': size, 'sha256': digest, 'overwrite': overwrite},
                             {'Idempotency-Key': record['init_key']})
        record['upload_id'] = checked_id(result['upload_id'])
        state.save()
    path = '/files/upload/' + checked_id(record['upload_id'])
    if received is None:
        received = client.json('GET', path)['received_bytes']
    if not isinstance(received, int) or not 0 <= received <= size:
        raise TransferError('Invalid server resume offset')
    print(f'Upload: resuming at {received}/{size} bytes', flush=True)
    with local.open('rb') as source:
        while received < size:
            source.seek(received)
            chunk = source.read(min(client.chunk_size, size - received))
            if not chunk:
                raise TransferError('Local file changed during upload')
            try:
                body, _ = client.request('PUT', path + '?offset=' + str(received), chunk,
                                         {'X-Chunk-Sha256': hashlib.sha256(chunk).hexdigest(),
                                          'Content-Type': 'application/octet-stream'})
            except HTTPFailure as exc:
                if exc.status != 409:
                    raise
                # A committed request may have lost its acknowledgement. Only
                # accept a verified forward offset; never spin on a conflict.
                offset = client.json('GET', path)['received_bytes']
                if type(offset) is not int or not received < offset <= size:
                    raise TransferError('Upload offset conflict; staging retained. Stop other writers and rerun.') from None
                received = record['received'] = offset
                state.save()
                continue
            offset = json.loads(body)['received_bytes']
            if not isinstance(offset, int) or not received + len(chunk) <= offset <= size:
                raise TransferError('Invalid acknowledged offset')
            received = record['received'] = offset
            state.save()
            print(f'Uploaded {received}/{size} bytes', flush=True)
    if local.stat().st_size != size or sha_file(local) != digest:
        raise TransferError('Local file changed; remote staging retained, rerun to start a new upload')
    client.json('POST', path + '/complete')
    if not remote_matches(client, remote, size, digest):
        raise TransferError('Published file verification failed')
    state.finish(key)
    print(f'Upload complete: {size} bytes; SHA-256 {digest}', flush=True)


def checked_id(value):
    if not isinstance(value, str) or len(value) != 32 or any(c not in '0123456789abcdef' for c in value):
        raise TransferError('Invalid upload ID')
    return value


def partial_path(local, record):
    name = record.get('part', '')
    prefix = '.' + local.name + '.arena-'
    if not isinstance(name, str) or not name.startswith(prefix) or not name.endswith('.part'):
        raise TransferError('Invalid partial-file state')
    checked_id(name[len(prefix):-5])
    return local.with_name(name)


def get(client, remote, raw_local, overwrite=False):
    local = local_path(raw_local)
    size, digest = client.metadata(remote)
    state = State(local)
    key = state.key(client, local, remote, 'get')
    record = state.data['transfers'].get(key)
    if local.exists() and not overwrite:
        if local.is_file() and local.stat().st_size == size and sha_file(local) == digest:
            if record:
                partial_path(local, record).unlink(missing_ok=True)
            state.finish(key)
            print(f'Download verified: {size} bytes; SHA-256 {digest}', flush=True)
            return
        raise TransferError('Local destination exists; use --overwrite to replace it')
    if record and (record.get('sha256'), record.get('size')) != (digest, size):
        partial_path(local, record).unlink(missing_ok=True)
        record = None
    new = record is None
    if new:
        record = {'direction': 'get', 'local': str(local), 'remote': remote, 'url': client.url,
                  'size': size, 'sha256': digest, 'received': 0,
                  'part': '.' + local.name + '.arena-' + uuid.uuid4().hex + '.part'}
        state.data['transfers'][key] = record
        state.save()
    part = partial_path(local, record)
    flags = os.O_RDWR | getattr(os, 'O_NOFOLLOW', 0) | getattr(os, 'O_NONBLOCK', 0)
    if new or not part.exists():
        flags |= os.O_CREAT | os.O_EXCL
    fd = os.open(part, flags, 0o600)
    with os.fdopen(fd, 'r+b') as target:
        if not stat.S_ISREG(os.fstat(target.fileno()).st_mode):
            raise TransferError('Partial download must be a regular file')
        received = min(int(record.get('received', 0)), os.fstat(target.fileno()).st_size)
        if not 0 <= received <= size:
            raise TransferError('Invalid saved download offset')
        target.truncate(received)
        print(f'Download: resuming at {received}/{size} bytes', flush=True)
        while received < size:
            length = min(client.chunk_size, size - received)
            query = urllib.parse.urlencode({'path': remote, 'offset': received, 'length': length})
            data, headers = client.request('GET', '/files/download?' + query, limit=length)
            if headers.get('x-file-sha256') != digest or headers.get('x-total-size') != str(size):
                raise TransferError('Remote file changed during download; rerun to restart')
            if len(data) != length:
                raise TransferError('Invalid download range response')
            target.seek(received)
            target.write(data)
            target.flush()
            os.fsync(target.fileno())
            received += length
            record['received'] = received
            state.save()
            print(f'Downloaded {received}/{size} bytes', flush=True)
    if sha_file(part) != digest:
        record['received'] = 0
        state.save()
        raise TransferError('Download checksum mismatch; rerun to restart from zero')
    if overwrite:
        os.replace(part, local)
    else:
        os.link(part, local)  # Atomic no-replace publication, same filesystem.
        part.unlink()
    state.finish(key)
    print(f'Download complete: {size} bytes; SHA-256 {digest}', flush=True)


def status(client, raw_local=None):
    local = local_path(raw_local) if raw_local else Path.cwd() / '_status_'
    state = State(local)
    records = []
    for record in state.data['transfers'].values():
        display = {k: record.get(k) for k in ('direction', 'local', 'remote', 'url', 'received', 'size')}
        if record.get('url') == client.url and record.get('upload_id'):
            try:
                display['server'] = client.json('GET', '/files/upload/' + checked_id(record['upload_id']))
            except HTTPFailure as exc:
                display['server_http_status'] = exc.status
        records.append(display)
    print(json.dumps(records, indent=2) if records else 'No saved transfers.')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--url', default=os.environ.get('ARENA_URL', ''), help='HTTPS origin; defaults to ARENA_URL')
    parser.add_argument('--chunk-size', type=int, default=1024 * 1024, help='bytes, default 1 MiB, maximum 4 MiB')
    parser.add_argument('--retries', type=int, default=8)
    parser.add_argument('--backoff', type=float, default=1, help='initial retry delay in seconds; exponential, capped at 60')
    parser.add_argument('--timeout', type=float, default=150)
    parser.add_argument('--overwrite', action='store_true', help='explicitly permit replacing the destination')
    sub = parser.add_subparsers(dest='command', required=True)
    p = sub.add_parser('put'); p.add_argument('local'); p.add_argument('remote')
    p = sub.add_parser('get'); p.add_argument('remote'); p.add_argument('local')
    p = sub.add_parser('status'); p.add_argument('local', nargs='?')
    args = parser.parse_args()
    token = ''
    try:
        token = os.environ.get('ARENA_TOKEN') or getpass.getpass('Session token (hidden): ')
        client = Client(args.url, token, args.chunk_size, args.retries, args.backoff, args.timeout)
        if args.command == 'put':
            put(client, args.local, args.remote, args.overwrite)
        elif args.command == 'get':
            get(client, args.remote, args.local, args.overwrite)
        else:
            status(client, args.local)
        return 0
    except KeyboardInterrupt:
        print('\nInterrupted. Progress saved; rerun the same command to resume.', file=sys.stderr)
        return 130
    except (TransferError, OSError, ValueError, KeyError, EOFError) as exc:
        # Server bodies are never included in errors (they could echo secrets).
        text = str(exc)
        secret = token
        if secret:
            text = text.replace(secret, '[REDACTED]')
        print('arena-transfer: ' + text, file=sys.stderr)
        return 1


if __name__ == '__main__':
    sys.exit(main())
