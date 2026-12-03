"""LinuxDevice.serve_http (also the macOS fixture web server) against a local shell: it starts, and a python3 that dies
or never answers fails fast with the reason in the error."""
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import time
import unittest
from unittest import mock

from e2e.core import verdict as V
from e2e.platforms import base, linux


def device(directory):
    one = linux.LinuxDevice.__new__(linux.LinuxDevice)
    one._workdir, one._servers, one.label = str(directory), {}, 'fake-host'

    def sh(script, timeout=60, input=None, env=None):
        done = subprocess.run(['bash', '-c', script], capture_output=True, text=True, timeout=timeout)
        return base.Result(done.returncode, done.stdout, done.stderr)

    one.sh = sh
    one.write = lambda path, data: Path(path).write_bytes(data)
    return one


class ServeHttp(unittest.TestCase):
    def setUp(self):
        self.directory = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.directory, True)

    def test_a_server_that_starts_returns_its_port(self):
        one = device(self.directory)
        port = one.serve_http('hello')
        self.addCleanup(one.sh, f'kill "$(cat {one._servers[port]}/pid)"')
        self.assertGreater(port, 0)

    def test_the_server_never_looks_its_own_address_up_by_name(self):
        # HTTPServer.server_bind calls socket.getfqdn(): a slow reverse lookup (macOS runners) kept the port file away 30 s
        (self.directory / 'sitecustomize.py').write_text('import socket\n'
                                                         'socket.getfqdn = lambda *a: (_ for _ in ()).throw(AssertionError("getfqdn"))\n')
        one = device(self.directory)
        with mock.patch.dict(os.environ, {'PYTHONPATH': str(self.directory)}):
            port = one.serve_http('hello')
        self.addCleanup(one.sh, f'kill "$(cat {one._servers[port]}/pid)"')
        self.assertGreater(port, 0)

    def test_a_python_that_dies_fails_at_once_and_the_error_says_so(self):
        bin_dir = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, bin_dir, True)
        (bin_dir / 'python3').write_text('#!/bin/sh\necho "no developer tools" >&2\nexit 1\n')
        (bin_dir / 'python3').chmod(0o755)
        started = time.monotonic()
        with mock.patch.dict(os.environ, {'PATH': f'{bin_dir}:{os.environ["PATH"]}'}), self.assertRaises(V.SetupError) as raised:
            device(self.directory).serve_http('hello')
        self.assertLess(time.monotonic() - started, 10)
        self.assertIn('no developer tools', str(raised.exception))
        self.assertIn(str(bin_dir / 'python3'), str(raised.exception))


if __name__ == '__main__':
    unittest.main()
