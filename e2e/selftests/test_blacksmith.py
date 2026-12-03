"""Blacksmith VMs are paid by the minute: asked for only when no free host will do, and destroyed on every way out. The
runner tool is a fake executable with scripted answers, so the process, process group and signal handling are the real
ones. No real runner call is made."""
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

from e2e.core import config, meta, platforms as P, runner, verdict as V
from e2e.core.cell import CellTimeout
from e2e.core import context
from e2e.core.context import T
from e2e.fixtures import blacksmith, devices, hostbudget, pool
from e2e.fixtures import devices as devices_module
from e2e.selftests import test_mac_last as mac_last

FAKE = r'''#!{python}
import json, os, signal, sys, time
from pathlib import Path
home = Path({home!r})
args = sys.argv[1:]
command = args[0]
(home / 'cwd').write_text(os.getcwd())
with open(home / 'calls.jsonl', 'a') as log:
    log.write(json.dumps(args) + '\n')
script = json.loads((home / 'script.json').read_text())
queue = script.get(command) or [{{}}]
step = queue.pop(0) if len(queue) > 1 else queue[0]
script[command] = queue
(home / 'script.json').write_text(json.dumps(script))
if step.get('on_term') is not None:
    def term(*_):
        print(step['on_term'], file=sys.stderr, flush=True)
        sys.exit(130)
    signal.signal(signal.SIGTERM, term)
print(step.get('err', ''), file=sys.stderr, flush=True)
(home / ('in-' + command)).write_text('')
time.sleep(step.get('sleep', 0))
locks = home / 'locks'
if step.get('lock'):
    (locks / step['lock']).mkdir(parents=True, exist_ok=True)
    (locks / step['lock'] / 'owner').write_text(step.get('holder', args[-1]) + '\n')
    kind, slot = step['lock'].rsplit('-', 1)
    claims = home / 'ssh' / (kind + '-claims')
    claims.mkdir(parents=True, exist_ok=True)
    (claims / (slot + '.lease')).write_text('1000 2\n')
    (claims / (slot + '.ondemand')).write_text('8200\n')
if command == 'free' and step.get('code', 0) in (0, 7):
    (locks / args[1] / 'owner').unlink(missing_ok=True)
for key, suffix in (('redispatch', '.ondemand'), ('renoted', '.lease'), ('destroyed', '.ondemand')):
    if step.get(key) is not None:
        kind, slot = args[1].rsplit('-', 1)
        (home / 'ssh' / (kind + '-claims') / (slot + suffix)).write_text(step[key])
if step.get('out'):
    print(step['out'])
sys.exit(step.get('code', 0))
'''


class Fake:
    """A fake runner tool in its own directory, which also is the board's lock directory and the pool's ssh notes."""

    def __init__(self, case, home=None, **script):
        if home is None:
            directory = tempfile.TemporaryDirectory()
            case.addCleanup(directory.cleanup)
            home = Path(directory.name)
        self.home = home
        (home / 'locks').mkdir(exist_ok=True)
        path = home / 'runner'
        path.write_text(FAKE.format(python=sys.executable, home=str(home)))
        path.chmod(0o755)
        self.script(**script)
        for patcher in (mock.patch.dict('os.environ', {'E2E_BLACKSMITH_TOOL': str(path), 'E2E_RUN_DIR': str(home / 'run'),
                                                       'E2E_BLACKSMITH_MAX': ''}),
                        mock.patch.object(pool, 'LOCKS', home / 'locks'), mock.patch.object(pool, 'SSH_DIR', home / 'ssh'),
                        mock.patch.object(blacksmith, 'FREE_RETRY', 0), mock.patch.object(blacksmith, 'FREE_PATIENCE', 0)):
            patcher.start()
            case.addCleanup(patcher.stop)

    def script(self, **script):
        (self.home / 'script.json').write_text(json.dumps(script))

    def calls(self, command=None):
        try:
            lines = (self.home / 'calls.jsonl').read_text().splitlines()
        except FileNotFoundError:
            return []
        return [call for call in map(json.loads, lines) if command in (None, call[0])]


def takes_ok(name='winpool-13', **more):
    return [dict({'out': name, 'lock': name}, **more)]


def cell(case, directory, platform=P.WINDOWS):
    test = mac_last.synthetic(lambda t: None)
    return T(test, platform, 'run', 1, Path(tempfile.mkdtemp(dir=directory)))


def ask(t, need=3000, purpose='golden G-12 windows#1 abc machine windows'):
    return blacksmith.OnDemand(t, t.platform, need, purpose)


