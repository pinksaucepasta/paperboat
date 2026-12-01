"""pb's logs are saved before anything removes them, on every platform: bounded, redacted, saying what is missing, and
never in the removal's way. The POSIX reads run for real over a made-up home. No ssh, no runners."""
import dataclasses
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import time
import unittest
from unittest import mock

from e2e.core import meta, platforms as P, verdict as V
from e2e.core.redact import Redactor
from e2e.fixtures import removal_logs, serverlogs
from e2e.platforms import base, pblogs
from e2e.platforms.container import ContainerDevice
from e2e.platforms.linux import LinuxDevice
from e2e.platforms.macos import MacDevice
from e2e.platforms.windows import WindowsDevice
from e2e.selftests.test_mac_last import World, synthetic
from e2e.suites.golden import g33_real_user

EMAIL = 'person@example.com'


def temporary(case):
    directory = tempfile.TemporaryDirectory()
    case.addCleanup(directory.cleanup)
    return Path(directory.name)


class Facts:
    """The few things of a cell that saving logs uses."""

    def __init__(self, directory):
        self.dir, self.started, self.notes, self.logged, self.support_refs = directory, 1000.0, {}, [], ['own-ref']
        self.redact = Redactor()

    def note(self, key, value):
        self.notes[key] = self.redact(value)

    def log(self, text):
        self.logged.append(text)


class Box:
    label = 'eu-host:1'

    def __init__(self, streams=None, installed=True, state=False, reachable=True):
        self.pb_installs = {None: 'pb'} if installed else {}
        self.streams, self.state, self.reachable = streams or {}, state, reachable

    def has_pb_state(self):
        if isinstance(self.state, Exception):
            raise self.state
        return self.state

    def logs_reachable(self):
        return self.reachable

    def removal_streams(self, since):
        self.since = since
        return self.streams


def says(text, failed=''):
    return lambda seconds: (text, failed)


def breaks(seconds):
    raise RuntimeError('the read broke')


