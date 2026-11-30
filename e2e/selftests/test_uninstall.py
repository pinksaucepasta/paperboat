"""Cleanup's `pb uninstall` check: a product failure only where pb had a fair chance, judged on the machine as the test
left it. Real drivers and the real claim and verdict code over a scripted shell. No ssh, no runners."""
from pathlib import Path
import tempfile
import time
import unittest
from unittest import mock

from e2e.core import platforms as P, verdict as V
from e2e.core.context import T
from e2e.fixtures import devices, teams, uninstall
from e2e.platforms import base, guard, linux, windows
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


class Shell:
    """What the scripted machine answers; every command is kept in order."""

    def script(self, host):
        self.sent, self.left, self.after, self.code = [], [], [], 0
        self.during_uninstall = lambda: None
        self.stderr = ''
        self.listing_text = '/home/runner/.local/state/paperboat/foreign.file'

    def sh(self, script, timeout=60, input=None, env=None, **_):
        self.sent.append(script)
        if script == self.LEFTOVERS:
            return base.Result(0, ''.join(line + '\n' for line in self.left), '')
        if UNINSTALL in script:
            if self.pb_there:
                self.during_uninstall()
                self.left = list(self.after)
                self.pb_there = bool(self.code)
                return base.Result(self.code, 'the receipt', self.stderr)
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
                        mock.patch.object(windows, 'time', Clock())):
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

    def assert_not_judged(self, record, why, verdict=V.PASS):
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
        listed = [line for line in self.machine.sent if 'foreign' not in line and ' find ' in line]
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


class AsTheTestLeftIt(Cell):
    def order(self, device):
        kinds = {device.LEFTOVERS: 'leftovers', device.PURGE: 'PURGE', 'END THE TEST SESSION': 'end sessions'}
        return [kinds.get(line, 'uninstall' if UNINSTALL in line else line) for line in device.sent]

    def check_order(self):
        def body(t, device):
            device._offline = ['user paperboat-hostd.service']  # the test stopped the service
            device._procs.append(Session(device.sent))
            device.sent.clear()
        with mock.patch.object(self.driver, 'come_online', autospec=True,
                               side_effect=lambda device: self.assertIsNone(device._offline)):
            record = self.run_cell(body)
        self.assertEqual(record['verdict'], V.PASS, record['reason'])
        sent = self.order(self.machine)
        # nothing before uninstall: no restart, kill, stop or purge; after it the harness only reads, and its later
        # `if pb is there, uninstall` finds nothing to run
        self.assertEqual(sent, ['uninstall', 'end sessions', 'leftovers', 'uninstall', 'leftovers'])

    def test_linux_uninstall_runs_first_on_the_stopped_service(self):
        self.check_order()


class AsTheTestLeftItOnWindows(AsTheTestLeftIt):
    driver = Windows


class NotJudged(Cell):
    def test_a_setup_fail_cell_stays_setup_fail(self):
        def body(t, device):
            device.after, device.code = [STATE], 1
            raise V.SetupError('no account')
        self.assert_not_judged(self.run_cell(body), 'SETUP-FAIL', verdict=V.SETUP_FAIL)

    def test_a_machine_that_does_not_answer(self):
        def body(t, device):
            device.after = [STATE]
            device.host.probe.return_value = False
        self.assert_not_judged(self.run_cell(body), 'does not answer')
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

    def test_a_sabotage_run(self):
        record = self.run_cell(lambda t, device: setattr(device, 'after', [STATE]), broken='x')
        self.assert_not_judged(record, 'sabotage')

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


