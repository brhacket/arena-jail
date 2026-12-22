"""Real HTTP retry/resume tests with dropped replies and a killable CLI process."""
import contextlib
import hashlib
import http.server
import importlib.util
import io
import json
import os
from pathlib import Path
import random
import socket
import ssl
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest.mock import patch
import urllib.error
import urllib.request
import urllib.parse
import uuid

SCRIPT = Path(__file__).with_name('arena-transfer.py').resolve()
spec = importlib.util.spec_from_file_location('arena_transfer', SCRIPT)
transfer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(transfer)


class FakeState:
    def __init__(self):
        self.files, self.uploads, self.keys, self.complete = {}, {}, {}, {}
        self.offsets = []
        self.rng = random.Random(23)
        self.drop_rate, self.failures, self.delay = 0, 0, 0
        self.drops = 0
        self.lock = threading.Lock()


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        self.action()

    def do_POST(self):
        self.action()

    def do_PUT(self):
        self.action()

    def do_DELETE(self):
        self.action()

    def action(self):
        state = self.server.state
        if self.headers.get('Authorization') != 'Bearer test-token':
            self.send_error(401)
            return
        body = self.rfile.read(int(self.headers.get('Content-Length', '0')))
        if state.delay:
            time.sleep(state.delay)
        parsed = urllib.parse.urlsplit(self.path)
        path, query = parsed.path, urllib.parse.parse_qs(parsed.query)
        headers, code, result = {}, 200, {}
        with state.lock:
            if state.failures:
                state.failures -= 1
                code = 503
            elif path == '/files/upload/init':
                incoming = json.loads(body)
                key = self.headers['Idempotency-Key']
                if key not in state.keys:
                    uid = uuid.uuid4().hex
                    state.keys[key] = uid
                    state.uploads[uid] = dict(incoming, data=bytearray())
                result = {'upload_id': state.keys[key]}
            elif path == '/files/download':
                remote = query['path'][0]
                if remote not in state.files:
                    code = 404
                else:
                    data = state.files[remote]
                    offset = int(query.get('offset', ['0'])[0])
                    length = int(query.get('length', [str(len(data)-offset)])[0])
                    headers = {'X-Total-Size': str(len(data)),
                               'X-File-Sha256': hashlib.sha256(data).hexdigest()}
                    result = data[offset:offset+length]
            elif path.startswith('/files/upload/'):
                uid = path.split('/')[3]
                upload = state.uploads.get(uid)
                if path.endswith('/complete') and uid in state.complete:
                    result = state.complete[uid]
                elif not upload:
                    code = 404
                elif path.endswith('/complete'):
                    if hashlib.sha256(upload['data']).hexdigest() != upload['sha256'] or len(upload['data']) != upload['size']:
                        code = 409
                    else:
                        state.files[upload['path']] = bytes(upload['data'])
                        state.complete[uid] = result = {'sha256': upload['sha256']}
                        del state.uploads[uid]
                elif self.command == 'GET':
                    result = {'received_bytes': len(upload['data'])}
                elif self.command == 'DELETE':
                    del state.uploads[uid]
                elif self.command == 'PUT':
                    offset = int(query['offset'][0])
                    if self.headers.get('X-Chunk-Sha256') != hashlib.sha256(body).hexdigest():
                        code = 422
                    elif offset == len(upload['data']):
                        upload['data'].extend(body)
                        state.offsets.append(offset)
                    elif upload['data'][offset:offset+len(body)] != body:
                        code = 409
                    result = {'received_bytes': len(upload['data'])}
            else:
                code = 404
            # Drop AFTER applying an operation: retries must be idempotent even
            # when init/chunk/complete succeeded and the acknowledgement vanished.
            drop = state.rng.random() < state.drop_rate
            if drop:
                state.drops += 1
        if drop:
            with contextlib.suppress(OSError):
                self.connection.shutdown(socket.SHUT_RDWR)
            self.connection.close()
            return
        data = result if isinstance(result, bytes) else json.dumps(result).encode()
        try:
            self.send_response(code)
            for key, value in headers.items():
                self.send_header(key, value)
            self.send_header('Content-Length', str(len(data)))
            self.end_headers()
            self.wfile.write(data)
        except (BrokenPipeError, ConnectionResetError):
            pass


class TransferTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.dir = Path(self.temp.name)
        self.state = FakeState()
        self.server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        self.server.state = self.state
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.addCleanup(self.stop_server)
        self.url = 'http://127.0.0.1:' + str(self.server.server_port)
        self.client = transfer.Client(self.url, 'test-token', chunk_size=16384, retries=15, backoff=.001)
        self.source = self.dir / 'source.bin'
        self.source.write_bytes(random.Random(8).randbytes(512 * 1024))

    def stop_server(self):
        self.server.shutdown()
        self.server.server_close()
        self.thread.join()

    def test_random_dropped_connections_still_match(self):
        self.state.drop_rate = .23
        self.state.failures = 2
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            transfer.put(self.client, str(self.source), 'remote.bin')
            output = self.dir / 'download.bin'
            transfer.get(self.client, 'remote.bin', str(output))
        self.assertEqual(output.read_bytes(), self.source.read_bytes())
        self.assertGreater(self.state.drops, 0)
        self.assertEqual(len(self.state.uploads), 0)
        self.assertFalse((self.dir / transfer.STATE_NAME).exists())
        self.assertEqual(len(self.state.offsets), len(set(self.state.offsets)))

    def test_resume_after_killing_cli_without_resending_prefix(self):
        self.state.delay = .015
        self.source.write_bytes(random.Random(11).randbytes(2 * 1024 * 1024))
        env = dict(os.environ, ARENA_URL=self.url, ARENA_TOKEN='test-token')
        command = [sys.executable, str(SCRIPT), '--chunk-size', '16384', '--backoff', '.001', 'put', str(self.source), 'resume.bin']
        process = subprocess.Popen(command, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
        try:
            deadline = time.monotonic()+10
            checkpoint = 0
            while time.monotonic() < deadline:
                state_path = self.dir / transfer.STATE_NAME
                if state_path.exists():
                    raw_state = state_path.read_text()
                    self.assertNotIn('test-token', raw_state)
                    saved = json.loads(raw_state)
                    records = list(saved['transfers'].values())
                    checkpoint = records[0].get('received', 0) if records else 0
                    if checkpoint >= self.source.stat().st_size//2:
                        break
                time.sleep(.005)
            self.assertGreaterEqual(checkpoint, self.source.stat().st_size//2)
            process.kill()
            process.communicate(timeout=5)
            # Let the final in-flight server write finish; the next status query
            # may legitimately discover one more accepted chunk than the state.
            time.sleep(.04)
            with self.state.lock:
                prefix = len(next(iter(self.state.uploads.values()))['data'])
                before = len(self.state.offsets)
            result = subprocess.run(command, env=env, capture_output=True, timeout=20)
            self.assertEqual(result.returncode, 0, result.stderr.decode())
            self.assertEqual(self.state.files['resume.bin'], self.source.read_bytes())
            self.assertTrue(all(offset >= prefix for offset in self.state.offsets[before:]))
            self.assertNotIn('test-token', result.stdout.decode()+result.stderr.decode())
        finally:
            if process.poll() is None:
                process.kill()
                process.communicate()

    def test_retry_5xx_reset_tls_and_backoff(self):
        self.state.files['file'] = b'hello'
        self.state.failures = 2
        with patch.object(transfer.time, 'sleep') as sleep:
            self.assertEqual(self.client.metadata('file'), (5, hashlib.sha256(b'hello').hexdigest()))
        self.assertEqual([call.args[0] for call in sleep.call_args_list], [.001, .002])
        real = self.client.opener.open
        with patch.object(self.client.opener, 'open', side_effect=[ConnectionResetError(), urllib.error.URLError(ssl.SSLError('TLS failure')), real(urllib.request.Request(self.url+'/files/download?path=file&length=0', headers={'Authorization':'Bearer test-token'}))]), patch.object(transfer.time, 'sleep'):
            self.assertEqual(self.client.metadata('file')[0], 5)

    def test_only_explicit_incomplete_body_errors_are_retried(self):
        self.state.files['file'] = b'hello'
        for marker, expected in [('chunk_body_incomplete', 2), ('', 1)]:
            with self.subTest(marker=marker):
                headers = {'X-Arena-Error': marker}
                error = urllib.error.HTTPError(self.url, 400, 'bad request', headers, io.BytesIO(b'incomplete'))
                with patch.object(self.client.opener, 'open', side_effect=[error, transfer.TransferError('retry reached')]) as opened, patch.object(transfer.time, 'sleep'):
                    with self.assertRaises(transfer.TransferError):
                        self.client.request('PUT', '/files/upload/' + 'a'*32 + '?offset=0', b'hello')
                    self.assertEqual(opened.call_count, expected)

    def test_conflict_queries_committed_offset_and_finishes(self):
        real = self.client.request
        injected = False
        def request(method, path, *args, **kwargs):
            nonlocal injected
            result = real(method, path, *args, **kwargs)
            if method == 'PUT' and not injected:
                injected = True
                raise transfer.HTTPFailure(409)
            return result
        with patch.object(self.client, 'request', side_effect=request), contextlib.redirect_stdout(io.StringIO()):
            transfer.put(self.client, str(self.source), 'file')
        self.assertTrue(injected)
        self.assertEqual(self.state.files['file'], self.source.read_bytes())

    def test_nonadvancing_conflict_stops_and_retains_checkpoint(self):
        real = self.client.request
        def request(method, path, *args, **kwargs):
            if method == 'PUT':
                raise transfer.HTTPFailure(409)
            return real(method, path, *args, **kwargs)
        with patch.object(self.client, 'request', side_effect=request), contextlib.redirect_stdout(io.StringIO()):
            with self.assertRaisesRegex(transfer.TransferError, 'offset conflict'):
                transfer.put(self.client, str(self.source), 'file')
        self.assertTrue((self.source.parent / transfer.STATE_NAME).exists())
        self.assertEqual(len(self.state.uploads), 1)
        self.assertEqual(bytes(next(iter(self.state.uploads.values()))['data']), b'')

    def test_incomplete_body_retries_are_bounded(self):
        def fail(*args, **kwargs):
            raise urllib.error.HTTPError(self.url, 400, 'bad request',
                                         {'X-Arena-Error': 'chunk_body_incomplete'}, io.BytesIO())
        self.client.retries = 2
        with patch.object(self.client.opener, 'open', side_effect=fail) as opened, patch.object(transfer.time, 'sleep'):
            with self.assertRaisesRegex(transfer.TransferError, 'after retries'):
                self.client.request('PUT', '/files/upload/' + 'a'*32 + '?offset=0', b'hello')
        self.assertEqual(opened.call_count, 3)

    def test_auth_not_retried_redirect_not_followed_and_token_not_saved(self):
        bad = transfer.Client(self.url, 'wrong', backoff=0)
        with patch.object(transfer.time, 'sleep') as sleep, self.assertRaises(transfer.HTTPFailure):
            bad.metadata('file')
        sleep.assert_not_called()
        redirect = transfer.NoRedirect()
        self.assertIsNone(redirect.redirect_request(None, None, 302, '', {}, 'https://elsewhere.invalid'))
        with contextlib.redirect_stdout(io.StringIO()):
            transfer.put(self.client, str(self.source), 'file')
        self.assertNotIn('test-token', ''.join(p.read_text(errors='ignore') for p in self.dir.glob('*.json')))


if __name__ == '__main__':
    unittest.main()