class Take(unittest.TestCase):
    def take(self, step, free=None, need=3000):
        self.fake = Fake(self, take=[step], free=free or [{}])
        self.t = cell(self, self.fake.home)
        self.asking = ask(self.t, need)
        return self.asking.take()

    def take_steps(self, steps):
        self.fake = Fake(self, take=steps, free=[{}])
        self.t = cell(self, self.fake.home)
        return ask(self.t).take()

    def entry(self):
        self.assertEqual(len(self.t.blacksmith), 1)
        self.assertEqual(json.loads((self.t.dir / 'blacksmith.json').read_text()), self.t.blacksmith)
        return self.t.blacksmith[0]

    def freed_names(self):
        return [call[1] for call in self.fake.calls('free')]

    def test_exit_0_holds_the_named_vm(self):
        vm = self.take(takes_ok(err='winpool: waiting for SSH on the Blacksmith runner winpool-13…')[0])
        self.assertEqual(vm.name, 'winpool-13')
        self.assertEqual(self.fake.calls('take'), [['take', '--min', '50', '--blacksmith', 'windows',
                                                    'golden G-12 windows#1 abc machine windows']])
        self.assertEqual((self.entry()['host'], self.entry()['state']), ('winpool-13', 'held'))
        self.assertEqual(self.freed_names(), [])
        vm.release()

    def test_one_claim_asks_once(self):
        self.take({'code': 3})
        self.assertIsNone(self.asking.take())
        self.assertEqual(len(self.fake.calls('take')), 1)

    def test_exit_2_and_3_leave_nothing_to_free(self):
        cancelled = ('winpool: waiting for SSH on the Blacksmith runner winpool-13…\nwinpool-13: cancelled run 7, its '
                     'VM ends\nwinpool-13 did not answer within 240 s and was cancelled')
        for step in ({'code': 2}, {'code': 3}, {'code': 3, 'err': cancelled}):
            with self.subTest(step=step):
                self.assertIsNone(self.take(step))
                self.assertEqual(self.entry()['state'], 'not started')
                self.assertEqual(self.freed_names(), [])
                self.assertEqual(self.t.leftovers, [])
                self.assertIn(f'exit {step["code"]}', self.asking.why)

    def test_a_cancel_that_failed_is_freed(self):
        err = ('winpool: waiting for SSH on the Blacksmith runner winpool-13…\ncould not make sure winpool-13 is '
               'destroyed\nwinpool-13 did not answer within 240 s and was cancelled')
        self.assertIsNone(self.take({'code': 3, 'err': err}))
        self.assertEqual(self.freed_names(), ['winpool-13'])
        self.assertEqual(self.entry()['state'], 'freed')

    def test_exit_5_after_the_vm_started_frees_the_unlocked_vm(self):
        self.assertIsNone(self.take({'code': 5, 'err': 'winpool: waiting for SSH on the Blacksmith runner winpool-14…'}))
        self.assertEqual(self.freed_names(), ['winpool-14'])
        self.assertEqual((self.entry()['host'], self.entry()['state']), ('winpool-14', 'freed'))
        self.assertEqual(len(self.fake.calls('take')), 1)

    def test_an_unknown_outcome_without_a_name_is_loud(self):
        for step in ({'code': 5}, {'code': 6}, {'code': 1}, {'out': 'nonsense'}):
            with self.subTest(step=step):
                self.assertIsNone(self.take(step))
                self.assertEqual(self.entry()['state'], 'unconfirmed')
                self.assertIn(blacksmith.LOUD, self.t.leftovers[0])

    def test_any_other_failure_frees_the_lock_that_carries_our_purpose(self):
        for step in ({'code': 1, 'lock': 'winpool-13'}, {'out': 'nonsense', 'lock': 'winpool-13'}):
            with self.subTest(step=step):
                self.assertIsNone(self.take(step))
                self.assertEqual(self.freed_names(), ['winpool-13'])
                self.assertEqual(self.entry()['state'], 'freed')

    def test_a_name_of_the_other_os_is_not_taken_over(self):
        self.assertIsNone(self.take({'out': 'macpool-2'}))
        self.assertEqual(self.freed_names(), [])

    def test_another_cells_lock_on_the_name_is_never_freed(self):
        step = {'code': 5, 'lock': 'winpool-13', 'holder': 'golden G-25 windows#2 other',
                'err': 'winpool: waiting for SSH on the Blacksmith runner winpool-13…'}
        self.assertIsNone(self.take(step))
        self.assertEqual(self.freed_names(), [])
        self.assertEqual(self.entry()['state'], 'unconfirmed')

    def test_a_take_that_hangs_is_stopped_as_a_group_so_the_pool_script_cancels(self):
        with mock.patch.object(blacksmith, 'TAKE_TIMEOUT', 3):
            self.assertIsNone(self.take({'sleep': 60, 'err': 'winpool: waiting for SSH on the Blacksmith runner winpool-13…',
                                         'on_term': 'winpool-13: cancelled run 9, its VM ends'}))
        self.assertEqual(self.entry()['state'], 'not started')
        self.assertEqual(self.freed_names(), [])

    def test_a_tool_that_cannot_run_started_nothing(self):
        Fake(self)
        t = cell(self, tempfile.gettempdir())
        with mock.patch.dict('os.environ', {'E2E_BLACKSMITH_TOOL': '/nonexistent/runner'}):
            self.assertIsNone(ask(t).take())
        self.assertEqual(t.blacksmith[0]['state'], 'not started')

    def test_one_take_may_queue_for_forty_minutes_behind_the_other_cells(self):
        self.assertEqual(blacksmith.TAKE_TIMEOUT, 2400)
        self.assertGreaterEqual(context.RUNNER_WAIT, blacksmith.TAKE_TIMEOUT)  # the cell's wait budget covers it

    def test_a_busy_start_lock_started_nothing_so_the_take_is_asked_again(self):
        busy = {'code': 1, 'err': 'linuxpool: start lock held for >600s'}
        vm = self.take_steps([busy, busy] + takes_ok('winpool-13'))
        self.assertEqual(vm.name, 'winpool-13')
        self.assertEqual(len(self.fake.calls('take')), 3)
        self.assertEqual(self.freed_names(), [])  # nothing was started by the failed asks, so nothing is freed

    def test_a_start_lock_that_stays_busy_ends_as_not_started_not_as_a_vm_that_may_run(self):
        busy = {'code': 1, 'err': 'linuxpool: start lock held for >600s'}
        with mock.patch.object(blacksmith, 'TAKE_TIMEOUT', 61):
            self.assertIsNone(self.take_steps([busy]))
        self.assertEqual(self.entry()['state'], 'not started')
        self.assertEqual(self.t.leftovers, [])

    def test_a_cell_longer_than_a_blacksmith_lease_asks_for_none(self):
        self.assertIsNone(self.take({}, need=156 * 60))
        self.assertEqual(self.fake.calls(), [])

    def test_the_time_the_take_lasts_is_runner_waiting(self):
        self.fake = Fake(self, take=[{'code': 3, 'sleep': 1}])
        t = cell(self, self.fake.home)
        before = t.runner_wait.left
        ask(t).take()
        self.assertGreaterEqual(before - t.runner_wait.left, 1)
        self.assertFalse(t.runner_wait.waiting)

    def test_the_tool_runs_in_the_harness_checkout_whatever_the_callers_directory(self):
        before = os.getcwd()
        self.addCleanup(os.chdir, before)
        os.chdir(tempfile.gettempdir())
        self.assertIsNone(self.take({'code': 3}))
        self.assertEqual(Path((self.fake.home / 'cwd').read_text()), config.REPO)

    def test_the_tool_is_never_the_wrapper_the_board_goes_through(self):
        with mock.patch.dict('os.environ', {'E2E_RUNNER_TOOL': '/some/wrapper', 'E2E_BLACKSMITH_TOOL': ''}):
            self.assertEqual(blacksmith.tool(), Path.home() / 'bin' / 'runner')


