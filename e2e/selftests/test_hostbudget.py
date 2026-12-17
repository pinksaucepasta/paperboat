"""The Linux host budget. Each row's declared need is what its own body claims, on every platform; cells that would
deadlock claiming one host at a time all finish when each reserves its whole need; and a reservation is all or nothing.
The claim code is the real one over test_mac_last's fake runner tool. No ssh, no runners."""
import contextlib
import fcntl
import json
import os
from pathlib import Path
import subprocess
import threading
import time
import unittest
from unittest import mock

from e2e.core import context, meta, platforms as P, verdict as V
from e2e.fixtures import controller_pb, hostbudget, pool
from e2e.fixtures.browser import BrowserHost as RealBrowserHost  # before any fake of it
from e2e.selftests import test_mac_last as fake

NEED = hostbudget.linux_need
ROWS = [(test, platform) for _, test in sorted(meta.collect().items()) for platform in test.platforms]


@contextlib.contextmanager
def carry_on(self, what, independent=False):
    """Every step runs, whatever the ones before it made of the fakes' answers: claims inside steps count too."""
    with contextlib.suppress(Exception):
        yield


BIG_HOST = 'MemTotal:       16374000 kB\n'


def world_of(case, board=None):
    patches = [mock.patch.object(fake, 'BOARD', board)] if board else []
    for patch in patches:
        patch.start()
        case.addCleanup(patch.stop)
    world = fake.World(case)
    host = mock.MagicMock(**{'probe.return_value': True, 'run.return_value.code': 0,
                             'run.return_value.output': BIG_HOST})
    one_at_a_time, tool = threading.Lock(), world.tool

    def atomic(*arguments, **how):  # the real runner tool locks atomically
        with one_at_a_time:
            return tool(*arguments, **how)
    for patch in (mock.patch.object(pool, 'golden_host', lambda name: host), mock.patch.object(pool, 'run_tool', atomic),
                  mock.patch.dict('os.environ', {'E2E_HOST_BUDGET': str(world.directory / 'budget.json'),
                                                 'E2E_BLACKSMITH_MAX': '0'})):
        patch.start()
        case.addCleanup(patch.stop)
    return world


def linux(names):
    return [name for name in names if name.startswith('linuxpool-')]


