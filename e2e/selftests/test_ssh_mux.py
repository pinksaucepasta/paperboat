"""Every ssh the harness sends to a pool host reuses one master connection per host (ControlMaster=auto,
ControlPersist bounded): the jump leg (ssh -W through the pool jump) is opened once per host, not once per
command. The ControlPath is per host identity, in a private short-named directory; host key checking is the
unchanged OPTIONS behaviour."""
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from e2e.fixtures import browser, build
from e2e.platforms import ssh
from e2e.platforms.ssh import SshHost


def control_path(options):
    return next(option.split('=', 1)[1] for option in options if option.startswith('ControlPath='))


class Mux(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        patcher = mock.patch.object(ssh, 'CONTROL_DIR', Path(directory.name) / 'ssh')
        patcher.start()
        self.addCleanup(patcher.stop)

    def test_the_options_are_set_and_host_key_checking_is_unchanged(self):
        options = SshHost('linuxpool-9').options
        self.assertIn('ControlMaster=auto', options)
        self.assertIn('ControlPersist=600', options)
        self.assertIn('StrictHostKeyChecking=accept-new', options)
        self.assertIn('BatchMode=yes', options)

    def test_a_terminal_opens_its_own_connection(self):
        # golden G-33 macOS 2026-12-17: through the shared master, the typed sudo password never reached the pty
        argv = SshHost('macpool-9').argv('exec sudo -n /usr/bin/su - person', tty=True)
        self.assertEqual(control_path(argv), 'none')  # ssh uses an option's first value
        self.assertIn('-tt', argv)
        self.assertNotEqual(control_path(SshHost('macpool-9').argv('true')), 'none')

    def test_two_commands_to_one_host_share_one_control_path(self):
        first, second = SshHost('linuxpool-9'), SshHost('linuxpool-9')
        self.assertEqual(control_path(first.options), control_path(second.options))
        self.assertIn('ControlPath=' + control_path(first.options), first.argv('true'))
        self.assertIn('ControlPath=' + control_path(second.options), second.argv('pb version'))

    def test_different_hosts_and_identities_get_different_control_paths(self):
        self.assertNotEqual(control_path(SshHost('linuxpool-9').options),
                            control_path(SshHost('linuxpool-10').options))
        modal_like = SshHost('linuxpool-9', options=('-F', '/somewhere/modal.conf'))
        self.assertNotEqual(control_path(SshHost('linuxpool-9').options), control_path(modal_like.options))

    def test_the_socket_directory_is_private_and_short(self):
        path = Path(control_path(SshHost('linuxpool-9').options))
        self.assertEqual(path.parent, ssh.CONTROL_DIR)
        self.assertEqual(path.parent.stat().st_mode & 0o777, 0o700)
        self.assertLess(len(str(path)), 104)  # the unix socket path cap

    def test_the_browser_runner_and_the_build_host_reuse_too(self):
        calls = []

        def fake(argv, **kwargs):
            calls.append(argv)
            return subprocess.CompletedProcess([], 0, b'ok', b'')
        with mock.patch.object(ssh.subprocess, 'run', fake):
            build.BuildHost('hermes').run('echo hello')
            browser.BrowserHost.ssh(mock.Mock(alias='linuxpool-47'), 'echo hello')
        for argv in calls:
            self.assertIn('ControlMaster=auto', argv)
            self.assertTrue(any(option.startswith('ControlPath=') for option in argv))


if __name__ == '__main__':
    unittest.main()
