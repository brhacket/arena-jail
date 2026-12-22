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
 if os.environ.get('TS_OFF'): sys.exit(1)
 print(json.dumps({{'BackendState':'Running','Self':{{'DNSName':'test.tail123.ts.net.'}}}}))
elif sys.argv[1:]==['serve','status','--json']:
 print(os.environ['CONFIG'])
else:
 if os.environ.get('DENY_TS') and not os.environ.get('MOCK_PRIVILEGED'):
  print('Access denied: serve config denied');sys.exit(1)
 (root/'mode').write_text(sys.argv[1])
 (root/'ts-pid').write_text(str(os.getpid()))
 while True: time.sleep(1)
''')
        self.script('arena-jail', f'''#!{sys.executable}
import http.server,os,pathlib,sys
if '--help' in sys.argv:
 print('--public-url --gui');sys.exit(0)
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
        return ['sh', str(SCRIPT)] + (['--mode', mode] if mode else []) + ['--dir', str(self.root), '--port', self.port]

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

    def run_session(self, mode=None, extra=None):
        process = subprocess.Popen(self.command(mode)+(extra or []), env=self.env, stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, start_new_session=True)
        try:
            deadline = time.monotonic()+10
            while not (self.root/'mode').exists() and time.monotonic()<deadline:
                if process.poll() is not None:
                    self.fail(str(process.communicate()))
                time.sleep(.05)
            self.assertTrue((self.root/'mode').exists())
            pid = int((self.root/'jail-pid').read_text())
            ts_pid = int((self.root/'ts-pid').read_text())
            process.send_signal(signal.SIGTERM)
            process.communicate(timeout=5)
            with self.assertRaises(ProcessLookupError): os.kill(pid, 0)
            with self.assertRaises(ProcessLookupError): os.kill(ts_pid, 0)
        finally:
            if process.poll() is None:
                os.killpg(process.pid, signal.SIGKILL)
                process.communicate()

    def test_auto_prefers_logged_in_tailscale(self):
        self.run_session()
        self.assertEqual((self.root/'mode').read_text(), 'funnel')

    def test_stale_funnel_flag_is_safe(self):
        self.env['CONFIG'] = json.dumps({'AllowFunnel': {'test.tail123.ts.net:443': True}})
        self.run_session('funnel')

    def test_unrelated_funnel_flag_refused(self):
        self.env['CONFIG'] = json.dumps({'AllowFunnel': {'another.tail123.ts.net:443': True}})
        result = subprocess.run(self.command('funnel'), env=self.env, capture_output=True, timeout=5)
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse((self.root/'jail-pid').exists())

    def test_permission_retry_elevates_proxy_only(self):
        self.env['DENY_TS']='1'
        self.script('sudo', f'''#!{sys.executable}
import os,pathlib,sys
args=sys.argv[1:]
root=pathlib.Path(os.environ['TEST_ROOT'])
with (root/'sudo-log').open('a') as f: f.write(' '.join(args)+'\\n')
if args==['-n','-v']:sys.exit(0)
assert args[:2]==['-n','tailscale'], args
os.environ['MOCK_PRIVILEGED']='1'
os.execvp(args[1],args[1:])
''')
        self.run_session('funnel')
        log=(self.root/'sudo-log').read_text()
        self.assertIn('-n tailscale funnel',log)
        self.assertNotIn('arena-jail',log)
        self.assertNotIn('operator',log)

    def test_auto_falls_back_without_tailscale_login(self):
        self.env['TS_OFF']='1'
        # Cloudflare is managed by the Go binary; verify the launcher delegates
        # the complete foreground session rather than starting a second service.
        self.script('arena-jail', '#!/bin/sh\nprintf "%s\\n" "$@" > "$TEST_ROOT/args"\n')
        result=subprocess.run(self.command('auto'),env=self.env,capture_output=True,timeout=5)
        self.assertEqual(result.returncode,0,result.stderr)
        self.assertIn('cloudflared',(self.root/'args').read_text())

    def test_zero_flags_uses_current_folder(self):
        self.env['TS_OFF']='1'
        self.script('arena-jail', f'''#!{sys.executable}
import json,os,pathlib,sys
(pathlib.Path(os.environ['TEST_ROOT'])/'args').write_text(json.dumps(sys.argv[1:]))
''')
        result=subprocess.run(['sh', str(SCRIPT)], cwd=self.root, env=self.env,
                              capture_output=True, timeout=5)
        self.assertEqual(result.returncode,0,result.stderr)
        args=json.loads((self.root/'args').read_text())
        self.assertEqual(args[args.index('--dir')+1],str(self.root))
        self.assertEqual(args[args.index('--tunnel')+1],'cloudflared')

    def test_failed_privileged_proxy_closes_jail(self):
        self.env['DENY_TS']='1'
        self.script('sudo', '#!/bin/sh\n[ "$*" = "-n -v" ] && exit 0\necho denied >&2\nexit 1\n')
        result=subprocess.run(self.command('funnel'),env=self.env,capture_output=True,timeout=8)
        self.assertNotEqual(result.returncode,0)
        pid=int((self.root/'jail-pid').read_text())
        with self.assertRaises(ProcessLookupError): os.kill(pid,0)

    def test_gui_flag_passed_without_host_display(self):
        # Probe is a host dependency check, unrelated to the runtime graphics
        # environment. Keep tests independent of host Mesa installation.
        self.script('python3', f'''#!{sys.executable}
import os,sys
if len(sys.argv)>2 and '__arena_mesa_probe__' in sys.argv[2]:sys.exit(0)
os.execv(sys.executable,[sys.executable]+sys.argv[1:])
''')
        self.env['TS_OFF']='1'
        self.env['DISPLAY']='HOST_DISPLAY_MUST_NOT_BE_BOUND'
        self.script('Xvfb','#!/bin/sh\nexit 0\n')
        self.script('import','#!/bin/sh\nexit 0\n')
        self.script('arena-jail', '#!/bin/sh\nif [ "$1" = "--help" ]; then echo "--gui --public-url"; exit 0; fi\nprintf "%s\\n" "$@" > "$TEST_ROOT/args"\n')
        result=subprocess.run(self.command('auto')+['--gui', '--allow-network'],env=self.env,capture_output=True,timeout=5)
        self.assertEqual(result.returncode,0,result.stderr)
        args=(self.root/'args').read_text()
        self.assertIn('--gui',args)
        self.assertIn('--allow-network',args)
        self.assertNotIn('HOST_DISPLAY',args)

    def test_network_flag_forwarded_to_funnel_and_default_off(self):
        self.run_session('funnel', ['--allow-network'])
        self.assertIn('--allow-network', (self.root/'args').read_text().split())
        (self.root/'mode').unlink()
        self.run_session('funnel')
        self.assertNotIn('--allow-network', (self.root/'args').read_text().split())

    def test_network_flag_forwarded_for_direct_modes(self):
        self.script('arena-jail', '#!/bin/sh\nprintf "%s\\n" "$@" > "$TEST_ROOT/args"\n')
        for mode in ('local', 'cloudflared'):
            with self.subTest(mode=mode):
                result = subprocess.run(self.command(mode)+['--allow-network'], env=self.env, capture_output=True, timeout=5)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn('--allow-network', (self.root/'args').read_text().split())

    def test_account_creation_requires_explicit_account(self):
        result = subprocess.run(self.command()+['--create-user'], env=self.env,
                                capture_output=True, timeout=5)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(b'requires --as-user', result.stderr)


if __name__ == '__main__':
    unittest.main()