class Free(unittest.TestCase):
    def release(self, *answers, patience=0):
        self.fake = Fake(self, take=takes_ok(), free=list(answers))
        extra = mock.patch.object(blacksmith, 'FREE_PATIENCE', patience)
        extra.start()
        self.addCleanup(extra.stop)
        self.t = cell(self, self.fake.home)
        vm = ask(self.t).take()
        vm.release()
        vm.release()  # once is all: the second is nothing
        self.assertTrue(vm.done)
        return self.t.blacksmith[0]

    def count(self):
        return len(self.fake.calls('free'))

    def test_exit_0(self):
        entry = self.release({})
        self.assertEqual((entry['state'], self.count(), self.t.leftovers), ('freed', 1, []))
        self.assertIsInstance(entry['minutes'], float)

    def test_exit_5_is_tried_again_until_confirmed(self):
        entry = self.release({'code': 5}, {'code': 5}, {'code': 5}, {'code': 5}, {}, patience=60)
        self.assertEqual((entry['state'], self.count()), ('freed', 5))

    def test_without_patience_left_it_still_tries_three_times(self):
        entry = self.release({'code': 5})
        self.assertEqual((entry['state'], self.count()), ('unconfirmed', 3))

    def test_exit_7_removed_the_lock_and_is_still_run_again(self):
        entry = self.release({'code': 7}, {})
        self.assertEqual((entry['state'], self.count()), ('freed', 2))

    def test_an_unexpected_exit_is_tried_again(self):
        entry = self.release({'code': 1}, {})
        self.assertEqual((entry['state'], self.count()), ('freed', 2))

    def test_exit_3_is_left_alone_and_loud(self):
        entry = self.release({'code': 3})
        self.assertEqual((entry['state'], self.count(), entry['retryable']), ('unconfirmed', 1, False))
        self.assertIn(blacksmith.LOUD, self.t.leftovers[0])
        self.assertIn('winpool-13', self.t.leftovers[0])
        self.assertNotIn('PB_BOARD_HELD', os.environ)

    def test_never_confirmed_is_loud_in_the_leftovers(self):
        entry = self.release({'code': 7, 'err': 'its Blacksmith VM may still run'})
        self.assertEqual((entry['state'], self.count(), entry['retryable']), ('unconfirmed', 3, True))
        self.assertIn('may still run', self.t.leftovers[0])
        self.assertEqual(len(self.t.leftovers), 1)

    def test_a_slot_with_a_newer_vm_is_not_freed_a_second_time(self):
        entry = self.release({'code': 7, 'redispatch': '9900\n'}, {})
        self.assertEqual((entry['state'], self.count(), entry['retryable']), ('unconfirmed', 1, False))

    def test_the_keep_loop_rewriting_the_lease_note_does_not_stop_the_free(self):
        entry = self.release({'code': 7, 'renoted': '1234 2\n'}, {})
        self.assertEqual((entry['state'], self.count()), ('freed', 2))

    def test_an_emptied_mark_is_not_a_newer_vm_and_means_the_vm_is_gone(self):
        entry = self.release({'code': 7, 'destroyed': ''}, {})
        self.assertEqual((entry['state'], self.count(), self.t.leftovers), ('freed', 1, []))
        self.assertIn('destroyed', entry['detail'])

    def test_a_free_that_timed_out_but_destroyed_the_vm_is_not_tried_again(self):
        entry = self.release({'code': 1, 'destroyed': ''})
        self.assertEqual((entry['state'], self.count()), ('freed', 1))

    def test_a_mark_that_is_still_set_keeps_the_retries_and_the_loud_warning(self):
        entry = self.release({'code': 7}, {'code': 7}, {'code': 7})
        self.assertEqual((entry['state'], self.count()), ('unconfirmed', 3))
        self.assertIn(blacksmith.LOUD, self.t.leftovers[0])

    def test_another_holders_lock_is_not_freed(self):
        self.fake = Fake(self, take=takes_ok())
        t = cell(self, self.fake.home)
        vm = ask(t).take()
        (pool.LOCKS / 'winpool-13' / 'owner').write_text('someone else\n')
        vm.release()
        self.assertEqual(self.fake.calls('free'), [])
        self.assertEqual(t.blacksmith[0]['state'], 'unconfirmed')

    def test_renewals_use_the_same_tool_and_stop_before_the_free(self):
        self.fake = Fake(self, take=takes_ok(), renew=[{}])
        t = cell(self, self.fake.home)
        with mock.patch.object(pool, 'RENEW_SECONDS', 0.05):
            vm = ask(t).take()
            deadline = time.monotonic() + 20
            while not self.fake.calls('renew') and time.monotonic() < deadline:
                time.sleep(0.05)
            vm.release()
        self.assertEqual(self.fake.calls('renew')[0], ['renew', 'winpool-13', str(pool.HOLD_MINUTES)])
        self.assertEqual(self.fake.calls()[-1], ['free', 'winpool-13'])


class Cap(unittest.TestCase):
    def test_zero_turns_it_off(self):
        fake = Fake(self, take=takes_ok())
        t = cell(self, fake.home)
        with mock.patch.dict('os.environ', {'E2E_BLACKSMITH_MAX': '0'}):
            asking = ask(t)
            self.assertIsNone(asking.take())
        self.assertEqual((fake.calls(), t.blacksmith), ([], []))
        self.assertIn('is 0', asking.why)

    def test_the_default_is_two_and_a_bad_value_is_a_setup_error(self):
        with mock.patch.dict('os.environ', {'E2E_BLACKSMITH_MAX': ''}):
            self.assertEqual(blacksmith.limit(), blacksmith.DEFAULT_MAX)
        with mock.patch.dict('os.environ', {'E2E_BLACKSMITH_MAX': '-1'}), self.assertRaises(V.SetupError):
            blacksmith.limit()

    def test_the_cap_counts_across_the_cells_of_a_run_and_a_full_one_is_asked_again(self):
        fake = Fake(self, take=[{'out': 'winpool-13', 'lock': 'winpool-13'}, {'out': 'winpool-14', 'lock': 'winpool-14'}])
        with mock.patch.dict('os.environ', {'E2E_BLACKSMITH_MAX': '1'}):
            first = ask(cell(self, fake.home), purpose='one').take()
            waiting = ask(cell(self, fake.home), purpose='two')
            self.assertIsNone(waiting.take())
            self.assertFalse(waiting.used)
            self.assertEqual(len(fake.calls('take')), 1)
            first.release()
            second = waiting.take()
        self.assertEqual(second.name, 'winpool-14')
        second.release()

    def test_a_vm_not_confirmed_destroyed_keeps_its_place_until_it_must_be_gone(self):
        with tempfile.TemporaryDirectory() as home:
            slot = blacksmith.Slot.take(Path(home), 1)
            slot.close(destroyed=False)
            self.assertIsNone(blacksmith.Slot.take(Path(home), 1))
            with mock.patch.object(blacksmith.time, 'time', return_value=time.time() + blacksmith.IDLE_END + 5):
                again = blacksmith.Slot.take(Path(home), 1)
            self.assertIsNotNone(again)
            again.close(destroyed=True)
            self.assertIsNotNone(blacksmith.Slot.take(Path(home), 1))

    def test_a_dead_cell_keeps_its_place_only_as_long_as_its_vm_can_live(self):
        with tempfile.TemporaryDirectory() as home:
            code = ('import sys; from pathlib import Path; from e2e.fixtures import blacksmith\n'
                    f'assert blacksmith.Slot.take(Path({home!r}), 1)')
            subprocess.run([sys.executable, '-c', code], cwd=runner.ROOT, check=True, timeout=60)
            self.assertIsNone(blacksmith.Slot.take(Path(home), 1))
            with mock.patch.object(blacksmith.time, 'time', return_value=time.time() + blacksmith.IDLE_END + 5):
                self.assertIsNotNone(blacksmith.Slot.take(Path(home), 1))


