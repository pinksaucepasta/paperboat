"""The Linux host budget. Each row's declared need is what its own body claims, on every platform; cells that would
deadlock claiming one host at a time all finish when each reserves its whole need; and a reservation is all or nothing.
The claim code is the real one over test_mac_last's fake runner tool. No ssh, no runners."""
import contextlib
import json
import os
from pathlib import Path
import subprocess
import threading
import time
import unittest
from unittest import mock

from e2e.core import context, meta, platforms as P, verdict as V
from e2e.fixtures import hostbudget, pool
from e2e.selftests import test_mac_last as fake

NEED = hostbudget.linux_need
ROWS = [(test, platform) for _, test in sorted(meta.collect().items()) for platform in test.platforms]


@contextlib.contextmanager
def carry_on(self, what, independent=False):
    """Every step runs, whatever the ones before it made of the fakes' answers: claims inside steps count too."""
    with contextlib.suppress(Exception):
        yield


def world_of(case, board=None):
    patches = [mock.patch.object(fake, 'BOARD', board)] if board else []
    for patch in patches:
        patch.start()
        case.addCleanup(patch.stop)
    world = fake.World(case)
    host = mock.MagicMock(**{'probe.return_value': True, 'run.return_value.code': 0})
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
        patches = world.row_fakes() + [
            mock.patch.object(context.T, 'step', carry_on), mock.patch('time.sleep'),
            mock.patch.object(context.T, 'wait_until', lambda *a, **k: mock.MagicMock()),
            mock.patch.object(context.T, 'pause', lambda *a: None),
            # a whole body reaches code the fakes do not cover: nothing of it may start a real process (ssh, copies)
            mock.patch.object(subprocess, 'run', side_effect=OSError('selftest: no processes')),
            mock.patch.object(subprocess, 'Popen', side_effect=OSError('selftest: no processes')),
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
        self.assertEqual(len(meta.collect()), 31)
        for test, platform in ROWS:
            with self.subTest(row=test.id, platform=platform):
                # without the budget: what the body itself asks for, one claim at a time
                takes, stopped, _ = self.whole_row(test, platform, budget=False)
                self.assertEqual(len(linux(takes)), NEED(test, platform), f'claimed {takes}; body ended: {stopped!r}')
                # no cell holds two Macs or two Windows hosts, so those need no budget of their own
                self.assertLessEqual(len(takes) - len(linux(takes)), 1, takes)

    def test_with_the_budget_every_linux_host_is_taken_first_and_none_later(self):
        for test, platform in ROWS:
            with self.subTest(row=test.id, platform=platform):
                takes, stopped, transcript = self.whole_row(test, platform, budget=True)
                self.assertEqual(takes[:NEED(test, platform)], linux(takes), f'{takes}; body ended: {stopped!r}')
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
        return hostbudget.reserve(self.t, count, 100, 'golden G-12 self test', prepare)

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

    def test_queueing_counts_against_neither_the_clocks_nor_the_claim_wait(self):
        wait = context.RunnerWait(seconds=100, queue_seconds=90)
        flagged = []
        with mock.patch.object(context.time, 'sleep', lambda s: flagged.append(wait.waiting)):
            wait.queued(30)
        self.assertEqual((flagged, wait.waiting, wait.left, wait.queue_left), ([True], False, 100, 60))
        self.assertGreaterEqual(context.QUEUE_WAIT, 6 * 3600)


if __name__ == '__main__':
    unittest.main()