class Saving(unittest.TestCase):
    def setUp(self):
        self.t = Facts(temporary(self))

    def files(self):
        root = self.t.dir / 'evidence' / 'before-removal'
        return {str(path.relative_to(root)): path.read_text() for path in sorted(root.rglob('*.log'))}

    def note(self, start):
        return ' | '.join(value for key, value in self.t.notes.items() if key.startswith(start))

    def test_each_read_is_a_file_of_the_cells_evidence_and_a_second_save_keeps_the_first(self):
        box = Box({'logs': says('hostd line\n'), 'renewal-state': says('"failures": 2\n')})
        removal_logs.save(self.t, box, 'pb uninstall')
        removal_logs.save(self.t, box, 'docker rm')
        files = self.files()
        self.assertEqual(sorted(files), ['01-eu-host-1/logs.log', '01-eu-host-1/renewal-state.log',
                                         '02-eu-host-1/logs.log', '02-eu-host-1/renewal-state.log'])
        self.assertIn('saved before pb uninstall, ', files['01-eu-host-1/logs.log'])
        self.assertIn('hostd line', files['01-eu-host-1/logs.log'])
        self.assertEqual(box.since, 1000.0)
        self.assertEqual(self.note('renewal_state_before_removal_01_'), '"failures": 2')
        self.assertEqual(self.note('removal_logs_'), '')

    def test_secrets_addresses_and_sign_in_links_are_not_written(self):
        said = (f'user {EMAIL}\nAuthorization: Bearer abcdefghijkl\n{{"access_token":"tok-123456789","user_code":'
                '"WDJB-MJHT","device_code":"dc-9999999"}\nOpen this link on any device to sign in and approve this '
                'computer:\n  https://app.example/approve/zzz\n')
        self.t.redact.add('registered-secret-value')
        removal_logs.save(self.t, Box({'logs': says(said + 'registered-secret-value\n')}), 'pb uninstall')
        (text,) = self.files().values()
        for secret in (EMAIL, 'abcdefghijkl', 'tok-123456789', 'WDJB-MJHT', 'dc-9999999', 'approve/zzz',
                       'registered-secret-value'):
            self.assertNotIn(secret, text)

    def test_a_read_that_fails_says_not_collected_and_the_others_are_still_made(self):
        box = Box({'system-units': says('partial\n', 'the read exited 1'), 'logs': breaks,
                   'diagnostics': says('NOT COLLECTED: /x could not be read\n'), 'renewal-state': says('fine\n')})
        removal_logs.save(self.t, box, 'pb uninstall')
        files = {name.split('/')[1]: text for name, text in self.files().items()}
        self.assertIn('partial', files['system-units.log'])
        self.assertIn('NOT COLLECTED: the read exited 1', files['system-units.log'])
        self.assertIn('NOT COLLECTED: RuntimeError: the read broke', files['logs.log'])
        self.assertIn('fine', files['renewal-state.log'])
        note = self.note('removal_logs_not_collected_01_')
        for wanted in ('before pb uninstall', 'system-units: the read exited 1', 'logs: RuntimeError',
                       'diagnostics: /x could not be read'):
            self.assertIn(wanted, note)
        self.assertNotIn('renewal-state:', note)

    def test_a_longer_read_keeps_the_newest_whole_lines_and_says_so(self):
        lines = ''.join(f'line {number:04d}\n' for number in range(100))
        with mock.patch.object(removal_logs, 'LIMIT', 105):
            removal_logs.save(self.t, Box({'logs': says(lines)}), 'pb uninstall')
        (text,) = self.files().values()
        self.assertIn('CUT SHORT: only the last 105 characters', text)
        self.assertEqual(text.split('missing\n')[1], lines[-100:])  # the line the cut fell in is dropped whole
        self.assertIn('logs', self.note('removal_logs_cut_short_01_'))

    def test_a_file_the_machine_cut_is_said_in_the_result_too(self):
        removal_logs.save(self.t, Box({'logs': says('== /a.log (CUT SHORT: the last 5 of 9 bytes)\nabc\n')}), 'x')
        self.assertIn('logs', self.note('removal_logs_cut_short_01_'))

    def test_a_machine_that_does_not_answer_is_not_collected_and_nothing_is_asked_of_it(self):
        removal_logs.save(self.t, Box({'logs': breaks}, reachable=False), 'pb uninstall')
        self.assertEqual(list(self.files()), ['01-eu-host-1/nothing.log'])
        self.assertIn('does not answer', self.note('removal_logs_not_collected_01_'))

    def test_the_time_for_one_save_is_bounded(self):
        clock = mock.Mock(**{'monotonic.side_effect': [0, 1, 140, 237], 'strftime': time.strftime,
                             'gmtime': time.gmtime})
        asked = []

        def stream(seconds):
            asked.append(seconds)
            return 'ok\n', ''
        with mock.patch.object(removal_logs, 'time', clock):
            removal_logs.save(self.t, Box({'a': stream, 'b': stream, 'c': stream}), 'pb uninstall')
        self.assertEqual(asked, [90, 40])  # 100 s were left for the second: it leaves 60 of them to the late reads
        self.assertIn('c: the 240 s for these logs were used up', self.note('removal_logs_not_collected_01_'))

    def test_what_uninstall_destroys_is_read_last_and_not_starved_by_what_comes_first(self):
        now = [0]
        clock = mock.Mock(**{'monotonic.side_effect': lambda: now[0], 'strftime': time.strftime, 'gmtime': time.gmtime})
        asked = []

        def stream(name, takes):
            def read(seconds):
                asked.append((name, seconds))
                now[0] += takes
                return 'ok\n', ''
            return read
        streams = {name: stream(name, takes) for name, takes in
                   (('renewal-state', 1), ('system-units', 90), ('diagnostics', 90), ('user-units', 90),
                    ('logs', 90), ('renewal-lines', 5))}
        with mock.patch.object(removal_logs, 'time', clock):
            removal_logs.save(self.t, Box(streams), 'pb uninstall')
        # given in the order the dict has them, the late ones last
        self.assertEqual([name for name, _ in asked],
                         ['system-units', 'user-units', 'renewal-state', 'diagnostics', 'renewal-lines'])
        self.assertEqual(dict(asked)['renewal-state'], 60)  # what the others had to leave
        self.assertEqual((dict(asked)['diagnostics'], dict(asked)['renewal-lines']), (59, 20))
        self.assertIn('logs: the 240 s for these logs were used up', self.note('removal_logs_not_collected_01_'))

    def test_whatever_goes_wrong_it_does_not_raise(self):
        box = Box()
        box.removal_streams = mock.Mock(side_effect=RuntimeError('no'))
        removal_logs.save(self.t, box, 'pb uninstall')
        self.assertIn('before pb uninstall: RuntimeError: no', self.note('removal_logs_not_collected_eu'))

    def test_nothing_is_saved_when_nothing_of_pb_is_there_and_unknown_counts_as_there(self):
        removal_logs.save(self.t, Box({'logs': says('x')}, installed=False), 'pb uninstall')
        self.assertFalse((self.t.dir / 'evidence').exists())
        for box in (Box({'logs': says('x')}, installed=False, state=True),
                    Box({'logs': says('x')}, installed=False, state=RuntimeError('cannot inspect'))):
            removal_logs.save(self.t, box, 'pb uninstall')
        removal_logs.save(self.t, Box({'logs': says('x')}, installed=False), 'by hand', force=True)
        self.assertEqual(len(self.files()), 3)

    def test_what_outlives_pb_is_read_once_more_after_the_removals(self):
        box = Box({'system-units': says('lines written while uninstalling\n')})
        box.logs_survive = lambda: True
        removal_logs.save_after(self.t, box)  # nothing was removed: nothing to read again
        self.assertFalse((self.t.dir / 'evidence').exists())
        removal_logs.save(self.t, box, 'pb uninstall')
        box.pb_installs = {}
        removal_logs.save_after(self.t, box)
        files = self.files()
        self.assertEqual(sorted(files), ['01-eu-host-1/system-units.log', '02-eu-host-1-after-removal/system-units.log'])
        self.assertIn('saved after the last removal, ', files['02-eu-host-1-after-removal/system-units.log'])
        box.logs_survive = lambda: False
        removal_logs.save_after(self.t, box)
        self.assertEqual(len(self.files()), 2)

    def test_old_support_references_in_the_logs_do_not_become_the_cells(self):
        def stream(seconds):
            self.t.support_refs.append('from-an-old-log-line')
            return 'x\n', ''
        removal_logs.save(self.t, Box({'logs': stream}), 'pb uninstall')
        self.assertEqual(self.t.support_refs, ['own-ref'])