class StraightAfterItReturns(unittest.TestCase):
    """Linux and macOS: `pb uninstall` is done when it returns, so nothing is given time to disappear."""

    def read(self, sessions, *answers):
        device = LinuxDevice('x', P.LINUX, mock.Mock())
        device.leftovers = mock.Mock(side_effect=list(answers))
        with mock.patch.object(base, 'time', Clock()):
            return device.remaining_after_uninstall(sessions), device.leftovers.call_count

    def test_what_is_there_at_once_is_left_behind(self):
        self.assertEqual(self.read(0, [STATE], []), ([STATE], 1))
        self.assertEqual(self.read(0, ['process 7 pb'], []), (['process 7 pb'], 1))

    def test_only_processes_of_sessions_the_harness_just_ended_get_a_moment(self):
        with mock.patch.object(base, 'SESSIONS_END', 1000):
            self.assertEqual(self.read(1, ['process 7 pb'], []), ([], 2))
            self.assertEqual(self.read(1, [STATE], []), ([STATE], 1))


class TheWindowsHelper(Cell):
    """Windows finishes uninstalling after the command returns: its helper is waited for, bounded, before anything is
    called left behind."""
    driver = Windows

    def helper(self, state, left=(), code=0, running='False'):
        def body(t, device):
            device.after, device.code = list(left), code
            device.stderr = (f'pbe2e-uninstall-helper state={state} running={running} seconds=12 '
                             'status={"state":"' + state + '"}\r\n')
            device.sent.clear()
        return self.run_cell(body)

    def test_a_finished_helper_is_judged_at_once_and_its_time_is_recorded(self):
        record = self.helper('completed')
        self.assertEqual(record['verdict'], V.PASS, record['reason'])
        note = next(v for k, v in record['notes'].items() if k.startswith('uninstall_finished_'))
        self.assertIn('state completed, process gone, 12s after pb uninstall returned (limit 360s)', note)

    def test_what_a_finished_helper_leaves_is_left_behind_without_more_waiting(self):
        record = self.helper('completed', left=[r'state C:\Users\r\AppData\Local\Paperboat'])
        self.assertEqual(record['verdict'], V.FAIL)
        self.assertIn('12s after pb uninstall returned', record['failed_steps'][0]['reason'])
        sent = self.machine.sent
        purge = sent.index(self.machine.PURGE)
        self.assertEqual(sent[:purge].count(self.machine.LEFTOVERS), 2)  # the check's one look, and cleanup's first

    def test_a_helper_that_has_not_finished_within_the_limit_fails(self):
        record = self.helper('removing', code=1, running='True')
        self.assertEqual(record['verdict'], V.FAIL)
        self.assertIn('state removing, process still running', record['reason'])

    def test_a_status_that_cannot_be_read_is_not_judged(self):
        self.assert_not_judged(self.helper('unreadable', code=1), 'status file could not be read')

    def test_the_script_waits_for_a_final_state_and_the_process_up_to_the_limit(self):
        self.helper('completed')
        script = next(line for line in self.machine.sent if UNINSTALL in line)
        for part in ('completion_status_path', "'completed', 'failed', 'timed_out'", "-Name 'paperboat-uninstall-helper'",
                     '$w.Elapsed.TotalSeconds -ge 360', 'ConvertTo-Json -Compress'):
            self.assertIn(part, script)


class WhatCountsAsInstalled(unittest.TestCase):
    def test_only_an_installer_that_exits_zero(self):
        for code, want in ((1, {}), (0, {None: '"$HOME/.local/bin/pb"'})):
            device = LinuxDevice('x', P.LINUX, mock.Mock())
            with mock.patch.object(device, 'prepare_service_manager'), \
                    mock.patch.object(device, 'piped_installer', return_value=base.Result(code, '', '')):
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
        box.pb_path = '/home/pbuser/.local/bin/pb'
        box.installed('pbuser')
        return box

    def test_each_users_pb_is_uninstalled_as_that_user_roots_last(self):
        box = self.box()
        with mock.patch.object(guard, 'require_wipeable'):
            results = box.uninstall_installs()
        self.assertEqual([who for who, _ in results], [' as pbuser', ' as root'])
        self.assertEqual([(user, script.split()[0]) for user, script in self.ran],
                         [('pbuser', '/home/pbuser/.local/bin/pb'), (None, '/usr/local/bin/pb')])
        self.assertEqual((box.pb_installs, box.user, box.pb_path), ({}, None, '/home/pbuser/.local/bin/pb'))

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