class DeclaredNeed(unittest.TestCase):
    def whole_row(self, test, platform, budget):
        world = world_of(self)
        t = world.cell(test, platform)
        # G-58 reads the operator-local release config before it claims anything; give it a fake file
        release = world.directory / 'release.json'
        release.write_text(json.dumps({
            'regions': [{'name': 'europe', 'host': 'root@eu.example.test', 'vantage': 'europe'},
                        {'name': 'us', 'host': 'root@us.example.test', 'vantage': 'us'}],
            'vantages': [{'name': 'europe', 'host': 'root@eu-canary.example.test', 'check': 'x'},
                         {'name': 'us', 'host': 'root@us-canary.example.test', 'check': 'x'}]}))
        # a row that places its hosts is told where they are; every claim stays inside the fake board
        placed = mock.patch.dict('os.environ', {
            'E2E_G32_EU_HOSTS': 'linuxpool-1,linuxpool-2', 'E2E_G32_US_HOSTS': 'linuxpool-3',
            'E2E_G32_EU_NODE': 'eu.node.example.test', 'E2E_G32_US_NODE': 'us.node.example.test',
            'E2E_G32_EU_REGION': 'eu', 'E2E_EGRESS_ECHO_URL': 'https://echo.example.test',
            'E2E_RELEASE_CONFIG': str(release),
            # fixtures a pool host or CI runner has no smoke config for (oracle has it, which hid this)
            'E2E_GITHUB_CONFIG_REPO': 'owner/config.example.test',
            'E2E_GITHUB_OTHER_REPO': 'owner/other.example.test', 'E2E_GITHUB_FIXTURE_STATE': str(world.directory / 'state.json'), 'E2E_NETBLOCK_STATE': str(world.directory / 'netblocks')})
        placed.start()
        self.addCleanup(placed.stop)
        patches = world.row_fakes() + [
            mock.patch.object(context.T, 'step', carry_on), mock.patch('time.sleep'),
            mock.patch.object(context.T, 'wait_until', lambda *a, **k: mock.MagicMock()),
            mock.patch.object(context.T, 'pause', lambda *a: None),
            # a whole body reaches code the fakes do not cover: nothing of it may start a real process (ssh, copies)
            mock.patch.object(subprocess, 'run', side_effect=OSError('selftest: no processes')),
            mock.patch.object(subprocess, 'Popen', side_effect=OSError('selftest: no processes')),
            # Client copies the build's pb binary: with build.manifest() a mock, open(<mock>) reads int(mock) == 1 and
            # its `with` closes the real stdout (the interpreter then exits 120 and later prints fail with EBADF)
            mock.patch.object(controller_pb, 'Client'),
            mock.patch.object(hostbudget, 'linux_need', NEED if budget else lambda test, platform: 0)]
        for patch in patches:
            patch.start()
        stopped = None
        try:
            test.body(t)
        except Exception as problem:  # the fakes end most bodies somewhere after their claims
            stopped = problem
        finally:
            for patch in reversed(patches):
                patch.stop()
            takes = world.takes()
            t.run_cleanups()
        held = [path.name for path in world.locks.glob('*') if (path / 'owner').exists()]
        self.assertEqual(held, [], 'every claim is freed by the cleanups')
        return takes, stopped, (t.dir / 'transcript.log').read_text()

    def test_every_row_claims_exactly_the_linux_hosts_it_declares(self):
        self.assertEqual(len(meta.collect()), len(meta.IDS))
        for test, platform in ROWS:
            with self.subTest(row=test.id, platform=platform):
                # without the budget: what the body itself asks for, one claim at a time
                takes, stopped, _ = self.whole_row(test, platform, budget=False)
                os.fstat(1)  # a row body that closes stdout (an fd taken from a mock) would raise here
                wanted = NEED(test, platform) + hostbudget.placed_need(test)
                self.assertEqual(len(linux(takes)), wanted, f'claimed {takes}; body ended: {stopped!r}')
                # no cell holds two Macs or two Windows hosts, so those need no budget of their own
                self.assertLessEqual(len(takes) - len(linux(takes)), 1, takes)

    def test_with_the_budget_every_linux_host_is_taken_first_and_none_later(self):
        for test, platform in ROWS:
            with self.subTest(row=test.id, platform=platform):
                takes, stopped, transcript = self.whole_row(test, platform, budget=True)
                wanted = NEED(test, platform) + hostbudget.placed_need(test)
                self.assertEqual(takes[:wanted], linux(takes), f'{takes}; body ended: {stopped!r}')
                self.assertNotIn('more Linux hosts than its needs declare', transcript)


TWO_HOSTS = 'linuxpool-1 up FREE\nlinuxpool-2 up FREE\n'


def fast_idle(self, seconds):
    time.sleep(0.005)
    self.left -= seconds


def fast_queued(self, seconds):
    self.waiting = True
    time.sleep(0.005)
    self.waiting = False
    self.queue_left -= seconds


class Deadlock(unittest.TestCase):
    """Two cells, two Linux hosts, each cell needs both."""

    def run_two(self, budget):
        world = world_of(self, TWO_HOSTS)
        both_hold_one = threading.Barrier(2)

        def body(t):
            t.device('first')
            with contextlib.suppress(threading.BrokenBarrierError):
                both_hold_one.wait(0.5)  # with the budget the other cell is still queued
            t.device('second')

        test = meta.golden('G-12', title='t', platforms=(P.LINUX,), asserts=['a'], timeout=60, needs=['devices:2'],
                           breaks={'x': 'break x'})(body).golden
        records = []
        patches = [mock.patch.object(context.RunnerWait, 'idle', fast_idle),
                   mock.patch.object(context.RunnerWait, 'queued', fast_queued),
                   mock.patch.object(hostbudget, 'linux_need', NEED if budget else lambda test, platform: 0)]
        for patch in patches:
            patch.start()
        try:
            cells = [world.cell(test, P.LINUX) for _ in range(2)]
            for t in cells:
                t.runner_wait = context.RunnerWait(seconds=3000, queue_seconds=30 * 1500)
            threads = [threading.Thread(target=lambda t=t: records.append(t.execute()), daemon=True) for t in cells]
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join(60)
                self.assertFalse(thread.is_alive())
        finally:
            for patch in reversed(patches):
                patch.stop()
        return world, records

    def test_claiming_one_at_a_time_deadlocks_until_the_wait_runs_out(self):
        world, records = self.run_two(budget=False)
        failed = [r for r in records if r['verdict'] == V.SETUP_FAIL]
        self.assertTrue(failed, records)
        self.assertIn('no usable linuxpool runner', failed[0]['reason'])

    def test_with_the_budget_both_cells_finish(self):
        world, records = self.run_two(budget=True)
        self.assertEqual([r['verdict'] for r in records], [V.PASS, V.PASS], records)
        held, most = set(), 0
        for kind, name, *_ in (event for event in world.events if event[0] in ('take', 'free')):
            held.add(name) if kind == 'take' else held.discard(name)
            most = max(most, len(held))
        kinds = [event[0] for event in world.events if event[0] in ('take', 'free')]
        self.assertEqual((kinds, most), (['take', 'take', 'free', 'free'] * 2, 2))