def claimed():
    host = mock.Mock()
    host.claimed_as = host.alias = 'linuxpool-1'
    return host


DRIVERS = [(LinuxDevice, P.LINUX), (MacDevice, P.MACOS), (WindowsDevice, P.WINDOWS), (ContainerDevice, P.DEBIAN)]


class EveryRemoval(unittest.TestCase):
    def device(self, driver, platform):
        device = driver(f'x-{platform}', platform, claimed(), lambda result: None)
        self.events = []
        device.sh = lambda script, *a, **k: self.events.append(('sh', script)) or base.Result(0, '', '')
        if driver is WindowsDevice:
            device.wait_uninstall = mock.Mock()
        device.pb_path = 'pb'
        device.keep_logs = lambda box, what, force=False: self.events.append(('save', what, dict(box.pb_installs), force))
        return device

    def test_uninstall_and_purge_of_every_driver_save_first_while_the_install_is_still_known(self):
        for driver, platform in DRIVERS:
            removals = [('uninstall', 'pb uninstall')]
            if hasattr(driver, 'purge'):
                removals.append(('purge', "the harness's purge"))
            for name, what in removals:
                with self.subTest(driver=driver.__name__, removal=name):
                    device = self.device(driver, platform)
                    device.installed()
                    try:
                        getattr(device, name)()
                    except Exception:
                        pass  # the empty answers are not what a driver expects after its command
                    self.assertEqual(self.events[0], ('save', what, {None: 'pb'}, False))

    def test_a_container_saves_before_it_is_removed(self):
        device = self.device(ContainerDevice, P.DEBIAN)
        device.created = True
        device._docker = lambda arguments, **k: self.events.append(('docker', arguments)) or base.Result(0, '', '')
        device.leftovers = lambda: []
        device.cleanup()
        kinds = [event[1] for event in self.events if event[0] != 'sh']
        self.assertEqual(kinds[0], 'docker rm')
        (save,) = [event for event in self.events if event[0] == 'save']
        self.assertIs(save[3], True)  # also when pb is cleanly gone: `docker logs` hold what the uninstall wrote
        self.assertFalse(device.logs_survive())
        self.assertTrue(kinds[1].startswith('rm -f -v '), kinds)

    def test_every_driver_has_something_to_read_for_hostd_and_for_renewals(self):
        for driver, platform in DRIVERS:
            with self.subTest(driver=driver.__name__):
                streams = self.device(driver, platform).removal_streams(100)
                self.assertLessEqual({'logs', 'diagnostics', 'renewal-lines', 'renewal-state'}, set(streams))
        self.assertIn('system-units', self.device(LinuxDevice, P.LINUX).removal_streams(100))
        self.assertIn('eventlog', self.device(WindowsDevice, P.WINDOWS).removal_streams(100))
        self.assertLessEqual({'docker', 'daemon'}, set(self.device(ContainerDevice, P.DEBIAN).removal_streams(100)))
        self.assertNotIn('system-units', self.device(MacDevice, P.MACOS).removal_streams(100))

    def test_a_containers_reads_are_roots_even_while_the_row_acts_as_a_user(self):
        device = ContainerDevice('c', P.DEBIAN, claimed(), lambda result: None)
        users = []
        device.sh = lambda script, **k: users.append(device.user) or base.Result(0, '', '')
        with device.as_user('alice'):
            device.removal_streams(100)['logs'](30)
            self.assertEqual(device.user, 'alice')
        self.assertEqual(users, [None])

    def test_the_removal_goes_on_when_every_read_fails(self):
        t = Facts(temporary(self))
        device = LinuxDevice('eu', P.LINUX, claimed(), lambda result: None)
        sent = []

        def sh(script, **k):
            sent.append(script)
            if pblogs.READ_END in script:
                raise RuntimeError('ssh is slow')
            return base.Result(0, '', '')
        device.sh = sh
        device.answers = lambda: True
        device.keep_logs = lambda box, what, force=False: removal_logs.save(t, box, what, force)
        device.installed()
        self.assertEqual(device.uninstall().code, 0)
        self.assertIn('uninstall --confirmation', sent[-1])
        self.assertIn('ssh is slow', ' '.join(t.notes.values()))


