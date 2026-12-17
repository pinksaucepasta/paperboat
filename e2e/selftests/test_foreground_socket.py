"""start_daemon waits on the socket `pb daemon --foreground` serves; the shell it sends runs here for real."""
import os
import pathlib
import socket
import subprocess
import tempfile
import unittest
from unittest import mock

from e2e.platforms import base, container


class Box(container.ContainerDevice):
    """The container is a directory: commands run in this shell with its environment, the daemon is a bound socket."""

    def __init__(self, env, path):
        self.env, self.path, self.server = env, path, None
        self.pb_path, self.container = '/usr/local/bin/pb', 'box'

    def sh(self, script, timeout=60, **kwargs):
        done = subprocess.run(['sh', '-c', script], env=self.env, capture_output=True, text=True, check=False)
        return base.Result(done.returncode, done.stdout, done.stderr)

    def daemon_running(self):
        return False

    def _docker(self, command, timeout=60, input=None):
        self.path.parent.mkdir(parents=True, exist_ok=True)
        self.server = socket.socket(socket.AF_UNIX)
        self.server.bind(str(self.path))
        return base.Result(0, '', '')


class ForegroundSocket(unittest.TestCase):
    def start(self, env, relative):
        with tempfile.TemporaryDirectory(dir='/tmp') as root:  # a unix socket path must stay short
            root = pathlib.Path(root)
            box = Box({'PATH': '/usr/bin:/bin', **{key: str(root / value) for key, value in env.items()}},
                      root / relative)
            with mock.patch.multiple(container, DAEMON_EXIT=str(root / 'exit'), DAEMON_PID=str(root / 'pid'),
                                     DAEMON_LOG=str(root / 'log'), HOST_SOCKET=f's={root / "run/hostd.sock"}; '):
                try:
                    return box.start_daemon(timeout=3).code
                finally:
                    if box.server:
                        box.server.close()

    def test_serving_is_the_socket_of_the_host_child(self):
        self.assertEqual(self.start({'HOME': 'h'}, 'run/hostd.sock'), 0)

    def test_a_socket_somewhere_else_is_not_serving(self):
        self.assertEqual(self.start({'HOME': 'h'}, 'run/other.sock'), 124)

    def test_the_socket_is_where_the_host_child_puts_it(self):
        # cli/internal/daemoncmd/host_child.go: statedir.RuntimeDir() (Base()/user/runtime) + hostd/hostd.sock, system
        # layout; hostd serves it as hostd.sock.<pid> and the shared hostdproto.HandoverPath (cc93b97637)
        self.assertEqual(container.HOST_SOCKET_PATH, '/var/lib/paperboat/user/runtime/hostd/hostd.sock.handover')
        self.assertIn('func HandoverPath(socket string) string { return socket + ".handover" }',
                      (pathlib.Path(__file__).resolve().parents[2] / 'cli/internal/hostruntime/hostdproto/handover.go').read_text())

    @unittest.skipUnless(os.path.isdir('/proc/self'), 'reads /proc')
    def test_foreground_pids_names_a_foreground_daemon(self):
        with tempfile.TemporaryDirectory() as folder:
            with open(os.path.join(folder, 'daemon'), 'w') as script:
                script.write('sleep 30; true\n')
            # argv: sh daemon --foreground, which is where `pb daemon --foreground` has its words
            fake = subprocess.Popen(['sh', 'daemon', '--foreground'], cwd=folder, start_new_session=True)
            try:
                box = Box({'PATH': '/usr/bin:/bin'}, pathlib.Path(folder) / 'run' / 'hostd.sock')
                for _ in range(50):
                    if fake.pid in box.foreground_pids():
                        break
                self.assertIn(fake.pid, box.foreground_pids())
            finally:
                os.killpg(fake.pid, 9)
                fake.wait(timeout=30)


if __name__ == '__main__':
    unittest.main()
