"""Cleanup's `pb uninstall` check: a product failure only where pb had a fair chance, judged on the machine as the test
left it. Real drivers and the real claim and verdict code over a scripted shell. No ssh, no runners."""
import base64
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import time
import unittest
from unittest import mock

from e2e.core import platforms as P, verdict as V
from e2e.core.context import T
from e2e.fixtures import devices, teams, uninstall
from e2e.platforms import base, guard, linux, macos, pblogs, windows
from e2e.platforms.container import ContainerDevice
from e2e.platforms.linux import LinuxDevice
from e2e.platforms.windows import WindowsDevice
from e2e.selftests.test_mac_last import World, synthetic

STATE = 'state /home/runner/.local/state/paperboat'
UNINSTALL = 'uninstall --confirmation'


class Clock:
    """Minutes pass at every look, so a wait for leftovers ends at once."""

    def __init__(self):
        self.now = 0

    def monotonic(self):
        self.now += 100
        return self.now

    def sleep(self, seconds):
        pass


def is_log_read(script):
    """One of the reads that save pb's logs before a removal (platforms/pblogs.py; Windows' event log among them)."""
    return (pblogs.READ_END in script or 'function Read-End(' in script
            or script.startswith('$since = [DateTimeOffset]::FromUnixTimeSeconds('))


class Shell:
    """What the scripted machine answers; every command is kept in order."""

    def script(self, host):
        self.sent, self.left, self.after, self.code = [], [], [], 0
        self.during_uninstall = lambda: None
        self.stderr = ''
        self.receipt = 'the receipt'
        self.inbox = []  # what each look at the Inbox lists, in order; then nothing there
        self.listing_text = '/home/runner/.local/state/paperboat/foreign.file'

    def sh(self, script, timeout=60, input=None, env=None, **_):
        self.sent.append(script)
        if is_log_read(script):
            return base.Result(0, f'a saved log line\n\n{pblogs.READ_END} 0\n', '')
        if 'PBE2E-INBOX-READ' in script:
            listed = self.inbox.pop(0) if self.inbox else []
            return base.Result(0, ''.join(line + '\n' for line in [*listed, 'PBE2E-INBOX-READ']), '')
        if script == self.LEFTOVERS:
            return base.Result(0, ''.join(line + '\n' for line in self.left), '')
        if UNINSTALL in script:
            if self.pb_there:
                self.during_uninstall()
                self.left = list(self.after)
                self.pb_there = bool(self.code)
                return base.Result(self.code, self.receipt, self.stderr)
            return base.Result(0, '', '')
        if script == self.PURGE:
            self.left = []
        return base.Result(0, self.listing_text if ' find ' in script or 'Get-ChildItem' in script else '', '')


class Linux(Shell, LinuxDevice):
    pb_there = True

    def __init__(self, label, platform, host, log):
        LinuxDevice.__init__(self, label, platform, host, log)
        self.script(host)


class Windows(Shell, WindowsDevice):
    pb_there = True

    def __init__(self, label, platform, host, log):
        WindowsDevice.__init__(self, label, platform, host, log)
        self.script(host)

    def probe(self):
        return self.host.probe()


class Session:
    def __init__(self, sent):
        self.sent = sent
        self.process = mock.Mock(**{'poll.return_value': None})

    def kill(self):
        self.sent.append('END THE TEST SESSION')


class Cell(unittest.TestCase):
    driver = Linux

    def setUp(self):
        self.world = World(self)
        for patcher in (mock.patch.object(devices, 'make', self.make), mock.patch.object(linux, 'time', Clock()),
                        mock.patch.object(windows, 'time', Clock()), mock.patch.object(base, 'time', Clock())):
            patcher.start()
            self.addCleanup(patcher.stop)

    def make(self, platform, label, host, log):
        host.claimed_as, host.alias = 'linuxpool-1', 'linuxpool-1'
        self.machine = self.driver(label, platform, host, log)
        return self.machine

    def run_cell(self, body=lambda t, device: None, installed=True, broken=''):
        def run(t):
            device = t.device('machine', platform=P.LINUX)
            if installed:
                device.installed()
            body(t, device)
        t = self.world.cell(synthetic(run), broken=broken)
        if broken:
            t._broken_asked = True
        self.t = t
        record = t.execute()
        self.assertIn(('free', self.world.takes()[0]), self.world.events, 'the runner is freed whatever the check found')
        return record

    def skipped(self, record):
        return [str(value) for key, value in record['notes'].items() if key.startswith('uninstall_not_checked_')]

    def assert_not_judged(self, record, why, verdict=V.SETUP_FAIL):
        """Nothing is held against pb; by default the check could not be made, so the cell does not pass either."""
        self.assertEqual(record['verdict'], verdict, record['reason'])
        self.assertNotIn(uninstall.STEP, [failed['step'] for failed in record['failed_steps']])
        self.assertRegex(' '.join(self.skipped(record)), why)


