"""Runners on demand: the run starts them with the pool scripts (fixtures/poolwatch.py, through pool.start_one) and ends
the ones it started; a cell only claims, and never starts or ends a runner. The pool scripts are fakes that write down
how they were called; nothing here reaches GitHub or CircleCI."""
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
    def test_it_asks_for_exactly_the_count_and_never_waits_on_a_queued_circleci_job(self):
        self.script('circlepool', CIRCLE + 'echo "wait=$CIRCLEPOOL_SSH_WAIT" >> "$CALLS"\n')
        names = pool.start_one('circlepool', 3, 1, log=lambda text: None)
        self.assertEqual(names, ['circlepool-11', 'circlepool-12', 'circlepool-13'])
        self.assertEqual(self.calls(), [f'circlepool start 3 1 owner={pool.POOL_OWNER} end=', 'wait=0'])
        self.assertEqual(self.ledger(), names)

    def test_linuxpool_starts_on_the_ready_account(self):
        self.script('linuxpool', LINUX)
        names = pool.start_one('linuxpool', 2, 5, log=lambda text: None)
        self.assertEqual(names, ['linuxpool-21', 'linuxpool-22'])
        self.assertEqual(self.calls(), ['linuxpool plan 2 gh=', 'linuxpool start 2 5 gh=winpool-gh'])

    def test_a_pool_with_fewer_free_slots_is_asked_for_what_it_has(self):
        self.script('circlepool', CIRCLE)
        with mock.patch.dict(os.environ, {'CIRCLE_FREE': '1'}):
            names = pool.start_one('circlepool', 3, 1, log=lambda text: None)
        self.assertEqual(names, ['circlepool-11'])
        self.assertEqual([call.split(' owner=')[0] for call in self.calls()], ['circlepool start 3 1', 'circlepool start 1 1'])

    def test_nothing_started_is_a_setup_error_that_names_the_step_and_leaves_no_ledger(self):
        self.script('circlepool', FAILS)
        with self.assertRaisesRegex(V.SetupError, r'step "circlepool\.sh start 2 1": exit 1: boom'):
            pool.start_one('circlepool', 2, 1, log=lambda text: None)
        self.assertEqual(self.ledger(), [])

    def test_a_missing_script_is_not_retried(self):
        with self.assertRaises(V.SetupError):
            pool.start_one('macpool', 1, 1, log=lambda text: None)
        self.assertEqual(self.calls(), [])
        self.script('macpool', FAILS)
        with mock.patch.dict(os.environ, {'EXIT': '2'}), self.assertRaises(V.SetupError):
            pool.start_one('macpool', 1, 1, log=lambda text: None)
        self.assertEqual(self.calls(), ['macpool start 1 1'])  # a usage error: once

    def test_a_failed_start_is_tried_again_up_to_three_times(self):
        self.script('winpool', FAILS)
        with self.assertRaises(V.SetupError):
            pool.start_one('winpool', 1, 1, log=lambda text: None)
        self.assertEqual(self.calls(), ['winpool start 1 1'] * pool.START_TRIES)


class Ending(Scripts):
    def test_a_failed_start_ends_the_runners_it_announced(self):
        """C4 of the deleted-tests audit: a start that announced runners and then failed leaves none running (each would
        hold its lease: 1 h on circlepool, up to 5 h on GitHub) and none in the ledger."""
        self.script('circlepool', '#!/usr/bin/env bash\necho "circlepool $* end=${POOL_END:-}" >> "$CALLS"\n'
                                  'case "$1" in start) echo "started machines 11 12 for $3 h; waiting for SSH" >&2\n'
                                  'echo "circlepool: CircleCI refused the pipeline" >&2; exit 1 ;; esac\n')
        with mock.patch.object(pool, 'START_TRIES', 1), self.assertRaises(V.SetupError) as raised:
            pool.start_one('circlepool', 2, 1, log=lambda text: None)
        self.assertIn('CircleCI refused the pipeline', str(raised.exception))
        self.assertEqual(self.calls(), ['circlepool start 2 1 end=', 'circlepool stop 11 end=1', 'circlepool stop 12 end=1'])
        self.assertEqual(self.ledger(), [])

    def test_only_a_runner_in_the_ledger_is_ended_and_with_pool_end(self):
        self.script('circlepool', CIRCLE)
        self.assertFalse(pool.end_runner('circlepool-9'))
        self.assertEqual(self.calls(), [])
        names = pool.start_one('circlepool', 1, 1, log=lambda text: None)
        self.assertTrue(pool.end_runner(names[0]))
        self.assertEqual(self.calls()[-1], f'circlepool stop 11 owner={pool.POOL_OWNER} end=1')
        self.assertEqual(self.ledger(), [])

    def test_releasing_a_claim_frees_the_lock_and_leaves_the_runner_for_the_next_cell(self):
        """A runner the run started serves cell after cell while its lease lasts: one cell's release never ends it (it
        ended after one use, and its replacement queued behind lane CI for up to 36 minutes)."""
        self.script('circlepool', CIRCLE)
        names = pool.start_one('circlepool', 1, 1, log=lambda text: None)
        events = []
        world = fake.World(self)
        with mock.patch.object(pool, 'LOCKS', world.locks), mock.patch.object(
                pool, 'run_tool', lambda *args, **how: events.append(args[0]) or mock.MagicMock(returncode=0, stdout='', stderr='')):
            (world.locks / names[0]).mkdir(parents=True)
            (world.locks / names[0] / 'owner').write_text('purpose\n')
            pool.Claim(names[0], 'purpose').release()
        self.assertEqual(events, ['free'])
        self.assertEqual(len(self.calls()), 1)  # the start only
        self.assertEqual(self.ledger(), names)


class CellsNeverStart(Scripts):
    """golden-20261217: 221 cells each ran `<pool>.sh start` for their own shortfall, queued behind the scripts' start
    locks and each other; now no claim of a cell runs a pool script."""

    def setUp(self):
        super().setUp()
        for name in ('circlepool', 'linuxpool', 'macpool', 'winpool'):
            self.script(name, CIRCLE)
        self.world = budget.world_of(self, budget.THREE_HOSTS)
        patch = mock.patch('time.sleep')
        patch.start()
        self.addCleanup(patch.stop)

    def test_a_reservation_short_of_hosts_queues_and_starts_nothing(self):
        for name in ('linuxpool-1', 'linuxpool-2', 'linuxpool-3'):
            (self.world.locks / name).mkdir(parents=True, exist_ok=True)
            (self.world.locks / name / 'owner').write_text('another lane\n')
        test = meta.golden('G-12', title='t', platforms=(P.LINUX,), asserts=['a'], timeout=60,
                           breaks={'x': 'break x'})(lambda t: None).golden
        t = self.world.cell(test, P.LINUX)
        t.runner_wait = context.RunnerWait(queue_seconds=60)
        with self.assertRaisesRegex(V.SetupError, 'could not get 1 Linux host'):
            hostbudget.reserve(t, 1, 100, 'golden G-12 self test', lambda claim: None)
        self.assertEqual(self.calls(), [])

    def test_a_mac_claim_with_no_free_mac_starts_nothing(self):
        with self.assertRaisesRegex(V.SetupError, 'no usable macpool runner'):
            pool.claim_prepared('macpool', 100, 'golden G-12 mac', lambda name: name, wait=0)
        self.assertEqual(self.calls(), [])


if __name__ == '__main__':
    unittest.main()