class TheServerThroughTheUninstall(unittest.TestCase):
    """G-32 and G-33 keep the server, edge and relay logs through their last cleanup, whatever the verdict."""

    def cell(self, body, flagged=True, broken='', collect=None):
        events = []
        world = World(self)

        def run(t):
            t.cleanup(lambda: events.append('uninstall and free'), 'the machine')
            body(t)
        test = dataclasses.replace(synthetic(run), server_logs_always=flagged)
        t = world.cell(test, broken=broken)
        if broken:
            t._broken_asked = True

        def collected(cell, directory, since, until, key=''):
            events.append((directory.name, since, key))
            self.assertGreaterEqual(until, since)
            (directory / 'server.log').write_text(f'through the uninstall {EMAIL}\n')
        with mock.patch.object(serverlogs, 'collect', collect or collected):
            record = t.execute()
        return t, record, events

    def after_cleanup(self, t, events):
        self.assertEqual(events[-2:], ['uninstall and free', ('through-uninstall', t.started, '_through_uninstall')])
        text = (t.dir / 'evidence/through-uninstall/server.log').read_text()
        self.assertIn('through the uninstall', text)
        self.assertNotIn(EMAIL, text)

    def test_a_pass_a_fail_a_setup_fail_and_a_sabotage_run_all_keep_them(self):
        def fails(t):
            with t.step('the row'):
                t.check(False, 'broke')

        def not_set_up(t):
            raise V.SetupError('no host')
        for body, verdict, broken in ((lambda t: None, V.PASS, ''), (fails, V.FAIL, ''),
                                      (not_set_up, V.SETUP_FAIL, ''), (lambda t: None, V.PASS, 'x')):
            with self.subTest(verdict=verdict, broken=broken):
                t, record, events = self.cell(body, broken=broken)
                self.assertEqual(record['verdict'], verdict, record['reason'])
                self.after_cleanup(t, events)

    def test_another_row_does_not_and_a_collection_that_breaks_changes_no_verdict(self):
        t, record, events = self.cell(lambda t: None, flagged=False)
        self.assertEqual(events, ['uninstall and free'])

        def breaks_down(*a, **k):
            raise OSError('disk full')
        t, record, events = self.cell(lambda t: None, collect=breaks_down)
        self.assertEqual(record['verdict'], V.PASS)
        self.assertIn('disk full', record['notes']['logs_not_collected_through_uninstall'])

    def test_a_controller_without_the_log_tool_says_not_collected(self):
        directory = temporary(self)
        t = Facts(directory)
        with mock.patch.object(serverlogs, 'TOOL', directory / 'no-such-tool'):
            serverlogs.collect(t, directory, 1000.0, 1100.0, '_through_uninstall')
        self.assertTrue((directory / 'server-logs.txt').read_text().startswith('NOT COLLECTED: '))
        self.assertIn('not on this controller', t.notes['logs_not_collected_through_uninstall'])

    def test_g32_and_g33_ask_for_it(self):
        flagged = {test_id for test_id, module in meta.modules().items()
                   if meta.load(test_id, module).server_logs_always}
        self.assertEqual(flagged, {'G-32', 'G-33'})

    def test_g33_reads_the_host_again_after_the_persons_uninstall_also_when_the_check_breaks(self):
        person, order = mock.Mock(), []
        person._uninstall_check.side_effect = RuntimeError('the terminal died')
        with mock.patch.object(g33_real_user.removal_logs, 'save_after', lambda t, device: order.append(device)):
            g33_real_user.Person.uninstall_check(person)
        self.assertEqual(order, [person.device])