class Judged(Cell):
    def test_a_clean_uninstall_is_a_pass_and_is_noted(self):
        record = self.run_cell()
        self.assertEqual((record['verdict'], record['leftovers']), (V.PASS, []))
        self.assertEqual([v for k, v in record['notes'].items() if k.startswith('uninstall_checked_')], ['clean'])

    def test_something_left_turns_a_pass_into_fail_and_the_purge_still_runs(self):
        record = self.run_cell(lambda t, device: setattr(device, 'after', [STATE]))
        self.assertEqual((record['verdict'], record['step']), (V.FAIL, uninstall.STEP))
        self.assertEqual([failed['step'] for failed in record['failed_steps']], [uninstall.STEP])
        self.assertIn(STATE, record['reason'])
        self.assertIn(self.machine.PURGE, self.machine.sent)
        self.assertEqual(self.machine.left, [])
        self.assertEqual(len(record['leftovers']), 1)  # the harness's own note that it had to purge
        self.assertIn('entries: /home/runner/.local/state/paperboat/foreign.file', record['failed_steps'][0]['reason'])
        listed = [line for line in self.machine.sent
                  if 'foreign' not in line and ' find ' in line and not is_log_read(line)
                  and ' -type l -exec echo link:' not in line]  # not the plain-log check of a leftover directory
        self.assertEqual(len(listed), 1)
        self.assertNotIn('cat ', listed[0])  # names only, never contents
        self.assertLess(self.machine.sent.index(listed[0]), self.machine.sent.index(self.machine.PURGE))
        kept = (self.t.dir / 'evidence').glob('uninstall-*.log')
        self.assertIn('foreign.file', next(kept).read_text())
        self.assertEqual((self.t.dir / 'result.json').read_text().count('"FAIL"'), 1)

    def test_a_nonzero_exit_is_a_failure_even_with_nothing_left(self):
        record = self.run_cell(lambda t, device: setattr(device, 'code', 1))
        self.assertEqual(record['verdict'], V.FAIL)
        self.assertIn('pb uninstall exited 1', record['reason'])

    def test_a_failed_cell_gets_one_more_failed_step(self):
        def body(t, device):
            device.after = [STATE]
            with t.step('the row'):
                t.check(False, 'the row broke')
        record = self.run_cell(body)
        self.assertEqual((record['verdict'], record['step']), (V.FAIL, 'the row'))
        self.assertEqual([failed['step'] for failed in record['failed_steps']], [uninstall.STEP])
        self.assertRegex(record['reason'], r'the row broke.*\| \[cleanup: pb uninstall leaves nothing behind\]')

    def test_a_session_the_test_left_open_is_named(self):
        def body(t, device):
            device.after = [STATE]
            device._procs.append(Session(device.sent))
        self.assertIn('1 pb session(s)', self.run_cell(body)['reason'])


HOME = '/home/runner/Paperboat'


def b64(text):
    return base64.b64encode(text.encode()).decode()


def entry(kind, name='', size=0, seen='-'):
    return f'{kind}\t{size}\t{seen}\t{b64(HOME + name)}'


EMPTY_INBOX = [f'R\t{b64(HOME)}', entry('dir'), entry('dir', '/Inbox')]
WITH_A_FILE = [*EMPTY_INBOX, entry('file', '/Inbox/received.txt', 7, 'a' * 64)]
KEPT = f'{{"inbox_preserved":true,"inbox_kept":["{HOME}/Inbox"],"uninstalled":true}}'


