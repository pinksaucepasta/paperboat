"""start_daemon waits for the line `pb daemon --foreground` prints when hostd serves; the shell it sends runs here for real.

The probe used to wait for a socket `hostd/hostd.sock`, which the product has not bound since the generation handover
(cc93b97637, 12-14: hostd.sock.<pid> and hostd.sock.handover): every container pair then timed out after 330 s
(golden 2026-12-17, exit 124 in all `-box` cells) while the log said `pb daemon hostd ready`."""
import os
import pathlib
import subprocess
import tempfile
import unittest
from unittest import mock

from e2e.platforms import base, container

ROOT = pathlib.Path(__file__).resolve().parents[2]


class Box(container.ContainerDevice):
    """The container is a directory: commands run in this shell with its environment, the daemon is a line in its log."""

    def __init__(self, env, log, line, exit_file=None, exit_code=None):
        self.env, self.log, self.line, self.exit_file, self.exit_code = env, log, line, exit_file, exit_code
        self.pb_path, self.container = '/usr/local/bin/pb', 'box'

    def sh(self, script, timeout=60, **kwargs):
        done = subprocess.run(['sh', '-c', script], env=self.env, capture_output=True, text=True, check=False)
        return base.Result(done.returncode, done.stdout, done.stderr)

    def daemon_running(self):
        return False

    def _docker(self, command, timeout=60, input=None):
        if self.line:
            with open(self.log, 'a') as log:
                log.write(self.line + '\n')
        if self.exit_code is not None:
            self.exit_file.write_text(str(self.exit_code))
        return base.Result(0, '', '')


class ForegroundServing(unittest.TestCase):
    def start(self, line, before='', exit_code=None):
        with tempfile.TemporaryDirectory(dir='/tmp') as root:
            root = pathlib.Path(root)
            (root / 'log').write_text(before)
            box = Box({'PATH': '/usr/bin:/bin'}, root / 'log', line, root / 'exit', exit_code)
            with mock.patch.multiple(container, DAEMON_EXIT=str(root / 'exit'), DAEMON_PID=str(root / 'pid'), DAEMON_LOG=str(root / 'log')):
                with mock.patch('time.sleep'), mock.patch('time.monotonic', side_effect=iter(range(0, 100))):
                    return box.start_daemon(timeout=3).code

    def test_serving_is_the_line_hostd_prints_when_it_is_ready(self):
        self.assertEqual(self.start(container.SERVING_LINE), 0)

    def test_a_log_without_the_line_is_not_serving(self):
        self.assertEqual(self.start('pb daemon starting'), 124)

    def test_the_line_of_an_earlier_start_is_not_serving(self):
        self.assertEqual(self.start('', before=container.SERVING_LINE + '\n'), 124)

    def test_the_daemon_exiting_is_its_exit_code(self):
        self.assertEqual(self.start('', exit_code=3), 3)

    def test_the_line_is_the_one_the_product_prints(self):
        source = (ROOT / 'cli/internal/hostruntimecmd/worker_unix.go').read_text()
        self.assertIn('Fprintln(output, "%s")' % container.SERVING_LINE, source)

    @unittest.skipUnless(os.path.isdir('/proc/self'), 'reads /proc')
    def test_foreground_pids_names_a_foreground_daemon(self):
        with tempfile.TemporaryDirectory() as folder:
            with open(os.path.join(folder, 'daemon'), 'w') as script:
                script.write('sleep 30; true\n')
            # argv: sh daemon --foreground, which is where `pb daemon --foreground` has its words
            fake = subprocess.Popen(['sh', 'daemon', '--foreground'], cwd=folder, start_new_session=True)
            try:
                box = Box({'PATH': '/usr/bin:/bin'}, pathlib.Path(folder) / 'log', '')
                for _ in range(50):
                    if fake.pid in box.foreground_pids():
                        break
                self.assertIn(fake.pid, box.foreground_pids())
            finally:
                os.killpg(fake.pid, 9)
                fake.wait(timeout=30)


if __name__ == '__main__':
    unittest.main()
