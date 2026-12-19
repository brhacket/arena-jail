"""Diagnostics must not forward or print credentials, including on redirects."""
import contextlib
import importlib.util
import io
from pathlib import Path
import unittest
from unittest.mock import patch
import urllib.error

spec = importlib.util.spec_from_file_location('check_connection', Path(__file__).with_name('check-connection.py'))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)


class CheckTests(unittest.TestCase):
    def run_probe(self, code, execute=False):
        output = io.StringIO()
        argv = ['check-connection.py', 'https://example.ts.net'] + (['--exec'] if execute else [])
        error = urllib.error.HTTPError('https://example.ts.net', code, 'failure', {}, None)
        with patch('sys.argv', argv), patch.object(module.getpass, 'getpass', return_value='secret-token'), \
                patch.object(module.urllib.request.OpenerDirector, 'open', side_effect=error), \
                contextlib.redirect_stdout(output), contextlib.redirect_stderr(output):
            result = module.main()
        self.assertNotIn('secret-token', output.getvalue())
        return result

    def test_unauthenticated_reachability(self):
        self.assertEqual(self.run_probe(401), 0)

    def test_bad_token(self):
        self.assertEqual(self.run_probe(401, execute=True), 1)

    def test_redirect_does_not_succeed(self):
        self.assertEqual(self.run_probe(302, execute=True), 1)

    def test_disallowed_origin(self):
        with patch('sys.argv', ['check-connection.py', 'http://public.example']), \
                contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
            module.main()


if __name__ == '__main__':
    unittest.main()
