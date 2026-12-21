"""Offline installer tests: no network, package installation, or root required."""
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import unittest

SCRIPT = Path(__file__).with_name('install.sh').resolve()


class InstallerTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.tools = self.root / 'tools'
        self.tools.mkdir()
        self.dest = self.root / 'installed'
        self.dest.mkdir()
        self.fixtures = self.root / 'fixtures'
        self.fixtures.mkdir()
        # Never exercise a real system package manager in these tests.
        for name in ('bwrap', 'git', 'go', 'sudo', 'dnf', 'apt-get', 'pacman'):
            self.executable(self.tools / name, '#!/bin/sh\nexit 99\n')
        self.executable(self.tools / 'uname', '#!/bin/sh\ncase "$1" in -s) echo Linux;; -m) echo x86_64;; esac\n')
        self.executable(self.tools / 'curl', f'''#!{sys.executable}
import os, pathlib, shutil, sys
args=sys.argv[1:]
url=next(a for a in args if a.startswith('https://'))
name = 'release.json' if '/repos/brhacket/' in url else 'cloud.json' if '/repos/cloudflare/' in url else url.rsplit('/',1)[1]
source=pathlib.Path(os.environ['FIXTURES'])/name
if not source.exists(): sys.exit(22)
target=pathlib.Path(args[args.index('-o')+1])
assert '--proto' in args and args[args.index('--proto')+1]=='=https'
assert '--proto-redir' in args and args[args.index('--proto-redir')+1]=='=https'
if name==os.environ.get('FAIL_ASSET'):
 counter=pathlib.Path(os.environ['FIXTURES'])/'attempts'
 n=int(counter.read_text())+1 if counter.exists() else 1
 counter.write_text(str(n))
 if n<=int(os.environ.get('FAIL_COUNT','1')):
  target.write_bytes(b'CORRUPTED PARTIAL DOWNLOAD')
  print(os.environ.get('FAIL_HTTP','000'),end='')
  sys.exit(int(os.environ.get('FAIL_EXIT','35')))
shutil.copyfile(source,target)

''')
        self.executable(self.tools / 'sleep', '#!/bin/sh\nexit 0\n')
        self.env = dict(os.environ, PATH=str(self.tools)+':'+os.environ['PATH'],
                        INSTALL_DIR=str(self.dest), FIXTURES=str(self.fixtures),
                        ARENA_VERSION='latest')
        (self.fixtures / 'release.json').write_text(json.dumps({'tag_name': 'v0.1.0'}))
        executable = b'#!/bin/sh\necho arena-jail-test\n'
        archive = self.fixtures / 'arena-jail_linux_amd64.tar.gz'
        with tarfile.open(archive, 'w:gz') as tf:
            info = tarfile.TarInfo('arena-jail')
            info.mode = 0o755
            info.size = len(executable)
            tf.addfile(info, io.BytesIO(executable))
        (self.fixtures / 'SHA256SUMS').write_text(
            hashlib.sha256(archive.read_bytes()).hexdigest()+'  '+archive.name+'\n')
        cloud = b'#!/bin/sh\necho cloudflared-test\n'
        (self.fixtures / 'cloudflared-linux-amd64').write_bytes(cloud)
        (self.fixtures / 'cloud.json').write_text(json.dumps({
            'tag_name': '2026.1.0', 'assets': [{
                'name': 'cloudflared-linux-amd64',
                'digest': 'sha256:'+hashlib.sha256(cloud).hexdigest(),
            }],
        }))

    @staticmethod
    def executable(path, text):
        path.write_text(text)
        path.chmod(0o755)

    def run_installer(self):
        return subprocess.run(['sh', str(SCRIPT)], env=self.env, capture_output=True,
                              text=True, timeout=10)

    def test_binary_install_without_git_or_go(self):
        result = self.run_installer()
        self.assertEqual(result.returncode, 0, result.stdout+result.stderr)
        for name in ('arena-jail', 'cloudflared'):
            self.assertTrue(os.access(self.dest / name, os.X_OK))
        self.assertIn('No repository checkout or Go compiler needed', result.stdout)

    def add_helper_assets(self):
        (self.fixtures/'release.json').write_text(json.dumps({'tag_name':'v0.4.1'}))
        with (self.fixtures/'SHA256SUMS').open('a') as sums:
            for name in ('arena-connect.sh','arena-check-connection.py'):
                content=b'#!/bin/sh\necho verified-helper\n'
                (self.fixtures/name).write_bytes(content)
                sums.write(hashlib.sha256(content).hexdigest()+'  '+name+'\n')

    def test_internal_tls_reset_on_second_helper_retries_cleanly(self):
        self.add_helper_assets()
        self.env.update(FAIL_ASSET='arena-check-connection.py',FAIL_COUNT='2',FAIL_EXIT='35')
        result=self.run_installer()
        self.assertEqual(result.returncode,0,result.stdout+result.stderr)
        self.assertEqual((self.fixtures/'attempts').read_text(),'3')
        self.assertIn('retrying in 2s',result.stderr)
        self.assertIn('retrying in 4s',result.stderr)
        self.assertEqual((self.dest/'arena-check-connection').read_bytes(),(self.fixtures/'arena-check-connection.py').read_bytes())

    def test_internal_reset_exhaustion_preserves_existing_executables(self):
        self.add_helper_assets()
        for name in ('arena-jail','arena-connect','arena-check-connection','jail-arena'):
            (self.dest/name).write_text('existing executable')
        self.env.update(FAIL_ASSET='arena-check-connection.py',FAIL_COUNT='99',FAIL_EXIT='56')
        result=self.run_installer()
        self.assertNotEqual(result.returncode,0)
        self.assertEqual((self.fixtures/'attempts').read_text(),'6')
        for name in ('arena-jail','arena-connect','arena-check-connection','jail-arena'):
            self.assertEqual((self.dest/name).read_text(),'existing executable')
        self.assertIn('arena-check-connection.py',result.stderr)

    def test_http_503_retries_but_404_fails_fast(self):
        for code,expected_attempts,success in [('503','3',True),('404','1',False)]:
            with self.subTest(http=code):
                (self.fixtures/'attempts').unlink(missing_ok=True)
                self.env.update(FAIL_ASSET='SHA256SUMS',FAIL_COUNT='2',FAIL_EXIT='22',FAIL_HTTP=code)
                result=self.run_installer()
                self.assertEqual(result.returncode==0,success,result.stderr)
                self.assertEqual((self.fixtures/'attempts').read_text(),expected_attempts)

    def test_cloudflared_binary_reset_retries(self):
        self.env.update(FAIL_ASSET='cloudflared-linux-amd64',FAIL_COUNT='1',FAIL_EXIT='35')
        result=self.run_installer()
        self.assertEqual(result.returncode,0,result.stderr)
        self.assertEqual((self.fixtures/'attempts').read_text(),'2')
        self.assertTrue(os.access(self.dest/'cloudflared',os.X_OK))

    def test_pinned_release_reuses_cloudflared(self):
        self.env['ARENA_VERSION'] = 'v0.1.0'
        self.executable(self.dest / 'cloudflared', '#!/bin/sh\necho existing\n')
        (self.fixtures / 'cloud.json').unlink()
        result = self.run_installer()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('existing', (self.dest / 'cloudflared').read_text())

    def test_checksum_mismatch_aborts_before_install(self):
        with (self.fixtures / 'arena-jail_linux_amd64.tar.gz').open('ab') as f:
            f.write(b'tampered')
        result = self.run_installer()
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse((self.dest / 'arena-jail').exists())

    def test_missing_release_is_clear(self):
        (self.fixtures / 'release.json').unlink()
        result = self.run_installer()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('No published release available', result.stderr)
        self.assertEqual(list(self.dest.iterdir()), [])

    def test_cloudflared_requires_digest(self):
        (self.fixtures / 'cloud.json').write_text(json.dumps({
            'tag_name': '2026.1.0', 'assets': [{'name': 'cloudflared-linux-amd64'}],
        }))
        result = self.run_installer()
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse((self.dest / 'arena-jail').exists())

    def test_new_release_installs_verified_launchers(self):
        (self.fixtures / 'release.json').write_text(json.dumps({'tag_name': 'v0.2.0'}))
        with (self.fixtures / 'SHA256SUMS').open('a') as sums:
            for asset in ('arena-connect.sh', 'arena-check-connection.py'):
                content = b'#!/bin/sh\nexit 0\n'
                (self.fixtures / asset).write_bytes(content)
                sums.write(hashlib.sha256(content).hexdigest()+'  '+asset+'\n')
        result = self.run_installer()
        self.assertEqual(result.returncode, 0, result.stdout+result.stderr)
        for name in ('arena-connect', 'arena-check-connection', 'jail-arena'):
            self.assertTrue(os.access(self.dest / name, os.X_OK))

    def test_transfer_client_is_installed_only_after_checksum_verification(self):
        (self.fixtures/'release.json').write_text(json.dumps({'tag_name':'v0.5.0'}))
        with (self.fixtures/'SHA256SUMS').open('a') as sums:
            for name in ('arena-connect.sh','arena-check-connection.py','arena-transfer.py'):
                data=b'#!/usr/bin/env python3\n'
                (self.fixtures/name).write_bytes(data)
                sums.write(hashlib.sha256(data).hexdigest()+'  '+name+'\n')
        result=self.run_installer()
        self.assertEqual(result.returncode,0,result.stderr)
        self.assertTrue(os.access(self.dest/'arena-transfer',os.X_OK))
        (self.dest/'arena-transfer').unlink()
        (self.fixtures/'arena-transfer.py').write_text('tampered')
        result=self.run_installer()
        self.assertNotEqual(result.returncode,0)
        self.assertFalse((self.dest/'arena-transfer').exists())

    def test_script_checksum_mismatch_prevents_install(self):
        (self.fixtures / 'release.json').write_text(json.dumps({'tag_name': 'v0.2.0'}))
        (self.fixtures / 'arena-connect.sh').write_text('tampered')
        with (self.fixtures / 'SHA256SUMS').open('a') as sums:
            sums.write('0'*64+'  arena-connect.sh\n')
        result = self.run_installer()
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse((self.dest / 'arena-jail').exists())


if __name__ == '__main__':
    unittest.main()
