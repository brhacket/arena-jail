"""Offline launcher tests. All privileged/tunnel commands are stand-ins."""
import json
import os
from pathlib import Path
import signal
import socket
import subprocess
import sys
import tempfile
import time
import unittest

SCRIPT = Path(__file__).with_name('connect.sh').resolve()


class ConnectTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.tools = self.root / 'bin'
        self.tools.mkdir()
        self.env = dict(os.environ, PATH=str(self.tools)+':'+os.environ['PATH'],
                        TEST_ROOT=str(self.root), CONFIG='{}')
        self.script('id', '#!/bin/sh\necho 1000\n')
        self.script('bwrap', '#!/bin/sh\nexit 0\n')
        self.script('sudo', '#!/bin/sh\nexit 98\n')
        self.script('tailscale', f'''#!{sys.executable}
import json,os,pathlib,sys,time
root=pathlib.Path(os.environ['TEST_ROOT'])
if sys.argv[1:]==['status','--json']:
 print(json.dumps({{'BackendState':'Running','Self':{{'DNSName':'test.tail123.ts.net.'}}}}))
elif sys.argv[1:]==['serve','status','--json']:
 print(os.environ['CONFIG'])
else:
 (root/'mode').write_text(sys.argv[1])
 (root/'ts-pid').write_text(str(os.getpid()))
 while True: time.sleep(1)
''')
        self.script('arena-jail', f'''#!{sys.executable}
import http.server,os,pathlib,sys
if '--help' in sys.argv:
 print('--public-url');sys.exit(0)
root=pathlib.Path(os.environ['TEST_ROOT'])
(root/'args').write_text(' '.join(sys.argv[1:]))
(root/'jail-pid').write_text(str(os.getpid()))
class Handler(http.server.BaseHTTPRequestHandler):
 def do_GET(self): self.send_response(401);self.end_headers()
 def log_message(self,*args): pass
port=int(sys.argv[sys.argv.index('--port')+1])
http.server.HTTPServer(('127.0.0.1',port),Handler).serve_forever()
''')
        with socket.socket() as sock:
            sock.bind(('127.0.0.1', 0))
            self.port = str(sock.getsockname()[1])

    def script(self, name, text):
        path = self.tools / name
        path.write_text(text)
        path.chmod(0o755)

    def command(self, mode='tailscale'):
        return ['sh', str(SCRIPT), '--mode', mode, '--dir', str(self.root), '--port', self.port]

    def test_existing_config_left_alone(self):
        self.env['CONFIG'] = json.dumps({'TCP': {'443': {}}})
        result = subprocess.run(self.command(), env=self.env, capture_output=True, timeout=5)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(b'Existing configuration left unchanged', result.stderr)
        self.assertFalse((self.root / 'jail-pid').exists())

    def test_private_and_funnel_cleanup(self):
        for mode in ('tailscale', 'funnel'):
            with self.subTest(mode=mode):
                (self.root / 'mode').unlink(missing_ok=True)
                process = subprocess.Popen(self.command(mode), env=self.env, stdout=subprocess.PIPE,
                                           stderr=subprocess.PIPE, start_new_session=True)
                try:
                    deadline = time.monotonic() + 8
                    while not (self.root / 'mode').exists() and time.monotonic() < deadline:
                        if process.poll() is not None:
                            self.fail(str(process.communicate()))
                        time.sleep(.05)
                    self.assertTrue((self.root / 'mode').exists())
                    expected = 'serve' if mode == 'tailscale' else 'funnel'
                    self.assertEqual((self.root / 'mode').read_text(), expected)
                    self.assertIn('--public-url https://test.tail123.ts.net', (self.root / 'args').read_text())
                    children = [int((self.root / name).read_text()) for name in ('jail-pid', 'ts-pid')]
                    process.send_signal(signal.SIGTERM)
                    process.communicate(timeout=5)
                    for pid in children:
                        with self.assertRaises(ProcessLookupError):
                            os.kill(pid, 0)
                finally:
                    if process.poll() is None:
                        os.killpg(process.pid, signal.SIGKILL)
                        process.communicate()

    def test_account_creation_requires_explicit_account(self):
        result = subprocess.run(self.command()+['--create-user'], env=self.env,
                                capture_output=True, timeout=5)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(b'requires --as-user', result.stderr)


if __name__ == '__main__':
    unittest.main()