class World(mac_last.World):
    """test_mac_last's world with the fake Blacksmith tool beside it. `busy` kinds have no free pool host."""

    def __init__(self, case, busy=('winpool', 'macpool'), **script):
        super().__init__(case)
        self.busy = busy
        self.fake = Fake(case, home=self.directory, **dict({'take': takes_ok(), 'free': [{}]}, **script))
        self.locks = self.directory / 'locks'
        real = blacksmith.call

        def call(arguments, timeout):
            self.events.append(('paid', arguments[0]))
            return real(arguments, timeout)
        patcher = mock.patch.object(blacksmith, 'call', call)
        patcher.start()
        case.addCleanup(patcher.stop)

    def tool(self, command, *arguments, **keywords):
        done = super().tool(command, *arguments, **keywords)
        if command == 'board':
            done.stdout = ''.join(line for line in done.stdout.splitlines(keepends=True)
                                  if not line.startswith(tuple(f'{kind}-' for kind in self.busy)))
        return done

    def run(self, body, platform=P.WINDOWS, wait=0, arm=False):
        test = meta.golden('G-12', title='t', platforms=(platform,), asserts=['a'], timeout=60,
                           breaks={'x': 'break x'})(body).golden
        t = self.cell(test, platform)
        t.runner_wait.left = wait
        if not arm:
            return t, t.execute()
        armed = [True]

        def expire(number, frame):  # core/cell.py's handler: the deadline raises once
            if armed[0]:
                armed[0] = False
                raise CellTimeout(f'deadline reached (signal {number})')
        write = t._write

        def write_and_disarm(record):
            armed[0] = False
            write(record)
        t._write = write_and_disarm
        before = signal.signal(signal.SIGTERM, expire)
        try:
            return t, t.execute()
        finally:
            signal.signal(signal.SIGTERM, before)

    def order(self):
        """Frees in the order they happened: the paid VM's and the pool hosts'."""
        return ['paid' if event == ('paid', 'free') else event[1] for event in self.events
                if event == ('paid', 'free') or event[0] == 'free']


def with_peer(t):
    t.account()
    t.device('peer', platform=P.LINUX)
    return t.device('machine')


def terminate_when(path):
    """SIGTERM to this process as soon as the fake tool is inside the command."""
    def watch():
        deadline = time.monotonic() + 30
        while not path.exists() and time.monotonic() < deadline:
            time.sleep(0.02)
        if path.exists():
            os.kill(os.getpid(), signal.SIGTERM)
    thread = threading.Thread(target=watch, daemon=True)
    thread.start()
    return thread