class TheInbox(Cell):
    """Every row's cleanup: an Inbox with no user file goes with ~/Paperboat; one with a file stays, and is named."""

    def judged(self, before, after, receipt='the receipt'):
        def body(t, device):
            device.inbox, device.receipt = [before, after], receipt
        return self.run_cell(body)

    def evidence(self):
        return next((self.t.dir / 'evidence').glob('inbox-*.log')).read_text()

    def test_an_empty_inbox_that_goes_is_a_pass(self):
        record = self.judged(EMPTY_INBOX, [])
        self.assertEqual(record['verdict'], V.PASS, record['reason'])
        self.assertIn(f'dir              0 {HOME}/Inbox', self.evidence())

    def test_an_empty_inbox_left_behind_is_a_fail(self):
        record = self.judged(EMPTY_INBOX, EMPTY_INBOX)
        self.assertEqual(record['verdict'], V.FAIL)
        self.assertIn('left behind although the Inbox held no user file', record['reason'])

    def test_a_kept_file_that_uninstall_names_is_a_pass_with_names_and_sizes_only(self):
        record = self.judged(WITH_A_FILE, WITH_A_FILE, KEPT)
        self.assertEqual(record['verdict'], V.PASS, record['reason'])
        self.assertIn(f'file             7 {HOME}/Inbox/received.txt', self.evidence())
        self.assertNotIn('a' * 64, self.evidence())

    def test_a_kept_file_uninstall_does_not_name_is_a_fail(self):
        record = self.judged(WITH_A_FILE, WITH_A_FILE)
        self.assertEqual(record['verdict'], V.FAIL)
        self.assertIn('did not say it kept it', record['reason'])

    def test_a_removed_file_is_a_fail(self):
        record = self.judged(WITH_A_FILE, [], KEPT)
        self.assertEqual(record['verdict'], V.FAIL)
        self.assertIn('is gone after pb uninstall', record['reason'])

    def test_an_inbox_with_only_clutter_has_to_go(self):
        cluttered = [*EMPTY_INBOX, entry('file', '/Inbox/.DS_Store', 6148, 'b' * 64)]
        record = self.judged(cluttered, [])
        self.assertEqual(record['verdict'], V.PASS, record['reason'])

    def test_and_left_behind_it_is_a_fail_not_a_setup_fail(self):
        cluttered = [*EMPTY_INBOX, entry('file', '/Inbox/.DS_Store', 6148, 'b' * 64)]
        record = self.judged(cluttered, cluttered)
        self.assertEqual(record['verdict'], V.FAIL)
        self.assertIn('.DS_Store', record['reason'])

    def test_a_listing_that_did_not_finish_is_never_a_pass(self):
        def body(t, device):
            real = device.sh

            def sh(script, **how):
                if 'PBE2E-INBOX-READ' in script:
                    return base.Result(0, f'R\t{b64(HOME)}\n', '')
                return real(script, **how)
            device.sh = sh
        record = self.run_cell(body)
        self.assertEqual(record['verdict'], V.SETUP_FAIL)
        self.assertIn('did not finish', record['reason'])


class AsTheTestLeftIt(Cell):
    def order(self, device):
        kinds = {device.LEFTOVERS: 'leftovers', device.PURGE: 'PURGE', 'END THE TEST SESSION': 'end sessions'}
        named = ['save pb logs' if is_log_read(line) else
                 kinds.get(line, 'uninstall' if UNINSTALL in line else
                           'read the Inbox' if 'PBE2E-INBOX-READ' in line else line) for line in device.sent]
        return [kind for at, kind in enumerate(named) if not (kind == 'save pb logs' and named[at - 1:at] == [kind])]

    def check_order(self):
        def body(t, device):
            device._offline = ['system paperboatd.service']  # the test stopped the service
            device._procs.append(Session(device.sent))
            device.sent.clear()
        with mock.patch.object(self.driver, 'come_online', autospec=True,
                               side_effect=lambda device: self.assertIsNone(device._offline)):
            record = self.run_cell(body)
        self.assertEqual(record['verdict'], V.PASS, record['reason'])
        sent = self.order(self.machine)
        # nothing before uninstall but reads (the Inbox, then pb's logs, which uninstall is about to remove): no
        # restart, kill, stop or purge; after it the harness only reads, and its later `if pb is there, uninstall` finds
        # nothing. Before that second one it only looks whether anything of pb is left to save logs of; after the last,
        # with the machine still held, it reads once more what outlived pb
        self.assertEqual(sent, ['read the Inbox', 'save pb logs', 'uninstall', 'end sessions', 'leftovers',
                                'read the Inbox', 'leftovers', 'uninstall', 'leftovers', 'save pb logs'])

    def test_linux_uninstall_runs_first_on_the_stopped_service(self):
        self.check_order()


class AsTheTestLeftItOnWindows(AsTheTestLeftIt):
    driver = Windows


class CannotBeChecked(Cell):
    """No fault of pb, and no PASS either: a cell whose uninstall could not be checked is SETUP-FAIL."""

    def test_a_machine_that_does_not_answer(self):
        def body(t, device):
            device.after = [STATE]
            device.host.probe.return_value = False
        record = self.run_cell(body)
        self.assert_not_judged(record, 'does not answer')
        self.assertEqual((record['step'], record['unverified']), (uninstall.STEP, True))
        self.assertIn('could not be checked', record['reason'])
        self.assertEqual(self.machine.sent.count(self.machine.PURGE), 1)  # cleanup still tries to leave it clean

    def test_a_machine_that_goes_away_during_the_uninstall(self):
        def body(t, device):
            device.after = [STATE]
            device.during_uninstall = lambda: setattr(device.host.probe, 'return_value', False)
        self.assert_not_judged(self.run_cell(body), 'does not answer')

    def test_a_lease_that_is_over(self):
        def body(t, device):
            device.after = [STATE]
            later = time.time() + 10_000
            patcher = mock.patch.object(uninstall, 'time', mock.Mock(time=lambda: later))
            patcher.start()
            self.addCleanup(patcher.stop)
        self.assert_not_judged(self.run_cell(body), 'lease is over')

    def test_ssh_failing_is_not_pb_failing(self):
        self.assert_not_judged(self.run_cell(lambda t, device: setattr(device, 'code', 255)), 'exit 255')

    def test_a_check_that_cannot_inspect_the_machine(self):
        def body(t, device):
            device.remaining_after_uninstall = mock.Mock(side_effect=V.SetupError('cannot inspect'))
        self.assert_not_judged(self.run_cell(body), 'could not run: SetupError: cannot inspect')

    def test_a_failed_cell_stays_fail(self):
        def body(t, device):
            device.during_uninstall = lambda: setattr(device.host.probe, 'return_value', False)
            device.after = [STATE]
            with t.step('the row'):
                t.check(False, 'the row broke')
        self.assert_not_judged(self.run_cell(body), 'does not answer', verdict=V.FAIL)

    def two_machines(self, first_released, second_released):
        """Cleanup releases the newest machine first."""
        def body(t, device):
            other = t.device('peer', platform=P.LINUX)
            other.installed()
            first_released(other)
            second_released(device)
        return self.run_cell(body)

    @staticmethod
    def silent(device):
        device.host.probe.return_value = False

    @staticmethod
    def leaves(device):
        device.after = [STATE]

    def test_a_proven_failure_on_another_machine_wins_in_either_order(self):
        for first, second in ((self.silent, self.leaves), (self.leaves, self.silent)):
            record = self.two_machines(first, second)
            self.assertEqual((record['verdict'], record['step']), (V.FAIL, uninstall.STEP), record['reason'])
            self.assertEqual(len(record['failed_steps']), 1)
            self.assertNotIn('unverified', record)