THREE_HOSTS = TWO_HOSTS + 'linuxpool-3 up FREE\n'


class Reservation(unittest.TestCase):
    def setUp(self):
        self.world = world_of(self, THREE_HOSTS)
        test = meta.golden('G-12', title='t', platforms=(P.LINUX,), asserts=['a'], timeout=60,
                           breaks={'x': 'break x'})(lambda t: None).golden
        self.t = self.world.cell(test, P.LINUX)
        self.t.runner_wait = context.RunnerWait(queue_seconds=0)

    def reserve(self, count, prepare=lambda name: None):
        return hostbudget.reserve(self.t, count, 100, 'golden G-12 self test', lambda claim: prepare(claim.name))

    def held(self):
        return sorted(path.name for path in self.world.locks.glob('*') if (path / 'owner').exists())

    def waiting(self):
        return json.loads(hostbudget.state_path().read_text())['waiting']

    def lock(self, name, owner):
        (self.world.locks / name).mkdir(parents=True, exist_ok=True)
        (self.world.locks / name / 'owner').write_text(owner + '\n')

    def test_it_takes_all_or_nothing_and_says_so_when_the_queue_budget_is_gone(self):
        self.lock('linuxpool-1', 'another lane')
        self.lock('linuxpool-2', 'another lane')
        with self.assertRaisesRegex(V.SetupError, r'could not get 2 Linux host\(s\) at once.*holding none'):
            self.reserve(2)
        self.assertEqual(self.held(), ['linuxpool-1', 'linuxpool-2'])
        self.assertEqual(self.waiting(), {})

    def test_take_all_says_how_many_hosts_are_missing_for_a_paid_vm(self):
        self.lock('linuxpool-1', 'another lane')
        short = []
        self.assertIsNone(hostbudget.take_all('t1', 3, 100, 'golden short', {}, short=short))
        self.assertEqual(short, [1])  # two of the three are free: one is missing
        self.assertEqual(self.held(), ['linuxpool-1'])
        self.assertEqual(self.waiting().get('t1', {}).get('hosts'), 3)
        hostbudget.leave('t1')

    def test_a_take_another_lane_wins_frees_the_rest(self):
        real = pool.try_claim
        with mock.patch.object(pool, 'try_claim',
                               lambda name, *a: None if name != 'linuxpool-1' else real(name, *a)):
            with self.assertRaises(V.SetupError):
                self.reserve(2)
        self.assertEqual(self.held(), [])

    def test_a_rejected_host_frees_all_before_the_next_try(self):
        seen = []

        def prepare(name):
            seen.append((name, len(self.held())))
            if name == bad:
                raise V.SetupError('does not answer over ssh')
        bad = 'linuxpool-2'
        self.t.runner_wait = context.RunnerWait(queue_seconds=60)
        with mock.patch.object(pool.random, 'shuffle', lambda names: names.sort()):
            claims = self.reserve(2, prepare)
        self.assertEqual(sorted(claim.name for claim in claims), ['linuxpool-1', 'linuxpool-3'])
        self.assertEqual(self.held(), ['linuxpool-1', 'linuxpool-3'])
        self.assertTrue(all(count == 2 for _, count in seen), seen)
        hostbudget.release(claims)
        self.assertEqual(self.held(), [])

    def test_sigterm_while_preparing_frees_everything_and_leaves_the_queue(self):
        class CellTimeout(BaseException):
            pass

        def prepare(name):
            raise CellTimeout('signal 15')
        with self.assertRaises(CellTimeout):
            self.reserve(3, prepare)
        self.assertEqual((self.held(), self.waiting()), ([], {}))

    def entry(self, ticket, hosts, waited, pid=None):
        now = time.time()
        with hostbudget.queue() as waiting:
            waiting[ticket] = {'pid': pid or os.getpid(), 'hosts': hosts, 'since': now - waited, 'seen': now}

    def take(self, count):
        claims = hostbudget.take_all('young', count, 100, 'golden young', {})
        names = sorted(claim.name for claim in claims or [])
        hostbudget.release(claims or [])
        return len(names)

    def test_a_cell_that_waited_long_for_many_hosts_is_not_passed_over(self):
        self.lock('linuxpool-3', 'golden G-07 another cell')  # will come back to the budget
        self.entry('old', 3, hostbudget.PRIORITY_AFTER + 1)
        self.assertEqual(self.take(1), 0)
        self.entry('old', 3, 5)  # not waiting long yet: a smaller cell goes first
        self.assertEqual(self.take(1), 1)
        self.entry('old', 1, hostbudget.PRIORITY_AFTER + 1)  # room for it and for the young one
        self.assertEqual(self.take(1), 1)

    def test_it_holds_nobody_back_while_it_cannot_fit(self):
        self.lock('linuxpool-3', 'another lane')
        self.entry('old', 3, hostbudget.PRIORITY_AFTER + 1)
        self.assertEqual(self.take(1), 1)

    def test_the_entry_of_a_dead_process_expires(self):
        gone = subprocess.Popen(['true'])
        gone.wait()
        self.entry('old', 3, hostbudget.PRIORITY_AFTER + 1, pid=gone.pid)
        self.assertEqual(self.take(1), 1)
        self.assertNotIn('old', self.waiting())

    def test_a_take_is_queue_time_and_reads_the_board_outside_the_state_lock(self):
        """golden-20261217: every take read the board twice under the state lock all cells share, so each of some 150
        cells waited minutes for that lock, and the wait counted as setup time: 149 cells timed out while claiming."""
        seen, real = [], pool.run_tool

        def tool(command, *arguments, **how):
            if command == 'board':
                with open(f'{hostbudget.state_path()}.lock', 'w') as lock:
                    try:
                        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                        seen.append(('unlocked', self.t.runner_wait.waiting))
                    except BlockingIOError:
                        seen.append(('under the state lock', self.t.runner_wait.waiting))
            return real(command, *arguments, **how)
        self.t.runner_wait = context.RunnerWait(queue_seconds=60)
        with mock.patch.object(pool, 'run_tool', tool):
            claims = self.reserve(2)
        hostbudget.release(claims)
        self.assertEqual(set(seen), {('unlocked', True)})
        self.assertEqual(len(seen), 1, 'one board per take')
        self.assertLess(self.t.runner_wait.queue_left, 60)
        self.assertEqual(self.t.runner_wait.left, context.RUNNER_WAIT)

    def test_queueing_counts_against_neither_the_clocks_nor_the_claim_wait(self):
        wait = context.RunnerWait(seconds=100, queue_seconds=90)
        flagged = []
        with mock.patch.object(context.time, 'sleep', lambda s: flagged.append(wait.waiting)):
            wait.queued(30)
        self.assertEqual((flagged, wait.waiting, wait.left, wait.queue_left), ([True], False, 100, 60))
        self.assertGreaterEqual(context.QUEUE_WAIT, 6 * 3600)


