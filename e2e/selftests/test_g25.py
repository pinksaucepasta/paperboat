"""G-25 on Windows installs as the console's Add-machine command does, and the enrollment token never reaches anything
the cell keeps. The Windows driver is the real one over a fake ssh host."""
import base64
from pathlib import Path
import re
import tempfile
import unittest
from unittest import mock

from e2e.core import meta, verdict as V
from e2e.core.context import T
from e2e.fixtures import build, devices
from e2e.platforms import base, windows
from e2e.suites.golden import common, g25_update as g25, lifecycle

TOKEN = 'enr-0123456789abcdefghijklmnopqrstuvwxyzABCDEFG'


def cell(directory, platform):
    test = meta.Test('G-25', 'self test', (platform,), ('x',), 60, (), {'daemon-stopped-after-update': 'x'}, False,
                     __name__, g25.run)
    return T(test, platform, 'selftest', 1, Path(directory) / 'cell')


def script_of(stdin):
    """The PowerShell the driver sends on stdin."""
    return base64.b64decode(re.search(rb"FromBase64String\('([A-Za-z0-9+/=]+)'\)", stdin.encode())[1]).decode()


class Host:
    alias = claimed_as = 'winpool-1'

    def __init__(self, stdout='', stderr='', code=0):
        self.answer, self.sent = (code, stdout, stderr), []

    def run(self, command, timeout=60, input=None):
        self.sent.append((command, input))
        return base.Result(self.answer[0], self.answer[1], self.answer[2], 1.0, command)


class Install(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.t = cell(directory.name, 'windows')

    def install(self, **answer):
        host = Host(**answer)
        device = windows.WindowsDevice('machine-winpool-1', 'windows', host, lambda r: self.t.command('machine', r))
        done = devices.published_paired_install(self.t, device, 'https://get.example.test', 'g25-box', TOKEN,
                                                environment={'PB_VERSION': '2026.11.18.1'})
        return host, device, done

    def kept(self):
        self.t._transcript.flush()
        return (self.t.dir / 'transcript.log').read_text() + repr(self.t.notes) + repr(self.t.leftovers)

    def test_it_is_the_consoles_command_and_the_token_goes_only_over_stdin(self):
        host, device, done = self.install(stdout='pbe2e-installer-sha256 ' + 'ab' * 32 + '\n')
        (command, stdin), = host.sent
        self.assertEqual(command, windows.POWERSHELL)  # the whole command line the machine's process list shows
        script = script_of(stdin)
        for wanted in (f"$env:PB_TOKEN = '{TOKEN}'", "$env:PB_NAME = 'g25-box'", "$env:PB_VERSION = '2026.11.18.1'",
                       "irm 'https://get.example.test'", '| iex'):
            self.assertIn(wanted, script)
        self.assertLess(script.index('$env:PB_TOKEN'), script.index('| iex'))
        self.assertNotIn(TOKEN, stdin)
        self.assertNotIn(TOKEN, done.command)
        self.assertNotIn(TOKEN, self.kept())
        self.assertEqual((device.name, done.installer_sha256), ('g25-box', 'ab' * 32))

    def test_even_an_installer_that_echoed_the_token_would_not_get_it_into_the_cell(self):
        # across every cut the harness makes: the transcript's 6000 and 3000, a failure's 3000, a reason's 2000
        for padding in (0, 20, 2970, 2990, 5970, 5990):
            echoed = 'x' * 100 + TOKEN + 'y' * padding
            host, device, done = self.install(stdout=echoed, stderr=echoed, code=1)
            self.assertNotIn(TOKEN, done.stdout + done.stderr)
            with self.assertRaises(V.CheckFailed) as raised:
                done.ok()
            for text in (str(raised.exception), self.kept()):
                for piece in (TOKEN, TOKEN[:16], TOKEN[-16:]):
                    self.assertNotIn(piece, text, padding)
            self.assertEqual(device.name, '')

    def test_the_transcript_redacts_before_it_cuts(self):
        self.t.secret(TOKEN)
        for keep, stream in ((6000, 'stdout'), (3000, 'stderr')):
            text = TOKEN + 'z' * (keep - 20)  # the cut falls inside the secret
            self.t.command('machine', base.Result(0, text if stream == 'stdout' else '',
                                                  text if stream == 'stderr' else ''))
        self.assertNotIn(TOKEN[-20:], self.kept())


class Row(unittest.TestCase):
    """The row's own setup, up to its first step."""

    def setup_of(self, platform):
        events = []

        class Reached(Exception):
            pass

        class Device:
            os, is_windows, name, machine_id = platform, platform == 'windows', '', ''

            def pair(self, name, token):
                events.append(('pair', name))
                return base.Result(0, '', '')

            def shell(self, script):
                return ['x']

        class Peer:
            def spawn_pb(self, *args, **kwargs):
                raise Reached

        def installed(t, device, url, **how):
            events.append(('install', how.get('options', ''), sorted(how.get('environment', {}))))
            return base.Result(0, '', '')
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        t = cell(directory.name, platform)
        account = mock.Mock(**{'enrollment_token.return_value': TOKEN})
        device = Device()
        t.account, t.machine, t.device = lambda *a: account, lambda *a, **k: Peer(), lambda *a, **k: device
        with mock.patch.object(build, 'check_published', return_value='2026.11.20.1'), \
                mock.patch.object(build, 'release_before', return_value='2026.11.18.1'), \
                mock.patch.object(build, 'broken'), \
                mock.patch.object(common, 'sign_in'), \
                mock.patch.object(g25.config, 'install_url', return_value='https://get.example.test'), \
                mock.patch.object(devices, 'published_install', installed), \
                mock.patch.object(devices, 'wait_online', return_value={'id': 'machine_1'}), \
                mock.patch.object(lifecycle, 'installed_version', return_value='2026.11.18.1'), \
                self.assertRaises(Reached):
            g25.run(t)
        return events, device

    def test_windows_installs_with_the_token_and_does_not_pair_separately(self):
        events, device = self.setup_of('windows')
        self.assertEqual(events, [('install', '', ['PB_NAME', 'PB_TOKEN', 'PB_VERSION'])])
        self.assertEqual(device.machine_id, 'machine_1')
        self.assertTrue(device.name.startswith('g25-'))

    def test_linux_and_macos_still_install_without_setup_and_pair(self):
        for platform in ('linux', 'macos'):
            events, _ = self.setup_of(platform)
            self.assertEqual([event[0] for event in events], ['install', 'pair'])
            self.assertEqual(events[0][1:], ('--no-setup', ['PB_VERSION']))


if __name__ == '__main__':
    unittest.main()