class NotChecked(Cell):
    """Where there is nothing to hold pb to, the verdict stays what the row made it."""

    def test_a_setup_fail_cell_stays_setup_fail(self):
        def body(t, device):
            device.after, device.code = [STATE], 1
            raise V.SetupError('no account')
        self.assert_not_judged(self.run_cell(body), 'SETUP-FAIL')

    def test_a_sabotage_run(self):
        record = self.run_cell(lambda t, device: setattr(device, 'after', [STATE]), broken='x')
        self.assert_not_judged(record, 'sabotage', verdict=V.PASS)

    def test_pb_never_fully_installed(self):
        record = self.run_cell(lambda t, device: setattr(device, 'after', [STATE]), installed=False)
        self.assertEqual((record['verdict'], self.skipped(record)), (V.PASS, []))

    def test_the_row_removed_pb_itself(self):
        def body(t, device):
            device.uninstall().ok()  # G-26's own step
            device.after, device.pb_there = [STATE], True  # whatever it put back by hand
        record = self.run_cell(body)
        self.assertEqual((record['verdict'], self.skipped(record)), (V.PASS, []))
        self.assertFalse([key for key in record['notes'] if key.startswith('uninstall_checked_')])

    def test_after_the_rows_own_uninstall_a_reinstall_is_checked_again(self):
        def body(t, device):
            device.uninstall().ok()
            device.pb_there, device.after = True, [STATE]
            device.installed()
        self.assertEqual(self.run_cell(body)['verdict'], V.FAIL)


WINDOWS_STATE = r'state C:\Users\r\AppData\Local\Paperboat'


