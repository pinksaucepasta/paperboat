"""Runners on demand: a claim that finds too few free hosts starts exactly the missing ones with the pool scripts, and a
runner ends when its claim is released or when the claim that asked for it is over without anybody holding it. The pool
scripts are fakes that write down how they were called; nothing here reaches GitHub or CircleCI."""
import os
from pathlib import Path
import stat
import tempfile
import unittest
from unittest import mock

from e2e.core import context, meta, platforms as P, verdict as V
from e2e.fixtures import hostbudget, pool
from e2e.selftests import test_hostbudget as budget
from e2e.selftests import test_mac_last as fake

CIRCLE = """#!/usr/bin/env bash
echo "circlepool $* owner=$CIRCLEPOOL_OWNER end=${POOL_END:-}" >> "$CALLS"
case "$1" in
  start) if [ "$2" -gt "${CIRCLE_FREE:-30}" ]; then echo "circlepool: only $CIRCLE_FREE of 30 machines are free" >&2; exit 1; fi
         n=$2; for i in $(seq $n); do echo $((CIRCLE_BASE + i)); done > "$CALLS.slots"
         echo "started machines $(tr '\\n' ' ' < "$CALLS.slots" | sed 's/ $//') for $3 h; waiting for SSH" >&2
         for i in $(seq $n); do echo "circlepool-$((CIRCLE_BASE + i))"; done ;;
  stop) echo "circlepool-$2 stopping" ;;
esac
"""
LINUX = """#!/usr/bin/env bash
echo "linuxpool $* gh=${POOL_GH:-}" >> "$CALLS"
case "$1" in
  plan) echo "linuxpool plan for start $2"
        echo "slots   key               owner  ports        state"
        echo "1-20    linuxpool-gh             22401-22420  switched off (linuxpool-gh.off)"
        echo "21-40   winpool-gh        #1     22421-22440  ready, $2 of 20 slots used"
        echo "41-60   linuxpool-org-gh  #2     22441-22460  ready, 0 of 20 slots used" ;;
  start) echo "started machines $(seq -s ' ' 21 $((20 + $2))) for $3 h; waiting for SSH" >&2
         for i in $(seq $2); do echo "linuxpool-$((20 + i))"; done ;;
  stop) echo "linuxpool-$2 stopping" ;;
esac
"""
FAILS = '#!/usr/bin/env bash\necho "$(basename "$0" .sh) $*" >> "$CALLS"\necho "boom" >&2\nexit ${EXIT:-1}\n'


class Scripts(unittest.TestCase):
    """A directory of fake pool scripts; `calls()` is what they were asked."""

    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.dir = Path(directory.name)
        self.scripts = self.dir / 'scripts'
        self.scripts.mkdir()
        self.log = self.dir / 'calls'
        self.log.touch()
        env = {'E2E_POOL_SCRIPTS': str(self.scripts), 'E2E_ON_DEMAND_DIR': str(self.dir / 'ledger'), 'CALLS': str(self.log),
               'CIRCLE_BASE': '10', 'CIRCLE_FREE': '30'}
        patches = [mock.patch.dict(os.environ, env), mock.patch.object(pool, 'LEDGER', self.dir / 'ledger'),
                   mock.patch.object(pool, 'START_BACKOFF', 0)]
        for patch in patches:
            patch.start()
            self.addCleanup(patch.stop)

    def script(self, name, text):
        path = self.scripts / f'{name}.sh'
        path.write_text(text)
        path.chmod(path.stat().st_mode | stat.S_IXUSR)

    def calls(self):
        return self.log.read_text().splitlines()

    def ledger(self):
        return sorted(path.name for path in (self.dir / 'ledger').glob('*'))