class WholeCell(unittest.TestCase):
    def assert_freed_first(self, world, record):
        self.assertEqual(world.order()[0], 'paid', world.events)
        self.assertEqual(len(world.fake.calls('free')), 1)
        self.assertEqual([entry['state'] for entry in record['blacksmith']], ['freed'])
        self.assertEqual(record['blacksmith'][0]['host'], 'winpool-13')
        self.assertIn('minutes', record['blacksmith'][0])
        self.assertEqual(list((world.locks).glob('*/owner')), [])

    def test_a_pass_destroys_the_vm_before_the_other_hosts_and_records_it(self):
        world = World(self)
        t, record = world.run(lambda t: with_peer(t) and None)
        self.assertEqual(record['verdict'], V.PASS, record['reason'])
        self.assert_freed_first(world, record)
        self.assertEqual(json.loads((t.dir / 'result.json').read_text())['blacksmith'], record['blacksmith'])
        self.assertEqual(record['leftovers'], [])
        take = world.events.index(('paid', 'take'))
        self.assertEqual([e for e in world.events[:take] if e[0] == 'take'][-1][1].split('-')[0], 'linuxpool')

    def test_a_fail_takes_the_vms_evidence_then_destroys_it_before_any_other_hosts(self):
        world = World(self)

        def body(t):
            with_peer(t)
            t.check(False, 'the product failed')
        _, record = world.run(body)
        self.assertEqual(record['verdict'], V.FAIL)
        self.assert_freed_first(world, record)
        freed = world.events.index(('paid', 'free'))
        self.assertEqual([e[1] for e in world.events[:freed] if e[0] == 'collect'], [P.WINDOWS])

    def failed_prepare(self, problem, verdict):
        world = World(self)

        def ensure_clean(t, device):
            if device.platform == P.WINDOWS:
                raise problem
        with mock.patch.object(devices, 'ensure_clean', ensure_clean):
            _, record = world.run(lambda t: with_peer(t) and None)
        self.assertEqual(record['verdict'], verdict, record['reason'])
        self.assert_freed_first(world, record)
        self.assertEqual(len(world.fake.calls('take')), 1)
        return record

    def test_a_vm_the_cell_rejects_is_destroyed(self):
        record = self.failed_prepare(V.SetupError('earlier pb state would not go'), V.SETUP_FAIL)
        self.assertIn('no usable winpool runner', record['reason'])
        self.assertIn('earlier pb state', record['reason'])

    def test_a_prepare_that_breaks_or_meets_the_deadline_destroys_it(self):
        self.failed_prepare(RuntimeError('broke'), V.SETUP_FAIL)
        self.failed_prepare(CellTimeout('deadline'), V.SETUP_FAIL)

    def test_the_lease_need_rule_holds_for_a_blacksmith_vm(self):
        world = World(self)

        def require_lease(host, name, need, log):
            if name.startswith('winpool'):
                raise V.SetupError('its lease end is unknown')
            return 9000
        with mock.patch.object(pool, 'require_lease', require_lease):
            _, record = world.run(lambda t: with_peer(t) and None)
        self.assertEqual(record['verdict'], V.SETUP_FAIL)
        self.assert_freed_first(world, record)

    def test_sigterm_during_the_take_waits_for_it_then_destroys_the_vm(self):
        world = World(self, take=takes_ok(sleep=1.5))
        reached = []

        def body(t):
            with_peer(t)
            reached.append(True)
        sender = terminate_when(world.directory / 'in-take')
        _, record = world.run(body, arm=True)
        sender.join(30)
        self.assertEqual((record['verdict'], reached), (V.SETUP_FAIL, []))
        self.assertIn('deadline reached', record['reason'])
        self.assert_freed_first(world, record)

    def test_sigterm_during_the_free_does_not_cut_it_short(self):
        world = World(self, free=[{'sleep': 1.5}])

        def body(t):
            t.device('peer', platform=P.LINUX)
            t.device('machine')
        sender = terminate_when(world.directory / 'in-free')
        _, record = world.run(body, arm=True)
        sender.join(30)
        self.assert_freed_first(world, record)

    def test_sigterm_during_the_body_destroys_the_vm(self):
        world = World(self)

        def body(t):
            with_peer(t)
            os.kill(os.getpid(), signal.SIGTERM)
            time.sleep(5)
        _, record = world.run(body, arm=True)
        self.assertNotEqual(record['verdict'], V.PASS)
        self.assertIn('deadline reached', record['reason'])
        self.assert_freed_first(world, record)

    def test_a_vm_whose_claim_never_got_its_cleanup_is_destroyed_before_the_other_hosts(self):
        world = World(self)
        watch = T.watch_runner

        def watch_runner(t, found):
            if found.name.startswith('winpool'):
                raise CellTimeout('between the claim and its cleanup')
            watch(t, found)
        with mock.patch.object(T, 'watch_runner', watch_runner):
            _, record = world.run(lambda t: with_peer(t) and None)
        self.assertEqual(record['verdict'], V.SETUP_FAIL)
        self.assert_freed_first(world, record)

    def test_no_host_is_claimed_while_a_blacksmith_vm_is_held(self):
        world = World(self)

        def body(t):
            t.device('machine')
            t.device('peer', platform=P.LINUX)
        _, record = world.run(body)
        self.assertEqual(record['verdict'], V.SETUP_FAIL)
        self.assertIn('while it holds the Blacksmith VM winpool-13', record['reason'])
        self.assertEqual([entry['state'] for entry in record['blacksmith']], ['freed'])

    def test_a_cell_with_an_unconfirmed_free_says_so_in_its_result(self):
        world = World(self, free=[{'code': 7}])
        _, record = world.run(lambda t: with_peer(t) and None)
        self.assertEqual(record['verdict'], V.PASS)
        self.assertEqual(record['blacksmith'][0]['state'], 'unconfirmed')
        self.assertIn(blacksmith.LOUD, record['leftovers'][0])
        self.assertEqual(len([name for name in world.order() if name != 'paid']), 2)  # the other hosts are still freed

    def test_a_free_pool_host_means_no_paid_one(self):
        for platform, kind in ((P.WINDOWS, 'winpool'), (P.MACOS, 'macpool')):
            with self.subTest(platform=platform):
                world = World(self, busy=())
                _, record = world.run(lambda t: with_peer(t) and None, platform=platform)
                self.assertEqual(record['verdict'], V.PASS, record['reason'])
                self.assertEqual(world.fake.calls(), [])
                self.assertNotIn('blacksmith', record)
                self.assertTrue(world.takes()[-1].startswith(kind))

    def test_only_after_every_free_pool_host_was_tried(self):
        world = World(self, busy=())
        tried = []

        def ensure_clean(t, device):
            if device.platform == P.WINDOWS and 'winpool-13' not in device.label:
                tried.append(device.label)
                raise V.SetupError('dirty')
        with mock.patch.object(devices, 'ensure_clean', ensure_clean):
            _, record = world.run(lambda t: with_peer(t) and None)
        self.assertEqual(record['verdict'], V.PASS, record['reason'])
        self.assertEqual(len(tried), 9)
        self.assertEqual(len([e for e in world.events[:world.events.index(('paid', 'take'))]
                              if e[0] == 'take' and e[1].startswith('winpool')]), 9)

    def test_a_macos_cell_gets_a_blacksmith_mac_last(self):
        world = World(self, take=takes_ok('macpool-1'))
        _, record = world.run(lambda t: with_peer(t) and None, platform=P.MACOS)
        self.assertEqual(record['verdict'], V.PASS, record['reason'])
        self.assertEqual(world.fake.calls('take')[0][3:5], ['--blacksmith', 'macos'])
        self.assertEqual(world.order()[0], 'paid')

    def test_linux_is_never_bought(self):
        world = World(self, busy=('linuxpool',))
        _, record = world.run(lambda t: t.device('machine') and None, platform=P.LINUX)
        self.assertEqual(record['verdict'], V.SETUP_FAIL)
        self.assertEqual(world.fake.calls(), [])

    def test_turned_off_the_claim_ends_as_before(self):
        world = World(self)
        with mock.patch.dict('os.environ', {'E2E_BLACKSMITH_MAX': '0'}):
            _, record = world.run(lambda t: with_peer(t) and None)
        self.assertEqual(record['verdict'], V.SETUP_FAIL)
        self.assertIn('E2E_BLACKSMITH_MAX is 0', record['reason'])
        self.assertEqual(world.fake.calls(), [])


