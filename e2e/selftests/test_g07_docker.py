"""G-07's second send passes only if the very daemon that served the first one is still the one there is."""
import os
import subprocess
import tempfile
import time
import types
import unittest
from unittest import mock

from e2e.platforms.base import Result
from e2e.suites.golden import g07_docker as g07


class SendDaemon(unittest.TestCase):
    def problems(self, first, now):
        failures = []
        t = types.SimpleNamespace(check=lambda ok, why: None if ok else failures.append(why))
        with mock.patch.object(g07, 'send_daemons', lambda box: now):
            g07.same_send_daemon(t, None, first)
        return failures

    def test_only_the_same_pid_with_the_same_start_time_passes(self):
        self.assertEqual(self.problems((41, 900), [(41, 900)]), [])
        replaced = {'a new process': [(57, 1200)], 'a reused pid': [(41, 1200)], 'none left': [],
                    'a second one beside it': [(41, 900), (57, 1200)]}
        for what, now in replaced.items():
            with self.subTest(what):
                self.assertIn('did not survive', self.problems((41, 900), now)[0])

    @unittest.skipUnless(os.path.isdir('/proc/self'), 'reads /proc')
    def test_the_scan_names_a_daemon_by_pid_and_start_time(self):
        with tempfile.TemporaryDirectory() as folder:
            with open(os.path.join(folder, 'daemon'), 'w') as script:
                script.write('sleep 30; true\n')
            # argv: sh daemon --config x, which is where `pb daemon --config <file>` has its words
            fake = subprocess.Popen(['sh', 'daemon', '--config', 'x'], cwd=folder, start_new_session=True)
            try:
                def scan(command, **_how):
                    out = subprocess.run(['sh', '-c', command], capture_output=True, text=True, timeout=60).stdout
                    return Result(0, out, '', 0.1, command)
                box = types.SimpleNamespace(sh=scan)
                for _ in range(50):
                    found = dict(g07.send_daemons(box, os.getuid()))
                    if fake.pid in found:
                        break
                    time.sleep(0.1)
                with open(f'/proc/{fake.pid}/stat') as stat:
                    started = int(stat.read().rsplit(')', 1)[1].split()[19])
                self.assertEqual(found.get(fake.pid), started)
            finally:
                os.killpg(fake.pid, 9)
                fake.wait(timeout=30)


if __name__ == '__main__':
    unittest.main()