class Starting(Scripts):
    def test_it_asks_for_exactly_the_count_and_a_one_hour_circlepool_lease(self):
        self.script('circlepool', CIRCLE)
        names = pool.start_runners(P.LINUX_POOL, 3, 1800, log=lambda text: None)
        self.assertEqual(names, ['circlepool-11', 'circlepool-12', 'circlepool-13'])
        self.assertEqual(self.calls(), [f'circlepool start 3 1 owner={pool.POOL_OWNER} end='])
        self.assertEqual(self.ledger(), names)

    def test_linuxpool_makes_up_what_circlepool_is_short_of_on_the_ready_account(self):
        self.script('circlepool', CIRCLE)
        self.script('linuxpool', LINUX)
        with mock.patch.dict(os.environ, {'CIRCLE_FREE': '1'}):
            names = pool.start_runners('linuxpool', 3, 1800, log=lambda text: None)
        self.assertEqual(names, ['circlepool-11', 'linuxpool-21', 'linuxpool-22'])
        calls = [call.split(' owner=')[0] for call in self.calls()]
        self.assertEqual(calls, ['circlepool start 3 1', 'circlepool start 1 1', 'linuxpool plan 2 gh=', 'linuxpool start 2 1 gh=winpool-gh'])

    def test_a_lease_longer_than_an_hour_asks_github_for_more_hours(self):
        self.assertEqual((pool.lease_hours('circlepool', 20000), pool.lease_hours('linuxpool', 20000),
                          pool.lease_hours('macpool', 100)), (1, 5, 1))

    def test_nothing_started_is_a_setup_error_that_names_the_step_and_leaves_no_ledger(self):
        self.script('circlepool', FAILS)
        self.script('linuxpool', FAILS)
        with self.assertRaisesRegex(V.SetupError, r'step "circlepool\.sh start 2 1": exit 1: boom'):
            pool.start_runners(P.LINUX_POOL, 2, 1800, log=lambda text: None)
        self.assertEqual(self.ledger(), [])

    def test_a_missing_script_is_not_retried(self):
        with self.assertRaises(V.SetupError):
            pool.start_runners('macpool', 1, 100, log=lambda text: None)
        self.assertEqual(self.calls(), [])
        self.script('macpool', FAILS)
        with mock.patch.dict(os.environ, {'EXIT': '2'}), self.assertRaises(V.SetupError):
            pool.start_runners('macpool', 1, 100, log=lambda text: None)
        self.assertEqual(self.calls(), ['macpool start 1 1'])  # a usage error: once

    def test_a_failed_start_is_tried_again_up_to_three_times(self):
        self.script('winpool', FAILS)
        with self.assertRaises(V.SetupError):
            pool.start_runners('winpool', 1, 100, log=lambda text: None)
        self.assertEqual(self.calls(), ['winpool start 1 1'] * pool.START_TRIES)


class Ending(Scripts):
    def test_only_a_runner_this_harness_started_is_ended_and_with_pool_end(self):
        self.script('circlepool', CIRCLE)
        self.assertFalse(pool.end_runner('circlepool-9'))
        self.assertEqual(self.calls(), [])
        names = pool.start_runners(P.LINUX_POOL, 1, 100)
        self.assertTrue(pool.end_runner(names[0]))
        self.assertEqual(self.calls()[-1], f'circlepool stop 11 owner={pool.POOL_OWNER} end=1')
        self.assertEqual(self.ledger(), [])

    def test_an_unclaimed_started_runner_is_ended_and_a_held_one_is_left_to_its_holder(self):
        self.script('circlepool', CIRCLE)
        names = pool.start_runners(P.LINUX_POOL, 2, 100)
        board = 'circlepool-11 up FREE\ncirclepool-12 up held 3m golden G-12 someone\n'
        with mock.patch.object(pool, 'board', lambda: board):
            pool.end_unclaimed(names)
        self.assertEqual([call.split(' owner=')[0] for call in self.calls()[1:]], ['circlepool stop 11'])
        self.assertEqual(self.ledger(), ['circlepool-12'])

    def test_releasing_the_claim_ends_the_runner_before_its_lock_is_freed(self):
        self.script('circlepool', CIRCLE)
        names = pool.start_runners(P.LINUX_POOL, 1, 100)
        events = []
        world = fake.World(self)
        with mock.patch.object(pool, 'LOCKS', world.locks), mock.patch.object(
                pool, 'run_tool', lambda *args, **how: events.append(args[0]) or mock.MagicMock(returncode=0, stdout='', stderr='')):
            (world.locks / names[0]).mkdir(parents=True)
            (world.locks / names[0] / 'owner').write_text('purpose\n')
            claim = pool.Claim(names[0], 'purpose')
            claim.release()
        self.assertEqual(self.calls()[-1].split(' owner=')[0], 'circlepool stop 11')
        self.assertEqual(events, ['free'])
        self.assertEqual(self.ledger(), [])


