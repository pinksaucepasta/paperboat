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
            """A fake device recording which build it is given, as what: installing the build under test on the
            peer (t.machine provisioning it) is the skew this row must not do again."""

            def __init__(self, label, os):
                self.label, self.os = label, os
                self.is_windows = os == 'windows'
                self.name = self.hostname = self.machine_id = ''

            def pair(self, name, token):
                events.append(('pair', self.label))
                self.name = name
                return base.Result(0, '', '')

            def shell(self, script):
                return ['x']

            def spawn_pb(self, *args, **kwargs):
                raise Reached

        def installed(t, device, url, **how):
            events.append(('install', device.label, how.get('options', ''),
                           (how.get('environment') or {}).get('PB_VERSION', '')))
            return base.Result(0, '', '')

        def machine(*a, **k):
            events.append(('machine', a[1] if len(a) > 1 else k.get('role', '')))
            return peer
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        t = cell(directory.name, platform)
        account = mock.Mock(**{'enrollment_token.return_value': TOKEN})
        peer, device = Device('peer', 'linux'), Device('machine', platform)
        t.account, t.machine = lambda *a: account, machine
        t.device = lambda role='target', *a, **k: peer if role == 'peer' else device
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
        return events, device, peer

    def test_windows_installs_with_the_token_and_does_not_pair_separately(self):
        events, device, peer = self.setup_of('windows')
        # The peer gets the previous release too (never the build under test via t.machine provisioning):
        # a newer peer's exec stream is refused by the older machine before the update even starts.
        self.assertEqual(events, [('install', 'peer', '--no-setup', '2026.11.18.1'), ('pair', 'peer'),
                                  ('install', 'machine', '', '2026.11.18.1')])
        self.assertNotIn('machine', [event[0] for event in events])
        self.assertEqual(device.machine_id, 'machine_1')
        self.assertTrue(device.name.startswith('g25-'))
        self.assertTrue(peer.name.startswith('peer-'))

    def test_linux_and_macos_still_install_without_setup_and_pair(self):
        for platform in ('linux', 'macos'):
            events, _, peer = self.setup_of(platform)
            self.assertEqual(events, [('install', 'peer', '--no-setup', '2026.11.18.1'), ('pair', 'peer'),
                                      ('install', 'machine', '--no-setup', '2026.11.18.1'), ('pair', 'machine')])
            self.assertTrue(peer.name.startswith('peer-'))


class ServiceStartDeferral(unittest.TestCase):
    """The Windows Manual/Disabled step's pure logic and its registration: the sc.exe qc parser, the
    maintenance-time arithmetic that keeps the next window hours away, and the deferred-gap reading of
    `pb update status` (the scheduler's 5-minute retry floor against an ordinary hours-long gap)."""

    QC = ('SERVICE_NAME: Paperboat\n        TYPE               : 10  WIN32_OWN_PROCESS\n'
          '        START_TYPE         : {code}   {word}\n        ERROR_CONTROL      : 1   NORMAL\n')

    def test_the_start_type_words_parse_and_garbage_does_not(self):
        for word, code in (('auto', 2), ('demand', 3), ('disabled', 4)):
            self.assertEqual(g25.parse_start_type(self.QC.format(code=code, word=g25.START_WORDS[word])),
                             g25.START_WORDS[word])
        for junk in ('', 'no such service', 'START_TYPE : 2   BOOT_START', None):
            self.assertIsNone(g25.parse_start_type(junk))

    def test_times_wrap_at_midnight_and_bad_times_raise(self):
        self.assertEqual(g25.hhmm_after('23:30', 2), '01:30')
        self.assertEqual(g25.hhmm_after('00:00', 4), '04:00')
        self.assertEqual(g25.hhmm_after('04:00', 0), '04:00')
        for bad in ('', '24:00', '12:60', ' noon', '12-30'):
            with self.assertRaises(ValueError):
                g25.hhmm_after(bad, 2)

    def test_the_deferred_gap_is_read_from_the_status_times(self):
        deferred = {'last_check': '2026-12-11T06:00:00Z', 'next_check': '2026-12-11T06:05:00Z'}
        self.assertEqual(g25.deferred_gap(deferred), 300)
        self.assertTrue(g25.DEFERRED_MIN_GAP <= g25.deferred_gap(deferred) <= g25.DEFERRED_MAX_GAP)
        ordinary = {'last_check': '2026-12-11T06:00:00+01:00', 'next_check': '2026-12-11T08:00:00+01:00'}
        self.assertEqual(g25.deferred_gap(ordinary), 7200)
        self.assertFalse(g25.DEFERRED_MIN_GAP <= g25.deferred_gap(ordinary) <= g25.DEFERRED_MAX_GAP)
        for status in ({}, {'last_check': '2026-12-11T06:00:00Z'}, {'last_check': 'x', 'next_check': 'y'}):
            self.assertIsNone(g25.deferred_gap(status))

    def test_the_step_and_its_sabotage_are_registered(self):
        test = meta.collect()['G-25']
        self.assertIn('service-not-disabled', test.breaks)
        self.assertTrue(any('Disabled' in text and 'Automatic' in text for text in test.asserts), test.asserts)
        self.assertTrue(any('EXPECTED RED' in text and 'manual update' in text for text in test.asserts),
                        test.asserts)


class ManualUpdateOnDisabledService(unittest.TestCase):
    """The expected-red step's pure logic: what counts as a refusal naming the remedy, and how a `pb update`
    answer's outcome is read. The step itself (no sabotage switch: the bug is the red condition) is registered
    in the row's asserts."""

    def test_a_refusal_must_name_the_service_and_the_remedy(self):
        for text in ('the Paperboat service is disabled; enable it with sc.exe config Paperboat start= auto',
                     'set the service start type to Automatic in services.msc, then run pb update again',
                     '{"error": {"message": "enable the service first"}}'):
            self.assertTrue(g25.refusal_names_remedy(text), text)
        for text in ('the Paperboat service is disabled', 'update_rolled_back: the new version did not start',
                     'enable yourself', '', None):
            self.assertFalse(g25.refusal_names_remedy(text), text)

    def test_the_update_outcome_reads_both_envelopes_and_nothing_else(self):
        self.assertEqual(g25.update_outcome('{"result": "restarting", "from": "a", "to": "b"}'), 'restarting')
        self.assertEqual(g25.update_outcome('{"ok": true, "data": {"result": "up_to_date"}}'), 'up_to_date')
        for text in ('', 'not json', '{"ok": false, "error": {"code": "x"}}', '["restarting"]', None):
            self.assertEqual(g25.update_outcome(text), '')


if __name__ == '__main__':
    unittest.main()