class EveryWindowsRow(unittest.TestCase):
    """A Windows row can be given a Blacksmith VM, so it must claim its one Windows host after every other host."""

    def test_the_windows_host_is_the_last_one_claimed(self):
        rows = {test_id: test for test_id, test in meta.collect().items() if P.WINDOWS in test.platforms}
        self.assertGreaterEqual(len(rows), 15)
        for test_id, test in sorted(rows.items()):
            for broken in ('', *test.breaks):
                with self.subTest(row=test_id, broken=broken):
                    world = mac_last.World(self)
                    t = world.cell(test, P.WINDOWS, broken=broken)
                    patches = world.row_fakes() + [mock.patch.object(T, 'step', mac_last.stop_at_the_first_step)]
                    for patch in patches:
                        patch.start()
                    try:
                        with self.assertRaises(mac_last.FirstStep):
                            test.body(t)
                    finally:
                        for patch in reversed(patches):
                            patch.stop()
                        t.run_cleanups()
                    takes = world.takes()
                    self.assertEqual([name for name in takes if name.startswith('winpool-')], takes[-1:],
                                     f'{test_id} must claim exactly one Windows host, before its first step and last: '
                                     f'{takes}')


class Sweep(unittest.TestCase):
    """The run's process, after a cell was killed."""

    def left(self, case_entry=None, **script):
        self.fake = Fake(self, **dict({'take': takes_ok()}, **script))
        self.t = cell(self, self.fake.home)
        vm = ask(self.t).take()
        vm._stop.set()  # the process is gone, its renewals with it
        if case_entry:
            self.t.blacksmith[0].update(case_entry)
            blacksmith.save(self.t.dir, self.t.blacksmith)
        return blacksmith.sweep(self.t.dir)

    def test_a_vm_the_dead_cell_held_is_freed(self):
        entries = self.left()
        self.assertEqual(entries[0]['state'], 'freed')
        self.assertEqual(self.fake.calls('free'), [['free', 'winpool-13']])
        self.assertEqual(json.loads((self.t.dir / 'blacksmith.json').read_text()), entries)

    def test_dying_in_the_take_frees_what_it_locked_meanwhile(self):
        entries = self.left({'host': None, 'state': 'taking'})
        self.assertEqual((entries[0]['host'], entries[0]['state']), ('winpool-13', 'freed'))

    def test_dying_in_the_take_with_nothing_to_find_is_loud(self):
        self.fake = Fake(self)
        t = cell(self, self.fake.home)
        blacksmith.save(t.dir, [{'os': 'windows', 'host': None, 'purpose': 'p', 'mark': '', 'taken_at': 0,
                                 'state': 'taking', 'minutes': None, 'detail': '', 'retryable': True}])
        self.assertEqual(blacksmith.sweep(t.dir)[0]['state'], 'unconfirmed')
        self.assertEqual(self.fake.calls(), [])

    def test_what_is_settled_is_left_alone(self):
        self.assertEqual(self.left({'state': 'freed', 'retryable': False})[0]['state'], 'freed')
        self.assertEqual(self.fake.calls('free'), [])

    def test_no_file_means_no_vm(self):
        with tempfile.TemporaryDirectory() as empty:
            self.assertEqual(blacksmith.sweep(empty), [])

    def test_the_result_and_the_report_name_what_may_still_run(self):
        entries = self.left(free=[{'code': 7}])
        record = {'id': 'G-12', 'platform': 'windows', 'copy': 1, 'verdict': V.SETUP_FAIL, 'leftovers': []}
        said = []
        runner.record_spend(self.t.dir, record, entries, said.append)
        written = json.loads((self.t.dir / 'result.json').read_text())
        self.assertEqual(written['blacksmith'], entries)
        self.assertIn(blacksmith.LOUD, written['leftovers'][0])
        self.assertIn(blacksmith.LOUD, said[0])
        runner.record_spend(self.t.dir, record, entries, said.append)
        self.assertEqual(len(record['leftovers']), 1)
        report = '\n'.join(runner.spend_lines([record]))
        self.assertIn('Blacksmith runners', report)
        self.assertIn(f'**{blacksmith.LOUD}: 1 not confirmed destroyed', report)
        self.assertIn('winpool-13 (windows)', report)
        self.assertEqual(runner.spend_lines([{'id': 'G-12'}]), [])


def linux_takes(*numbers):
    return [{'out': f'linuxpool-{n}', 'lock': f'linuxpool-{n}'} for n in numbers]