class Reservation(Scripts):
    def setUp(self):
        super().setUp()
        self.world = budget.world_of(self, budget.THREE_HOSTS)
        test = meta.golden('G-12', title='t', platforms=(P.LINUX,), asserts=['a'], timeout=60,
                           breaks={'x': 'break x'})(lambda t: None).golden
        self.t = self.world.cell(test, P.LINUX)
        self.t.runner_wait = context.RunnerWait(queue_seconds=60)
        self.asked, self.ended = [], []
        patches = [mock.patch.object(pool, 'end_unclaimed', lambda names, log=None: self.ended.append(list(names))),
                   mock.patch('time.sleep')]
        for patch in patches:
            patch.start()
            self.addCleanup(patch.stop)

    def reserve(self, count):
        return hostbudget.reserve(self.t, count, 100, 'golden G-12 self test', lambda claim: None)

    def lock(self, name):
        (self.world.locks / name).mkdir(parents=True, exist_ok=True)
        (self.world.locks / name / 'owner').write_text('another lane\n')

    def start_adds(self, *names):
        def start(pool_name, count, need, log=None):
            self.asked.append((pool_name, count, need))
            fake.BOARD += ''.join(f'{name} up FREE\n' for name in names)
            return list(names)
        return mock.patch.object(pool, 'start_runners', start)

    def test_the_shortfall_and_only_the_shortfall_is_started(self):
        self.lock('linuxpool-1')
        with self.start_adds('circlepool-7'):
            claims = self.reserve(3)  # two of the three are free: one is missing
        self.assertEqual(self.asked, [(P.LINUX_POOL, 1, 100)])
        self.assertIn('circlepool-7', sorted(claim.name for claim in claims))
        self.assertEqual(self.ended, [['circlepool-7']])  # held by the reservation: end_unclaimed leaves held ones alone

    def test_nothing_is_started_when_enough_hosts_are_free(self):
        with self.start_adds('circlepool-7'):
            self.reserve(2)
        self.assertEqual(self.asked, [])

    def test_a_reservation_that_fails_ends_the_runners_nobody_holds(self):
        for name in ('linuxpool-1', 'linuxpool-2', 'linuxpool-3'):
            self.lock(name)
        self.t.runner_wait = context.RunnerWait(queue_seconds=0)
        with mock.patch.object(pool, 'start_runners', lambda *a, **k: ['circlepool-9']):
            with self.assertRaises(V.SetupError):
                self.reserve(1)
        self.assertEqual(self.ended, [['circlepool-9']])

    def test_when_no_runner_can_be_started_the_error_names_why(self):
        for name in ('linuxpool-1', 'linuxpool-2', 'linuxpool-3'):
            self.lock(name)
        self.t.runner_wait = context.RunnerWait(queue_seconds=0)

        def fails(*a, **k):
            raise V.SetupError('step "circlepool.sh start 1 1": exit 1: boom')
        with mock.patch.object(pool, 'start_runners', fails):
            with self.assertRaisesRegex(V.SetupError, r'free runners could not be started: step "circlepool\.sh start 1 1"'):
                self.reserve(1)


class SingleClaim(Scripts):
    def setUp(self):
        super().setUp()
        self.world = budget.world_of(self, budget.THREE_HOSTS)
        patch = mock.patch('time.sleep')
        patch.start()
        self.addCleanup(patch.stop)

    def test_a_mac_claim_with_no_free_mac_starts_one_and_takes_it(self):
        asked = []

        def start(pool_name, count, need, log=None):
            asked.append((pool_name, count, need))
            fake.BOARD += 'macpool-1 up FREE\n'
            return ['macpool-1']
        with mock.patch.object(pool, 'start_runners', start):
            claim, value = pool.claim_prepared('macpool', 100, 'golden G-12 mac', lambda name: name, wait=600)
        self.assertEqual((claim.name, value, asked), ('macpool-1', 'macpool-1', [('macpool', 1, 100)]))
        claim.keep('test')

    def test_a_free_mac_means_nothing_is_started(self):
        fake.BOARD += 'macpool-2 up FREE\n'
        with mock.patch.object(pool, 'start_runners', side_effect=AssertionError('must not start')):
            claim, _ = pool.claim_prepared('macpool', 100, 'golden G-12 mac', lambda name: name, wait=600)
        claim.keep('test')

    def test_a_failed_start_is_named_in_the_error_beside_the_other_reasons(self):
        def fails(*a, **k):
            raise V.SetupError('step "winpool.sh start 1 1": exit 1: boom')
        with mock.patch.object(pool, 'start_runners', fails), self.assertRaisesRegex(
                V.SetupError, r'free runners: step "winpool\.sh start 1 1"'):
            pool.claim_prepared('winpool', 100, 'golden G-12 win', lambda name: name, wait=0)

    def test_unclaimed_started_runners_are_ended_when_the_claim_gives_up(self):
        ended = []
        with mock.patch.object(pool, 'start_runners', lambda *a, **k: ['winpool-5']), \
                mock.patch.object(pool, 'end_unclaimed', lambda names, log=None: ended.append(list(names))):
            with self.assertRaises(V.SetupError):
                pool.claim_prepared('winpool', 100, 'golden G-12 win', lambda name: name, wait=0)
        self.assertEqual(ended, [['winpool-5']])


if __name__ == '__main__':
    unittest.main()