class TheWindowsHelper(Cell):
    """Windows finishes uninstalling after the command returns: its helper is waited for, bounded, before anything is
    called left behind. Only `completed` with nothing left passes."""
    driver = Windows

    def helper(self, state, left=(), code=None, running='False', told=None, body=lambda t: None):
        status = json.dumps(dict({'schema': windows.STATUS_SCHEMA, 'state': state}, **(told or {})))
        if state in ('missing', 'no-status-path'):
            status = ''

        def run(t, device):
            body(t)
            device.after = list(left)
            device.code = code if code is not None else int(state != 'completed')
            device.stderr = f'pbe2e-uninstall-helper state={state} running={running} seconds=12 status={status}\r\n'
            device.sent.clear()
        return self.run_cell(run)

    def test_completed_with_nothing_left_passes_and_records_the_time(self):
        record = self.helper('completed')
        self.assertEqual(record['verdict'], V.PASS, record['reason'])
        note = next(v for k, v in record['notes'].items() if k.startswith('uninstall_finished_'))
        self.assertIn('state completed, process gone, 12s after pb uninstall returned (limit 360s)', note)

    def assert_product_fail(self, record, *said):
        self.assertEqual((record['verdict'], record['step']), (V.FAIL, uninstall.STEP), record['reason'])
        reason = record['failed_steps'][0]['reason']
        for part in said:
            self.assertIn(part, reason)

    def status_attached(self, record):
        note = next(v for k, v in record['notes'].items() if k.startswith('uninstall_status_'))
        kept = next((self.t.dir / 'evidence').glob('uninstall-*-status.json')).read_text()
        return note, kept

    def test_anything_left_after_completed_is_left_behind_without_more_waiting(self):
        record = self.helper('completed', left=[WINDOWS_STATE])
        self.assert_product_fail(record, '12s after pb uninstall returned', 'AppData')
        sent = self.machine.sent
        purge = sent.index(self.machine.PURGE)
        # the check's one look and cleanup's first; before cleanup's uninstall and before the purge one more each: is
        # anything of pb left whose logs are to be saved?
        self.assertEqual(sent[:purge].count(self.machine.LEFTOVERS), 4)
        note, kept = self.status_attached(record)
        self.assertEqual((json.loads(note)['state'], json.loads(kept)['state']), ('completed', 'completed'))

    def test_what_the_helper_itself_says_it_left_counts(self):
        for told, said in (({'leftover': [r'C:\ProgramData\Paperboat\elevation\request-1']}, 'reports it left'),
                           ({'removal_at_restart': True}, 'stay until a restart')):
            with self.subTest(told=told):
                self.world.events.clear()
                self.assert_product_fail(self.helper('completed', told=told), said)

    def test_failed_and_timed_out_fail_with_the_status_attached(self):
        for state in ('failed', 'timed_out'):
            with self.subTest(state=state):
                self.world.events.clear()
                record = self.helper(state, told={'failure': {'cause': 'access_denied', 'detail': 'remove: denied'}})
                self.assert_product_fail(record, f'state {state}', 'pb uninstall exited 1', 'access_denied')
                self.assertIn('remove: denied', self.status_attached(record)[1])

    def test_no_final_state_in_time_or_no_status_to_read_never_passes(self):
        for state, running in (('removing', 'True'), ('scheduled', 'False'), ('missing', 'False'),
                               ('unreadable', 'False'), ('no-status-path', 'False'), ('bad-status-path', 'False'),
                               ('no-receipt', 'False'), ('completed', 'True')):
            with self.subTest(state=state, running=running):
                self.world.events.clear()
                self.assert_product_fail(self.helper(state, code=1, running=running), f'state {state}')

    def test_on_a_dead_runner_the_same_outcomes_are_setup_fail(self):
        def body(t):
            self.machine.during_uninstall = lambda: setattr(self.machine.host.probe, 'return_value', False)
        self.assert_not_judged(self.helper('missing', code=1, body=body), 'does not answer')

    def test_the_attached_status_is_redacted(self):
        record = self.helper('failed', told={'failure': {'detail': 'request with hunter2-secret-value failed'}},
                             body=lambda t: t.secret('hunter2-secret-value'))
        everything = json.dumps(record) + ''.join(
            path.read_text() for path in self.t.dir.rglob('*') if path.is_file())
        self.assertNotIn('hunter2-secret-value', everything)
        self.assertIn('request with', self.status_attached(record)[1])

    def test_a_directory_that_stays_after_completed_keeps_its_status_and_a_listing_with_owners(self):
        record = self.helper('completed', left=[WINDOWS_STATE],
                             body=lambda t: setattr(self.machine, 'listing_text',
                                                    r'C:\Users\r\AppData\Local\Paperboat\x.db owner=PC\runneradmin'))
        self.assert_product_fail(record, 'AppData', 'owner=PC')
        self.assertIn('completed', self.status_attached(record)[1])
        kept = next((self.t.dir / 'evidence').glob('uninstall-*.log')).read_text()
        self.assertIn(r'x.db owner=PC\runneradmin', kept)
        listed = next(script for script in self.machine.sent
                      if 'Get-ChildItem -Force -Recurse -Depth' in script)
        self.assertIn('(Get-Acl -LiteralPath $_.FullName -ErrorAction Stop).Owner', listed)
        self.assertNotIn('Get-Content', listed)  # names and owners, never a file's content
        self.assertLess(self.machine.sent.index(listed), self.machine.sent.index(self.machine.PURGE))

    def test_the_script_checks_the_path_before_reading_and_waits_six_minutes(self):
        self.helper('completed')
        script = next(line for line in self.machine.sent if UNINSTALL in line)
        for part in ('$r.completion_status_path', "'completed', 'failed', 'timed_out'",
                     "-Name 'paperboat-uninstall-helper'", '$w.Elapsed.TotalSeconds -ge 360', windows.STATUS_SCHEMA,
                     'ReparsePoint', '65536'):
            self.assertIn(part, script)
        self.assertLess(script.index('-notmatch'), script.index('Get-Item -LiteralPath $p'))
        self.assertLess(script.index('-notmatch'), script.index('Get-Content -Raw'))

    def test_only_a_status_file_in_a_helpers_directory_is_accepted(self):
        good = (r'C:\Users\runneradmin\AppData\Local\Temp\Paperboat Uninstall'
                r'\0123456789abcdef0123456789abcdef\status.json')
        self.assertRegex(good, '(?i)' + windows.STATUS_PATH)
        for bad in ('status.json', good.replace('status.json', 'plan.json'), r'\\server\share' + good[2:],
                    good.replace('0123456789abcdef0123456789abcdef', '0123'), good.replace('C:', ''),
                    r'C:\Users\r\.ssh\id_ed25519', good + '.bak'):
            self.assertNotRegex(bad, '(?i)' + windows.STATUS_PATH, bad)