def browser_row(devices=0, name='G-12'):
    needs = ['browser'] + ([f'devices:{devices}'] if devices else [])
    return meta.golden(name, title='t', platforms=(P.LINUX,), asserts=['a'], timeout=60, needs=needs,
                       breaks={'x': 'break x'})(lambda t: None).golden


class BrowserSlots(unittest.TestCase):
    """One browser host serves several cells."""

    def setUp(self):
        self.world = world_of(self, THREE_HOSTS)
        self.calls = []
        tool = pool.run_tool

        def recording(command, *arguments, **how):
            self.calls.append((command, arguments[0] if arguments else '', how.get('session')))
            return tool(command, *arguments, **how)
        for patch in (mock.patch.object(pool, 'run_tool', recording),
                      mock.patch.dict('os.environ', {'E2E_BROWSER_SLOTS': '4'})):
            patch.start()
            self.addCleanup(patch.stop)
        self.slots, self.cells = [], 0

    def held(self):
        return sorted(path.name for path in self.world.locks.glob('*') if (path / 'owner').exists())

    def cell(self, count=1, need=100, rejected=None, memory_kb=16_374_000):
        self.cells += 1
        claims = hostbudget.take_all(f'cell-{self.cells}', count, need, f'golden cell {self.cells}',
                                     rejected or {}, browser=True)
        if claims:
            self.slots.append(claims[0])
            self.addCleanup(claims[0]._stop.set)
            if getattr(claims[0], 'first', False):
                claims[0].set_memory(memory_kb)  # as the cell that opens a host does while preparing it
        return claims

    def hosts(self):
        with hostbudget.state() as found:
            return {name: len(entry['users']) for name, entry in found['browsers'].items()}

    def test_four_cells_share_one_host_and_the_fifth_opens_another(self):
        names = [self.cell()[0].name for _ in range(5)]
        self.assertEqual((len(set(names[:4])), len(set(names))), (1, 2))
        self.assertEqual(sorted(self.hosts().values()), [1, 4])
        self.assertEqual(self.held(), sorted(set(names)))
        self.assertEqual([slot.first for slot in self.slots], [True, False, False, False, True])

    def test_a_host_under_8_gb_or_of_unknown_size_serves_two_cells(self):
        for memory_kb, expected in ((3_949_024, 2), (None, 2), (8_071_648, 4)):
            with self.subTest(memory_kb=memory_kb):
                names = [self.cell(memory_kb=memory_kb)[0].name for _ in range(expected + 1)]
                self.assertEqual((len(set(names[:expected])), len(set(names))), (1, 2))
                hostbudget.release(self.slots)
                self.slots.clear()
                self.assertEqual(self.held(), [])
        with mock.patch.dict('os.environ', {'E2E_BROWSER_SLOTS': '3'}):
            self.assertEqual([hostbudget.host_slots(kb) for kb in (3_949_024, 8_071_648)], [2, 3])

    def test_only_the_last_user_frees_the_host_and_under_the_session_that_locked_it(self):
        slots = [self.cell()[0] for _ in range(3)]
        for slot in slots[:2]:
            slot.release()
            self.assertEqual(self.held(), [slot.name])
        slots[0].release()  # twice is harmless
        self.assertEqual(self.held(), [slots[0].name])
        slots[2].release()
        self.assertEqual((self.held(), self.hosts()), ([], {}))
        self.assertEqual({session for command, _, session in self.calls if command in ('take', 'renew', 'free')},
                         {hostbudget.SLOT_SESSION})
        self.assertEqual([command for command, _, _ in self.calls if command == 'free'], ['free'])

    def test_a_live_user_renews_the_hosts_lock(self):
        slot = self.cell()[0]
        self.assertTrue(slot.renew())
        self.assertIn(('renew', slot.name, hostbudget.SLOT_SESSION), self.calls)
        (self.world.locks / slot.name / 'owner').write_text('another lane\n')  # it expired and was taken
        self.assertFalse(slot.renew())
        self.assertTrue(slot.lost)
        slot.release()
        self.assertEqual(self.held(), [slot.name], 'a lock that is not ours any more is left alone')

    def test_the_slots_of_dead_cells_expire_and_the_last_one_frees_the_host(self):
        first, second = self.cell()[0], self.cell()[0]
        gone = subprocess.Popen(['true'])
        gone.wait()
        with hostbudget.state() as found:
            found['browsers'][first.name]['users'][second.ticket] = gone.pid
        first.release()  # the only other user crashed
        self.assertEqual((self.held(), self.hosts()), ([], {}))
        third = self.cell()[0]
        with hostbudget.state() as found:
            found['browsers'][third.name]['users'][third.ticket] = gone.pid
        with hostbudget.state() as found:
            hostbudget.settle(found['browsers'], third.name)
        self.assertEqual(self.held(), [], 'a host whose every user died is freed by whoever looks next')

    def test_a_lease_too_short_for_a_new_cell_stops_new_slots(self):
        first = self.cell(need=100)[0]
        first.set_lease(time.time() + 500)
        self.assertEqual(self.cell(need=400)[0].name, first.name)
        self.assertNotEqual(self.cell(need=600)[0].name, first.name)

    def test_a_browser_host_is_never_a_device_and_a_slot_costs_no_host(self):
        one = self.cell(count=3)  # a browser and two devices
        self.assertEqual([isinstance(claim, hostbudget.Slot) for claim in one], [True, False, False])
        self.assertEqual(len(self.held()), 3)
        browser = one[0].name
        self.assertNotIn(browser, [claim.name for claim in one[1:]])
        self.assertNotIn(browser, pool.candidates(hostbudget.LINUX, 100, {}), 'devices and builders see it held')
        two = self.cell(count=1)  # a browser only: no free host left, and it needs none
        self.assertEqual([claim.name for claim in two], [browser])
        self.assertIsNone(self.cell(count=2), 'its device finds no free host')
        self.assertEqual(self.hosts(), {browser: 2}, 'all or nothing: the third cell took no slot')
        hostbudget.release(one + two)
        self.assertEqual(self.held(), [])

    def test_a_new_host_is_given_back_when_the_devices_are_not_all_there(self):
        with mock.patch.object(pool, 'try_claim', return_value=None):
            self.assertIsNone(self.cell(count=2))
        self.assertEqual((self.held(), self.hosts()), ([], {}))

    def test_one_slot_per_host_is_a_host_per_cell(self):
        with mock.patch.dict('os.environ', {'E2E_BROWSER_SLOTS': '1'}):
            claims = self.cell(count=2)
        self.assertEqual([type(claim) for claim in claims], [pool.Claim, pool.Claim])
        hostbudget.release(claims)

    def test_cells_on_one_host_get_no_device_of_it_so_no_evidence_of_each_other(self):
        host = mock.MagicMock(**{'probe.return_value': True, 'run.return_value.code': 0,
                                 'run.return_value.output': BIG_HOST})
        cleaned = []
        patches = [mock.patch.object(pool, 'golden_host', lambda name: host),
                   mock.patch.object(fake.devices, 'ensure_clean', lambda t, device: cleaned.append(device.label))]
        for patch in patches:
            patch.start()
            self.addCleanup(patch.stop)
        cells = [self.world.cell(browser_row(), P.LINUX) for _ in range(4)]
        for t in cells:
            t.device('browser', platform=P.LINUX)
        self.assertEqual([t.devices for t in cells], [[]] * 4, 'no cell collects the shared host\'s logs')
        self.assertEqual(len(cleaned), 1, 'only the cell that opened it cleans it, before anyone has a directory there')
        self.assertEqual(len(self.held()), 1)
        for index, t in enumerate(cells):
            self.assertNotIn('more Linux hosts', (t.dir / 'transcript.log').read_text())
            t.run_cleanups()
            self.assertEqual(len(self.held()), 0 if index == 3 else 1)
        for device in self.world.devices:
            device.collect.assert_not_called()
            device.cleanup.assert_not_called()
            device.uninstall.assert_not_called()

    def test_each_cells_evidence_and_cleanup_stay_in_its_own_directory(self):
        """The real directory scripts of two cells on one host, run by bash with a throwaway directory as its HOME."""
        home = self.world.directory / 'host-home'
        home.mkdir()

        def on_the_host(host, script, input=None, timeout=60):
            data = input.encode() if isinstance(input, str) else input
            done = subprocess.run(['bash', '-c', script], input=data or b'', capture_output=True, timeout=60,
                                  env={'HOME': str(home), 'PATH': '/usr/bin:/bin'})
            return done.returncode, done.stdout.decode(), done.stderr.decode()
        hosts, cells = [], [self.world.cell(browser_row(), P.LINUX) for _ in range(2)]
        with mock.patch.object(RealBrowserHost, 'ssh', on_the_host), \
                mock.patch.object(RealBrowserHost, 'engine', lambda self, engine: None):
            for index, t in enumerate(cells):
                host = RealBrowserHost(t, mock.Mock(ssh_alias='linuxpool-1'))
                host.prepare()
                hosts.append(host)
                for name in ('out/shot.png', 'accounts/identity.json'):
                    (Path(host.root) / name).write_text(f'secret of cell {index}')
            self.assertNotEqual(hosts[0].root, hosts[1].root)
            evidence = self.world.directory / 'evidence-0'
            hosts[0].pull(evidence)
            kept = {str(path.relative_to(evidence)): path.read_text() for path in evidence.rglob('*') if path.is_file()}
            self.assertEqual(kept, {'browser/out/shot.png': 'secret of cell 0'})
            hosts[0]._remove()
        self.assertFalse(Path(hosts[0].root).exists())
        self.assertEqual((Path(hosts[1].root) / 'accounts/identity.json').read_text(), 'secret of cell 1')


if __name__ == '__main__':
    unittest.main()