class LinuxFallback(unittest.TestCase):
    """A reservation of Linux hosts asks for a paid VM per host no pool host could be, when the run's cap is set."""

    def setUp(self):
        self.world = None

    def world_of(self, cap='3', hold=0, **script):
        """`hold` pool hosts are free; the rest of the nine are another lane's."""
        self.world = World(self, busy=(), **dict({'take': linux_takes(11, 12, 13)}, **script))
        for number in range(1, 10 - hold):
            (self.world.locks / f'linuxpool-{number}').mkdir(parents=True, exist_ok=True)
            (self.world.locks / f'linuxpool-{number}' / 'owner').write_text('another lane\n')
        patch = mock.patch.dict('os.environ', {'E2E_BLACKSMITH_MAX': cap,
                                               'E2E_HOST_BUDGET': str(self.world.directory / 'budget.json')})
        patch.start()
        self.addCleanup(patch.stop)
        return self.world

    def cell(self, queue=0):
        test = meta.golden('G-12', title='t', platforms=(P.LINUX,), asserts=['a'], timeout=60,
                           breaks={'x': 'break x'})(lambda t: None).golden
        t = self.world.cell(test, P.LINUX)
        t.runner_wait = context.RunnerWait(queue_seconds=queue)
        return t

    def reserve(self, t, count, prepare=lambda claim: None):
        return hostbudget.reserve(t, count, 3000, 'golden G-12 linux#1 abc linux x%d' % count, prepare)

    def test_no_free_pool_host_takes_one_vm_per_missing_host_and_records_each(self):
        world = self.world_of()
        t = self.cell()
        claims = self.reserve(t, 2)
        self.assertEqual([claim.name for claim in claims], ['linuxpool-11', 'linuxpool-12'])
        self.assertTrue(all(isinstance(claim, blacksmith.VM) and claim.deferred for claim in claims))
        takes = world.fake.calls('take')
        self.assertEqual([call[1:4] for call in takes], [['--min', '50', '--blacksmith']] * 2)
        self.assertEqual([call[4] for call in takes], ['linux', 'linux'])
        purposes = [call[5] for call in takes]
        self.assertEqual(len(set(purposes)), 2, purposes)  # one lock owner each: a failed take never frees the other's VM
        self.assertEqual([(entry['os'], entry['host'], entry['state']) for entry in t.blacksmith],
                         [('linux', 'linuxpool-11', 'held'), ('linux', 'linuxpool-12', 'held')])
        self.assertEqual(json.loads((t.dir / 'blacksmith.json').read_text()), t.blacksmith)
        hostbudget.release(claims)
        self.assertEqual([call[1] for call in world.fake.calls('free')], ['linuxpool-11', 'linuxpool-12'])
        self.assertEqual([entry['state'] for entry in t.blacksmith], ['freed', 'freed'])
        self.assertEqual(self.world.fake.calls('renew'), [])

    def test_free_pool_hosts_are_used_first_and_only_the_rest_is_paid(self):
        world = self.world_of(hold=1)
        t = self.cell()
        claims = self.reserve(t, 3)
        self.assertEqual([claim.name for claim in claims], ['linuxpool-9', 'linuxpool-11', 'linuxpool-12'])
        self.assertEqual(len(world.fake.calls('take')), 2)
        self.assertNotIsInstance(claims[0], blacksmith.VM)
        hostbudget.release(claims)
        self.assertEqual(len(world.fake.calls('free')), 2)  # the pool host is freed through the board, not as a VM

    def test_enough_free_pool_hosts_ask_for_nothing(self):
        world = self.world_of(hold=9)
        claims = self.reserve(self.cell(), 2)
        self.assertEqual(world.fake.calls('take'), [])
        hostbudget.release(claims)

    def test_without_a_cap_set_on_purpose_no_linux_vm_is_asked_for(self):
        world = self.world_of(cap='')
        with self.assertRaisesRegex(V.SetupError, 'could not get 2 Linux host'):
            self.reserve(self.cell(), 2)
        self.assertEqual(world.fake.calls('take'), [])

    def test_a_cap_of_zero_asks_for_nothing(self):
        world = self.world_of(cap='0')
        with self.assertRaises(V.SetupError):
            self.reserve(self.cell(), 1)
        self.assertEqual(world.fake.calls('take'), [])

    def test_the_cap_counts_every_vm_of_the_run_and_a_short_reservation_holds_none(self):
        world = self.world_of(cap='1')
        t = self.cell()
        with self.assertRaisesRegex(V.SetupError, 'could not get 2 Linux host'):
            self.reserve(t, 2)
        self.assertEqual(len(world.fake.calls('take')), 1)
        self.assertEqual([call[1] for call in world.fake.calls('free')], ['linuxpool-11'])  # the first is given back
        self.assertEqual([entry['state'] for entry in t.blacksmith], ['freed'])
        self.assertEqual(list(world.locks.glob('linuxpool-1[0-9]/owner')), [])

    def test_a_vm_the_cell_rejects_is_destroyed_and_no_other_is_bought_at_once(self):
        world = self.world_of()
        t = self.cell(queue=PAID_WAIT)

        def prepare(claim):
            raise V.SetupError('docker is not usable')
        with mock.patch.object(hostbudget, 'POLL', 0.01), mock.patch.object(hostbudget, 'PAID_RETRY', 3600):
            with self.assertRaisesRegex(V.SetupError, 'Blacksmith VM could not be had or was rejected'):
                self.reserve(t, 1, prepare)
        self.assertEqual(len(world.fake.calls('take')), 1)
        self.assertEqual([call[1] for call in world.fake.calls('free')], ['linuxpool-11'])
        self.assertEqual([entry['state'] for entry in t.blacksmith], ['freed'])

    def test_a_take_that_failed_frees_only_its_own_lock_never_a_vm_the_reservation_holds(self):
        world = self.world_of(take=linux_takes(11) + [{'code': 5, 'err': 'board busy', 'lock': 'linuxpool-12',
                                                       'holder': 'golden G-12 linux#1 abc linux x2 paid2'}])
        t = self.cell()
        with self.assertRaises(V.SetupError):
            self.reserve(t, 2)
        frees = [call[1] for call in world.fake.calls('free')]
        self.assertEqual(sorted(frees), ['linuxpool-11', 'linuxpool-12'])  # each once: the first by the unwinding
        self.assertEqual(list(world.locks.glob('linuxpool-1[0-9]/owner')), [])

    def test_the_run_process_frees_a_linux_vm_a_killed_cell_left(self):
        world = self.world_of()
        t = self.cell()
        claims = self.reserve(t, 1)
        claims[0]._stop.set()  # the cell process is gone: only blacksmith.json and the lock remain
        entries = blacksmith.sweep(t.dir)
        self.assertEqual([call[1] for call in world.fake.calls('free')], ['linuxpool-11'])
        self.assertEqual(entries[0]['state'], 'freed')

    def test_a_started_but_unanswered_linux_vm_is_named_for_the_cleanup(self):
        err = 'linuxpool: waiting for SSH on the Blacksmith runner linuxpool-14\n'
        names, nothing = blacksmith.after_failed_take(5, err, 'golden x', 'linux')
        self.assertEqual((names, nothing), (['linuxpool-14'], False))

    def whole_cell(self, body, devices=2, hold=0, **script):
        world = self.world_of(hold=hold, **script)
        self.normalised, self.rekeyed = [], []
        for name, seen in (('normalise_home', self.normalised), ('regenerate_ssh_host_keys', self.rekeyed)):
            patch = mock.patch.object(devices_module, name, lambda t, host, seen=seen: seen.append(host))
            patch.start()
            self.addCleanup(patch.stop)
        test = meta.golden('G-12', title='t', platforms=(P.LINUX,), asserts=['a'], timeout=60, needs=[f'devices:{devices}'],
                           breaks={'x': 'break x'})(body).golden
        t = world.cell(test, P.LINUX)
        t.runner_wait.left = 0
        return world, t, t.execute()

    def test_a_cell_on_two_vms_collects_both_devices_before_either_is_destroyed(self):
        def body(t):
            t.device('a')
            t.device('b')
            t.check(False, 'the product failed')
        world, t, record = self.whole_cell(body)
        self.assertEqual(record['verdict'], V.FAIL, record['reason'])
        self.assertEqual(world.fake.calls('take')[0][4], 'linux')
        kinds = list(world.events)
        first_free = min(i for i, event in enumerate(world.events) if event == ('paid', 'free') or event[0] == 'free')
        collected = [i for i, event in enumerate(world.events) if event == ('collect', P.LINUX)]
        self.assertEqual(len(collected), 2, kinds)
        self.assertLess(max(collected), first_free, kinds)  # no VM is destroyed under the evidence of the other
        self.assertEqual(sorted(call[1] for call in world.fake.calls('free')), ['linuxpool-11', 'linuxpool-12'])
        self.assertEqual([entry['state'] for entry in record['blacksmith']], ['freed', 'freed'])
        self.assertEqual(json.loads((t.dir / 'result.json').read_text())['blacksmith'], record['blacksmith'])
        self.assertIsNone(t.last_host)
        self.assertEqual(record['leftovers'], [])
        self.assertEqual(list(world.locks.glob('linuxpool-1[0-9]/owner')), [])

    def test_a_reserved_vm_the_cell_never_uses_is_destroyed_when_the_cell_ends(self):
        def body(t):
            t.device('a')  # declares two, claims one
        world, _, record = self.whole_cell(body)
        self.assertEqual(record['verdict'], V.PASS, record['reason'])
        self.assertEqual(sorted(call[1] for call in world.fake.calls('free')), ['linuxpool-11', 'linuxpool-12'])
        self.assertEqual([entry['state'] for entry in record['blacksmith']], ['freed', 'freed'])

    def test_only_a_blacksmith_vm_gets_its_home_made_private_before_pb_is_installed(self):
        def body(t):
            t.device('a')
            t.device('b')
        world, _, record = self.whole_cell(body, hold=1)
        self.assertEqual(record['verdict'], V.PASS, record['reason'])
        self.assertEqual(len(world.fake.calls('take')), 1)
        self.assertEqual(len(self.normalised), 1)  # the pool host is left as it is
        self.assertEqual(len(self.rekeyed), 1)  # and keeps its own ssh host keys