class PosixReads(unittest.TestCase):
    """The scripts themselves, with `sh` and every BusyBox there is, over a made-up home with a space in a path."""

    def setUp(self):
        self.home = temporary(self) / 'home'
        state = self.home / '.local/state/paperboat/runtime'
        mac = self.home / 'Library/Application Support/Paperboat/runtime/diagnostics'
        for directory in (state / 'diagnostics', mac, self.home / 'Library/Logs/Paperboat'):
            directory.mkdir(parents=True)
        (self.home / 'Library/Logs/Paperboat/paperboatd.log').write_text('daemon started\n')
        (state / 'hostd-startup-error.log').write_text('hostd could not start: reason\n')
        (state / 'diagnostics/events-01.ndjson').write_text(
            '{"operation":"identity_renewal","code":"control_request_failed"}\n{"operation":"other"}\n')
        (mac / 'events-02.ndjson').write_text('{"operation":"identity_renewal","stage":"mac"}\n')
        (state / 'renewal-backoff.json').write_text(json.dumps(
            {'failures': 3, 'retry_at': '2026-12-01T12:30:00Z', 'token': 'must-not-appear'}))
        (state / 'renewal-refused.json').write_text('{"credential": "must-not-appear-either"}')
        (state / 'runtime-identity.json').write_text('{"secret": "never-read"}')
        for name, value in (('HOMES', '"$HOME"'), ('SYSTEM_DIRECTORIES', ()), ('LOOSE_LOGS', ())):
            patcher = mock.patch.object(pblogs, name, value)
            patcher.start()
            self.addCleanup(patcher.stop)

    def shells(self):
        busybox = shutil.which('busybox')
        return [['sh'], ['bash']] + ([[busybox, 'sh']] if busybox else [])

    def run_read(self, script, shell):
        done = subprocess.run([*shell, '-c', pblogs.posix_wrap(script)], capture_output=True, text=True, timeout=60,
                              env=dict(os.environ, HOME=str(self.home)))
        text, failed = pblogs.posix_result(base.Result(done.returncode, done.stdout, done.stderr))
        self.assertEqual(failed, '', done.stdout)
        self.assertNotIn('never-read', text)
        return text

    def test_logs_and_diagnostics_are_read_whole_and_apart(self):
        for shell in self.shells():
            with self.subTest(shell=shell):
                logs = self.run_read(pblogs.log_files_script(), shell)
                for wanted in ('daemon started', 'hostd could not start: reason', 'paperboatd.log (15 bytes)'):
                    self.assertIn(wanted, logs)
                self.assertNotIn('identity_renewal', logs)
                events = self.run_read(pblogs.diagnostics_script(), shell)
                for wanted in ('"operation":"other"', '"stage":"mac"', 'events-01.ndjson', 'events-02.ndjson'):
                    self.assertIn(wanted, events)
                self.assertNotIn('must-not-appear', logs + events)
                self.assertNotIn('NOT COLLECTED', logs + events)

    def test_the_renewal_lines_come_from_every_log_and_event_file(self):
        for shell in self.shells():
            with self.subTest(shell=shell):
                text = self.run_read(pblogs.renewal_lines_script(), shell)
                self.assertIn('"code":"control_request_failed"', text)
                self.assertIn('"stage":"mac"', text)
                self.assertNotIn('"operation":"other"', text)
                self.assertIn('Every line that names a renewal', text)
                self.assertNotIn('must-not-appear', text)

    def test_a_cap_on_files_keeps_the_newest_of_every_directory(self):
        busy = self.home / '.local/state/paperboat/runtime/diagnostics'
        quiet = self.home / '.config/paperboat/diagnostics'
        quiet.mkdir(parents=True)
        (quiet / 'events-hostd.ndjson').write_text('the quiet service\n')
        os.utime(quiet / 'events-hostd.ndjson', (500, 500))  # older than every file of the busy one
        for number in range(6):
            (busy / f'events-9{number}.ndjson').write_text(f'busy {number}\n')
            os.utime(busy / f'events-9{number}.ndjson', (2000 + number, 2000 + number))
        os.utime(busy / 'events-01.ndjson', (100, 100))
        for path in (self.home / 'Library').rglob('*.ndjson'):
            os.utime(path, (50, 50))
        for shell in self.shells():
            with self.subTest(shell=shell):
                text = self.run_read(pblogs.log_files_script(pblogs.DIAGNOSTIC_NAMES, most=3, loose=False), shell)
                for wanted in ('busy 5', 'the quiet service', '"stage":"mac"'):
                    self.assertIn(wanted, text)
                self.assertNotIn('busy 4', text)
                self.assertIn('CUT SHORT: only 3 of 9 files are here', text)

    def test_a_cap_on_renewal_lines_keeps_the_latest(self):
        events = self.home / '.local/state/paperboat/runtime/diagnostics'
        (events / 'events-01.ndjson').write_text(''.join(f'identity_renewal old {n}\n' for n in range(4)))
        os.utime(events / 'events-01.ndjson', (100, 100))
        (events / 'events-99.ndjson').write_text(''.join(f'identity_renewal new {n}\n' for n in range(3)))
        for path in (self.home / 'Library').rglob('*.ndjson'):
            os.utime(path, (50, 50))
        (self.home / '.local/state/paperboat/runtime/hostd-startup-error.log').write_text('nothing of that here\n')
        with mock.patch.object(pblogs, 'RENEWAL_LINES', 4):
            for shell in self.shells():
                with self.subTest(shell=shell):
                    text = self.run_read(pblogs.renewal_lines_script(), shell)
                    for wanted in ('old 3', 'new 0', 'new 2', 'CUT SHORT: the last 4 of 8 lines'):
                        self.assertIn(wanted, text)
                    for gone in ('old 2', '"stage":"mac"'):
                        self.assertNotIn(gone, text)

    def test_a_renewal_attempts_five_fields_reach_the_evidence_redaction_included(self):
        """Made-up records in the shape pb d90985008d allows into diagnostics (cli/cmd/pb/reconnect_metadata.go). This
        shows only that the reads and the redaction keep such records; it cannot show that any build writes them."""
        record = ('{"schema":"paperboat.diagnostic-event/v1","at":"2026-12-01T14:11:55.1Z","category":"terminal",'
                  '"code":"reconnect_transport","severity":"%s","fields":{"component":"paperboat-daemon",'
                  '"operation":"log","source_file":"renewal.go","source_function":'
                  '"enrollment.RenewingTokenSource.token","source_line":"103",%s}}\n')
        lines = [record % ('info', '"reason":"expiry","after_backoff":"true","first_in_process":"false"'),
                 record % ('warning', '"reason":"rejected","error_class":"dns","caller_canceled":"false"')]
        for relative in ('.local/state/paperboat/diagnostics', 'Library/Application Support/Paperboat/state/diagnostics'):
            directory = self.home / relative
            directory.mkdir(parents=True, exist_ok=True)
            (directory / 'events-00000000000000000001-00.ndjson').write_text(''.join(lines))
        # selected by the code's place too, should a record ever come without its file's name
        bare = '{"fields":{"source_function":"enrollment.dueReason","reason":"generation"}}'
        (self.home / '.local/state/paperboat/diagnostics/events-2.ndjson').write_text(bare + '\n')
        for shell in self.shells():
            with self.subTest(shell=shell):
                for script in (pblogs.renewal_lines_script(), pblogs.diagnostics_script()):
                    kept = Redactor()(self.run_read(script, shell))
                    for wanted in lines:
                        self.assertEqual(kept.count(wanted.strip()), 2, kept)  # both state directories, unchanged
                    self.assertIn('"reason":"generation"', kept)

    def test_of_the_renewal_records_only_the_backoffs_two_fields_are_read(self):
        for shell in self.shells():
            with self.subTest(shell=shell):
                text = self.run_read(pblogs.renewal_state_script(), shell)
                for wanted in ('"failures": 3', '"retry_at": "2026-12-01T12:30:00Z"', 'renewal-refused.json is present'):
                    self.assertIn(wanted, text)
                self.assertNotIn('must-not-appear', text)

    def test_what_is_left_out_is_said(self):
        logs = self.home / '.local/state/paperboat'
        big = logs / 'big.log'
        big.write_text(''.join(f'big line {number:05d}\n' for number in range(2000)))
        for number in range(4):
            old = logs / f'old{number}.log'
            old.write_text(f'old {number}\n')
            os.utime(old, (1000 + number, 1000 + number))
        for shell in self.shells():
            with self.subTest(shell=shell):
                text = self.run_read(pblogs.log_files_script(most=3, each=1000), shell)
                self.assertIn('big.log (CUT SHORT: the last 1000 of 30000 bytes)', text)
                self.assertIn('big line 01999', text)
                self.assertNotIn('big line 00000', text)
                self.assertIn('CUT SHORT: only 3 of 7 files are here', text)
                self.assertNotIn('old 0', text)  # the oldest go first

    def test_the_files_of_one_read_together_stay_under_the_limit(self):
        for number in range(3):
            (self.home / f'.local/state/paperboat/n{number}.log').write_text('y' * 79 + '\n')
        with mock.patch.object(pblogs, 'FILES_LIMIT', 100):
            text = self.run_read(pblogs.log_files_script(), ['sh'])
        self.assertIn('CUT SHORT: only', text)
        self.assertLess(len(text), 600)

    @unittest.skipIf(os.geteuid() == 0, 'root reads everything')
    def test_a_file_that_cannot_be_read_is_not_collected(self):
        locked = self.home / '.local/state/paperboat/locked.log'
        locked.write_text('x\n')
        locked.chmod(0)
        text = self.run_read(pblogs.log_files_script(), ['sh'])
        self.assertIn(f'NOT COLLECTED: {locked} could not be read', text)
        self.assertIn('daemon started', text)

    def test_a_machine_with_nothing_says_so(self):
        shutil.rmtree(self.home)
        self.home.mkdir()
        self.assertIn('no such file', self.run_read(pblogs.log_files_script(), ['sh']))
        self.assertIn('no line names a renewal (0 files searched)', self.run_read(pblogs.renewal_lines_script(), ['sh']))
        self.assertIn('no renewal-backoff.json', self.run_read(pblogs.renewal_state_script(), ['sh']))
        self.assertIn('no such file', self.run_read(pblogs.one_file_script(str(self.home / 'daemon.log')), ['sh']))

    def test_the_exit_code_of_a_read_is_not_lost_in_the_bound(self):
        done = subprocess.run(['sh', '-c', pblogs.posix_wrap('echo half; exit 3')], capture_output=True, text=True)
        self.assertEqual(pblogs.posix_result(base.Result(done.returncode, done.stdout, done.stderr)),
                         ('half\n', 'the read exited 3'))
        self.assertIn('did not finish', pblogs.posix_result(base.Result(124, 'half', 'timed out'))[1])

    def test_the_services_journals_are_read_without_a_keyword_filter(self):
        system, user = LinuxDevice.unit_journal_commands('--since=@100')
        self.assertEqual(system, 'sudo -n journalctl --since=@100 -u "paperboat*" --no-pager -o short-iso')
        self.assertEqual(user, 'journalctl --user --since=@100 -u "paperboat*" --no-pager -o short-iso')

    def test_the_windows_reads_are_whole_scripts(self):
        scripts = pblogs.windows_scripts()
        self.assertEqual(sorted(scripts), ['diagnostics', 'logs', 'renewal-lines', 'renewal-state'])
        for name, script in scripts.items():
            with self.subTest(read=name):
                self.assertNotRegex(script, '@[A-Z]+@')
                self.assertIn('ProgramData', script)
                self.assertIn('AppData\\Local\\Paperboat', script)


if __name__ == '__main__':
    unittest.main()