class Time:
    def __init__(self):
        self.now = 1000.0

    def monotonic(self):
        return self.now

    def sleep(self, seconds):
        self.now += seconds


class ThirtySecondsAfter(unittest.TestCase):
    """Linux, macOS and containers: nothing may be left 30 s after `pb uninstall` returned."""

    def read(self, gone_after, busy=0):
        clock, looks = Time(), []
        device = LinuxDevice('x', P.LINUX, mock.Mock(claimed_as='linuxpool-1', alias='linuxpool-1'))

        def command(script, **_):
            clock.sleep(7)  # the command itself takes time: the 30 s count from its return
            return base.Result(0, '', '')

        def leftovers():
            looks.append(clock.now - returned)
            return [] if clock.now - returned >= gone_after else [STATE]
        device.sh, device.leftovers = command, leftovers
        with mock.patch.object(base, 'time', clock), mock.patch.object(guard, 'require_wipeable'):
            device.uninstall()
            returned = clock.now
            self.assertEqual(device.uninstall_returned, returned)
            clock.sleep(busy)
            return device.remaining_after_uninstall(), looks

    def test_linux_uninstall_runs_the_sudo_command_pb_prints(self):
        # The system install is root's: the harness user's own unprivileged run is refused ("This needs an
        # administrator. Run: sudo -- ..."), so the driver's uninstall is that exact sudo command.
        device = LinuxDevice('x', P.LINUX, mock.Mock(claimed_as='linuxpool-1', alias='linuxpool-1'))
        sent = []

        def command(script, **_):
            sent.append(script)
            return base.Result(0, '', '')
        device.sh = command
        with mock.patch.object(guard, 'require_wipeable'):
            self.assertEqual(device.uninstall().code, 0)
        self.assertIn('sudo -n -- /usr/local/bin/pb uninstall --confirmation "UNINSTALL PAPERBOAT" '
                      '--hostname "$(hostname)" --json', sent[0])

    def test_macos_uninstall_runs_the_sudo_command_pb_prints_at_either_path(self):
        # macOS has the same refusal; the install is /usr/local/bin/pb linked to the binary under /Library, so the
        # driver's uninstall is the sudo command for whichever of the two paths is there.
        device = macos.MacDevice('x', P.MACOS, mock.Mock(claimed_as='macpool-1', alias='macpool-1'))
        sent = []

        def command(script, **_):
            sent.append(script)
            return base.Result(0, '', '')
        device.sh = command
        with mock.patch.object(guard, 'require_wipeable'):
            self.assertEqual(device.uninstall().code, 0)
        self.assertIn('sudo -n -- /usr/local/bin/pb uninstall --confirmation "UNINSTALL PAPERBOAT" '
                      '--hostname "$(hostname)" --json', sent[0])
        self.assertIn('elif [ -x "/Library/Application Support/Paperboat/bin/pb" ]; then '
                      'sudo -n -- "/Library/Application Support/Paperboat/bin/pb" uninstall '
                      '--confirmation "UNINSTALL PAPERBOAT" --hostname "$(hostname)" --json', sent[0])

    def test_install_build_runs_the_sudo_install_on_linux_and_macos(self):
        # Over ssh there is no terminal for pb install's administrator prompt: the driver's install is the elevated
        # command, on both pool platforms (MacDevice inherits LinuxDevice.install_build).
        for cls, platform in ((LinuxDevice, P.LINUX), (macos.MacDevice, P.MACOS)):
            with self.subTest(os=platform):
                device = cls('x', platform, mock.Mock(claimed_as='pool-1', alias='pool-1'))
                sent = []

                def command(script, **_):
                    sent.append(script)
                    return base.Result(0, 'test-version-1\n', '')
                device.sh = command
                device.stage_build = lambda manifest, dest=None: dest or '/tmp/pb-new-x'
                with tempfile.TemporaryDirectory() as folder:
                    manifest = Path(folder, 'manifest.json')
                    manifest.write_text(json.dumps({'version': 'test-version-1'}))
                    done = device.install_build(str(manifest))
                self.assertEqual(done.code, 0)
                self.assertTrue(sent[0].startswith('sudo -n -- /tmp/pb-new-'), sent)
                self.assertIn(' install --json; rc=$?; rm -f /tmp/pb-new-', sent[0])

    def test_rows_install_and_second_uninstall_steps_run_the_sudo_command(self):
        # G-04/G-05's own `pb install` step and G-26's macOS second uninstall are not driver methods: each is the
        # elevated command over ssh, never the plain one pb refuses without a terminal. (G-33's asks stay plain:
        # they are typed at a real terminal, where pb prompts and the harness answers.)
        import inspect
        from e2e.suites.golden import g04_install_linux, g05_install_macos, g26_uninstall
        for run in (g04_install_linux.run, g05_install_macos.run):
            self.assertIn("sudo -n -- {staged} install --json", inspect.getsource(run))
            self.assertNotIn("device.sh(f'{staged} install --json'", inspect.getsource(run))
        self.assertIn('sudo -n -- "{staged}" uninstall', inspect.getsource(g26_uninstall.macos_purge_aftermath))
        self.assertNotIn("device.sh(f'\"{staged}\" uninstall'", inspect.getsource(g26_uninstall.macos_purge_aftermath))

    def test_one_look_at_thirty_seconds(self):
        self.assertEqual(self.read(gone_after=29), ([], [30]))
        self.assertEqual(self.read(gone_after=31), ([STATE], [30]))

    def test_time_the_harness_already_spent_counts(self):
        self.assertEqual(self.read(gone_after=0, busy=12), ([], [30]))
        self.assertEqual(self.read(gone_after=0, busy=45), ([], [45]))

    def test_a_container_waits_the_same(self):
        clock = Time()
        box = ContainerDevice('x', P.DEBIAN, mock.Mock())
        box.uninstall_returned = clock.now
        box.installed_leftovers = lambda: [f'at {clock.now - 1000:.0f}']
        with mock.patch.object(base, 'time', clock):
            self.assertEqual(box.remaining_after_uninstall(), ['at 30'])