class HostKeys(unittest.TestCase):
    """Every Blacksmith VM gets sshd host keys of its own (the image is cloned); the runner's own sshd stays."""

    def host(self, code=0, output='PBE2E-SSH-HOSTKEYS-REGENERATED SHA256:abc'):
        seen = []
        return mock.Mock(run=lambda script, timeout: seen.append(script) or mock.Mock(code=code, output=output)), seen

    def test_the_system_keys_are_removed_generated_again_and_sshd_restarted_and_it_is_logged(self):
        host, seen = self.host()
        t = mock.Mock()
        devices_module.regenerate_ssh_host_keys(t, host)
        script = seen[0]
        self.assertLess(script.index('rm -f /etc/ssh/ssh_host_*'), script.index('ssh-keygen -A'))
        self.assertLess(script.index('ssh-keygen -A'), script.index('systemctl restart'))
        self.assertIn('is-active', script)  # only a running sshd is restarted
        self.assertIn('PBE2E-SSH-HOSTKEYS-REGENERATED', t.log.call_args[0][0])

    def test_the_runners_own_sshd_on_2222_is_never_touched(self):
        script = devices_module.REGENERATE_HOST_KEYS
        for word in ('2222', 'pkill', 'killall', 'kill ', 'linuxpool-sshd', 'RUNNER_TEMP', 'sshd_config'):
            self.assertNotIn(word, script)

    def test_a_failure_is_a_setup_error_so_the_vm_is_destroyed(self):
        host, _ = self.host(code=1, output='sudo: a password is required')
        with self.assertRaisesRegex(V.SetupError, 'ssh host keys cannot be regenerated'):
            devices_module.regenerate_ssh_host_keys(mock.Mock(), host)

    def test_it_runs_for_a_vm_in_a_reservation_after_the_home_is_made_private(self):
        order = []
        with mock.patch.object(devices_module, 'normalise_home', lambda t, host: order.append('home')), \
                mock.patch.object(devices_module, 'regenerate_ssh_host_keys', lambda t, host: order.append('keys')):
            source = Path(devices_module.__file__).read_text()
        self.assertLess(source.index('normalise_home(t, device.host)'), source.index('regenerate_ssh_host_keys(t, device.host)'))
        self.assertIn('if isinstance(claim, blacksmith.VM):', source)


class NormaliseHome(unittest.TestCase):
    """The script a Blacksmith VM's home goes through, run for real on a throwaway home."""

    def run_script(self, modes, extra=None):
        base = tempfile.mkdtemp()
        self.addCleanup(lambda: __import__('shutil').rmtree(base, ignore_errors=True))
        home = Path(base) / 'home'
        for name in ('.config/systemd/user', '.local/state', '.cache'):
            (home / name).mkdir(parents=True)
        for path in [home, *home.rglob('*')]:
            path.chmod(modes)
        calls = []

        class Host:
            def run(self, script, timeout):
                calls.append(timeout)
                done = subprocess.run(['bash', '-c', script], capture_output=True, text=True,
                                      env={'HOME': str(home), 'PATH': os.environ['PATH'], **(extra or {})})
                return mock.Mock(code=done.returncode, output=done.stdout + done.stderr)
        t = mock.Mock()
        devices_module.normalise_home(t, Host())
        return home, t

    def test_world_writable_directories_of_the_home_become_private_and_it_is_logged(self):
        home, t = self.run_script(0o777)
        for name in ('', '.config', '.local/state', '.cache', '.config/systemd/user'):
            self.assertEqual((home / name).stat().st_mode & 0o022, 0, name)
        self.assertIn('PBE2E-HOME-NORMALISED bad: none', t.log.call_args[0][0])

    def test_an_ancestor_that_stays_writable_is_a_setup_error_naming_it(self):
        base = tempfile.mkdtemp()
        self.addCleanup(lambda: __import__('shutil').rmtree(base, ignore_errors=True))

        class Host:
            def run(self, script, timeout):  # a home under a directory that another account owns
                return mock.Mock(code=1, output='PBE2E-HOME-NORMALISED bad: /home(owner 1001 mode 777) home=755 config=755\n')
        with self.assertRaisesRegex(V.SetupError, r'home cannot be made private.*/home\(owner 1001 mode 777\)'):
            devices_module.normalise_home(mock.Mock(), Host())


PAID_WAIT = 1


if __name__ == '__main__':
    unittest.main()