class WhatCountsAsInstalled(unittest.TestCase):
    def test_only_an_installer_that_exits_zero(self):
        for code, want in ((1, {}), (0, {None: '/usr/local/bin/pb'})):
            device = LinuxDevice('x', P.LINUX, mock.Mock())
            with mock.patch.object(device, 'piped_installer', return_value=base.Result(code, '', '')):
                device.install_published('https://get.example.test')
            self.assertEqual(sorted(device.pb_installs), sorted(want))

    def test_windows_published_installer(self):
        for code, count in ((1, 0), (0, 1)):
            device = WindowsDevice('x', P.WINDOWS, mock.Mock())
            with mock.patch.object(device, 'sh', return_value=base.Result(code, '', '')):
                device.install_published('https://get.example.test')
            self.assertEqual(len(device.pb_installs), count)


class Containers(unittest.TestCase):
    def box(self, claimed_as='linuxpool-1'):
        host = mock.Mock(claimed_as=claimed_as, alias=claimed_as)
        box = ContainerDevice('target-debian', P.DEBIAN, host)
        box.created = True
        self.ran = []

        def sh(script, **_):
            self.ran.append((box.user, script))
            return base.Result(0, '', '')
        box.sh = sh
        box.daemon_running = lambda: False
        box.pb_path = '/usr/local/bin/pb'
        box.installed()
        box.installed('pbuser')
        return box

    def test_nothing_stops_a_running_foreground_daemon_before_pb_uninstall(self):
        box = self.box()
        box.daemon_running = lambda: True
        box.daemon_stop = mock.Mock()
        box.uninstall()
        box.daemon_stop.assert_not_called()
        self.assertEqual([script.split()[1] for _, script in self.ran], ['uninstall'])

    def test_each_users_pb_is_uninstalled_as_that_user_roots_last(self):
        box = self.box()
        with mock.patch.object(guard, 'require_wipeable'):
            results = box.uninstall_installs()
        self.assertEqual([who for who, _ in results], [' as pbuser', ' as root'])
        self.assertEqual([(user, script.split()[0]) for user, script in self.ran],
                         [('pbuser', '/usr/local/bin/pb'), (None, '/usr/local/bin/pb')])
        self.assertEqual((box.pb_installs, box.user, box.pb_path), ({}, None, '/usr/local/bin/pb'))

    def test_a_user_told_to_uninstall_with_sudo_does_and_that_run_is_judged(self):
        # Both wordings pb uses: the cleanup hint, and the admin-socket refusal naming the exact sudo command.
        for told in ('{"ok":false,"error":{"message":"Could not remove /usr/local/bin/pb: permission denied. '
                     'Run `sudo pb uninstall` to finish removing Paperboat."}}',
                     '{"ok":false,"error":{"message":"This needs an administrator. Run: sudo -- /usr/local/bin/pb '
                     'uninstall --confirmation \'UNINSTALL PAPERBOAT\' --hostname g07user-x --json --yes"}}'):
            with self.subTest(told=told[:40]):
                for sudo_code in (0, 1):
                    box = self.box()

                    def sh(script, sudo_code=sudo_code, box=box, told=told, **_):
                        self.ran.append((box.user, script))
                        if box.user and not script.startswith('sudo -n '):
                            return base.Result(1, told, '')
                        return base.Result(sudo_code if box.user else 0, told if box.user and sudo_code else '', '')
                    box.sh = sh
                    with mock.patch.object(guard, 'require_wipeable'):
                        results = box.uninstall_installs()
                    self.assertEqual([(who, done.code) for who, done in results],
                                     [(' as pbuser, then with sudo as pb said', sudo_code), (' as root', 0)])
                    self.assertEqual([(user, script.split()[0]) for user, script in self.ran],
                                     [('pbuser', '/usr/local/bin/pb'), ('pbuser', 'sudo'), (None, '/usr/local/bin/pb')])
                    # the retry is the exact elevated command pb printed: sudo -n -- <pb> uninstall ...
                    self.assertIn('sudo -n -- /usr/local/bin/pb uninstall --confirmation "UNINSTALL PAPERBOAT"',
                                  self.ran[1][1])

    def test_any_other_failed_uninstall_is_not_run_again(self):
        box = self.box()

        def sh(script, **_):
            self.ran.append((box.user, script))
            return base.Result(1, 'Failed: stop local daemon. Retry `pb uninstall`.', '')
        box.sh = sh
        with mock.patch.object(guard, 'require_wipeable'):
            results = box.uninstall_installs()
        self.assertEqual([who for who, _ in results], [' as pbuser', ' as root'])
        self.assertEqual(len(self.ran), 2)

    def test_an_exited_container_cannot_be_asked(self):
        box = self.box()
        box.host.probe.return_value = True
        box.host.run.return_value = base.Result(0, 'false\n', '')
        self.assertFalse(box.answers())
        box.host.run.return_value = base.Result(0, 'true\n', '')
        self.assertTrue(box.answers())

    def test_the_destructive_guard_comes_first(self):
        box = self.box(claimed_as=None)
        t = mock.Mock(record={'verdict': V.PASS, 'sabotage': ''})
        box.answers = lambda: True
        uninstall.check(t, box, mock.Mock(lease_end=None))
        self.assertEqual(self.ran, [])
        t.cleanup_failure.assert_not_called()
        self.assertIn('could not run: SetupError', t.note.call_args.args[1])


class ContainerUserLeftovers(unittest.TestCase):
    """The real in-container check, run by sh over a made-up filesystem: an ordinary user's directories count too."""

    def left(self, *present, xdg=None):
        with tempfile.TemporaryDirectory() as made:
            for path in present:
                (Path(made) / path.lstrip('/')).mkdir(parents=True)
                (Path(made) / path.lstrip('/') / 'a.file').write_text('content never read')
            script = re.sub(r'(?<![A-Za-z0-9_}.])/(root|home|run|tmp|var|etc|usr)/', lambda found: f'{made}/{found[1]}/',
                            ContainerDevice.INSIDE)
            environment = {'PATH': os.environ.get('PATH', '/usr/bin:/bin')}
            if xdg:
                environment['XDG_RUNTIME_DIR'] = made + xdg
            done = subprocess.run(['sh', '-c', script], capture_output=True, text=True, env=environment, timeout=60)
            self.assertNotIn('never read', done.stdout)
            # this machine's own processes are not the made-up one's
            return [line.replace(made, '') for line in done.stdout.splitlines() if not line.startswith('process ')]

    def one(self, path, **how):
        self.assertEqual(self.left(path, **how), [f'state {path} 2 entries'])

    def test_nothing_there_is_nothing_left(self):
        self.assertEqual(self.left(), [])

    def test_the_users_config(self):
        self.one('/home/pbuser/.config/paperboat')

    def test_the_users_state(self):
        self.one('/home/pbuser/.local/state/paperboat')

    def test_the_runtime_directory_xdg_names(self):
        self.one('/srv/xdg-1000/paperboat', xdg='/srv/xdg-1000')

    def test_the_default_xdg_runtime_directory(self):
        self.one('/run/user/1000/paperboat')

    def test_the_runtime_directory_without_xdg(self):
        self.one('/tmp/paperboat-1000')

    def test_roots_and_unrelated_tmp_names_are_not_the_users(self):
        self.assertEqual(self.left('/tmp/paperboat-0', '/tmp/paperboat-notes', '/run/user/0/paperboat'), [])


class TeamMemberDeletion(unittest.TestCase):
    """Deleting an account takes its machines off the server: not before cleanup has checked them."""

    def deletions(self, owner_first):
        t = T(synthetic(lambda t: None), P.MACOS, 'run', 1, Path(tempfile.mkdtemp()))
        order = []

        class Account:
            def __init__(self, role):
                self.role = role

            def delete(self):
                order.append(self.role)
        owner, member = Account('owner'), Account('member')
        for account in (owner, member) if owner_first else (member, owner):
            t.cleanup(account.delete, f'delete {account.role}')
        t.cleanup(lambda: order.append('machine released'), 'a machine')
        teams.leaves_before(t, member, owner)
        t.run_cleanups()
        return order

    def test_a_later_member_is_already_deleted_first_and_after_the_machines(self):
        self.assertEqual(self.deletions(owner_first=True), ['machine released', 'member', 'owner'])

    def test_a_member_older_than_the_owner_is_moved_in_front(self):
        self.assertEqual(self.deletions(owner_first=False)[0], 'member')


if __name__ == '__main__':
    unittest.main()
