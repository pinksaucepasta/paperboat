"""The run's one owner of runner starts (fixtures/poolwatch.py): it starts what the cells still to finish need, counts a
host no new cell can take as missing and ends it once nobody holds it, reads each host's real lease end, reports every
pool against its need at the start and every REPORT_EVERY, and ends what it started when the run is over. The pool
scripts are fakes (E2E_POOL_SCRIPTS) that write the notes the real ones write; nothing reaches GitHub or CircleCI."""
import threading
import time
import unittest
from unittest import mock

from e2e.fixtures import pool, poolwatch
from e2e.selftests import test_on_demand as od

# circlepool.sh as far as the run sees it: notes per dispatched slot (claim + "<epoch> <hours>"), stop with POOL_END
CIRCLE = """#!/usr/bin/env bash
echo "circlepool $* end=${POOL_END:-} wait=${CIRCLEPOOL_SSH_WAIT:-}" >> "$CALLS"
case "$1" in
  start) slots=$(seq $((CIRCLE_BASE + 1)) $((CIRCLE_BASE + $2)))
         for n in $slots; do echo owner > "$NOTES/$n"; echo "$(date +%s) $3" > "$NOTES/$n.lease"; done
         echo "started machines $(echo $slots) for $3 h; waiting for SSH" >&2 ;;
  stop) rm -f "$NOTES/$2"; echo "circlepool-$2 stopping" ;;
esac
"""


class Rounds(od.Scripts):
    def setUp(self):
        super().setUp()
        self.notes = self.dir / 'ssh' / 'circlepool-claims'
        self.notes.mkdir(parents=True)
        self.locks = self.dir / 'locks'
        self.board, self.left, self.lines = '', {}, []
        patches = [mock.patch.object(pool, 'SSH_DIR', self.dir / 'ssh'), mock.patch.object(pool, 'LOCKS', self.locks),
                   mock.patch.object(pool, 'board', lambda: self.board),
                   mock.patch.object(pool, 'golden_host', lambda name: mock.Mock(
                       **{'run.return_value.stdout': self.left.get(name, '')})),
                   mock.patch.dict('os.environ', {'NOTES': str(self.notes), 'CIRCLE_BASE': '10'})]
        for patch in patches:
            patch.start()
            self.addCleanup(patch.stop)
        self.script('circlepool', CIRCLE)

    def starter(self, need, longest=0):
        return poolwatch.Starter(self.dir / 'started', lambda: {'circlepool': need}, lambda: longest, self.lines.append)

    def note(self, slot, ago, held_by=''):
        (self.notes / str(slot)).write_text('owner\n')
        (self.notes / f'{slot}.lease').write_text(f'{int(time.time() - ago)} 1\n')
        if held_by:
            (self.locks / f'circlepool-{slot}').mkdir(parents=True, exist_ok=True)
            (self.locks / f'circlepool-{slot}' / 'owner').write_text(held_by + '\n')
        state = f'held 9m {held_by}' if held_by else 'FREE'
        self.board += f'circlepool-{slot} up {state}\n'

    def ours(self, *slots):
        (self.dir / 'started').mkdir(exist_ok=True)
        for slot in slots:
            (self.dir / 'started' / f'circlepool-{slot}').write_text('1\n')

    def settle(self, starter):
        for start in starter.starts.values():
            start.join(30)

    def reports(self):
        return [line for line in self.lines if line.startswith('pools: ') and ('need' in line or 'no host' in line)]

    def test_it_starts_what_is_missing_once_without_waiting_and_reports_the_shortfall(self):
        self.note(1, 60)
        self.note(2, 60, held_by='golden G-12 linux#1 abc target linux')
        starter = self.starter(5)
        starter.round(report=True)
        self.settle(starter)
        self.assertEqual(self.reports(), ['pools: circlepool held 1, up 2 (2 usable), coming 0, need 5 STARVING'])
        self.assertEqual(self.calls(), ['circlepool start 3 1 end= wait=0'])
        self.assertEqual(self.ledger(), [])  # the run's own ledger, not the default one
        self.assertEqual(sorted(p.name for p in (self.dir / 'started').iterdir()),
                         ['circlepool-11', 'circlepool-12', 'circlepool-13'])
        starter.round(report=True)  # the three are dispatched, not up yet: on their way, nothing more is started
        self.settle(starter)
        self.assertEqual(self.reports()[-1], 'pools: circlepool held 1, up 2 (2 usable), coming 3, need 5')
        self.assertEqual(len(self.calls()), 1)

    def test_free_hosts_that_cover_the_need_start_nothing(self):
        """C1 of the deleted-tests audit: no runner is started while usable hosts alone cover what the cells need."""
        self.note(1, 60)
        self.note(2, 60, held_by='golden G-12 linux#1 abc target linux')
        self.note(3, 60)
        starter = self.starter(3)
        starter.round(report=True)
        self.settle(starter)
        self.assertEqual(self.reports(), ['pools: circlepool held 1, up 3 (3 usable), coming 0, need 3'])
        self.assertEqual(self.calls(), [])

    def test_mac_and_windows_runners_are_started_by_the_run_for_what_it_still_needs(self):
        """C3 and R4: macpool and winpool are started like circlepool, each for the hours the run still needs by its plan
        plus RUN_MARGIN (not a fixed 2 h a longer run outlives), and circlepool stays at its 1 h CircleCI job."""
        for name in ('macpool', 'winpool'):
            self.script(name, f'#!/usr/bin/env bash\necho "{name} $*" >> "$CALLS"\n'
                              'echo "started machines $(seq -s " " 1 $2) for $3 h; waiting for SSH" >&2\n')
        starter = poolwatch.Starter(self.dir / 'started', lambda: {'macpool': 2, 'winpool': 1, 'circlepool': 1},
                                    lambda: 0, self.lines.append, remaining=lambda: 3 * 3600 + 600)
        starter.round(report=True)
        self.settle(starter)
        self.assertEqual(sorted(call.split(' end=')[0] for call in self.calls()),
                         ['circlepool start 1 1', 'macpool start 2 4', 'winpool start 1 4'])  # 3 h 10 + 30 min
        self.assertIn('macpool held 0, up 0 (0 usable), coming 0, need 2 STARVING', self.reports()[0])
        self.assertEqual(sorted(p.name for p in (self.dir / 'started').iterdir()),
                         ['circlepool-11', 'macpool-1', 'macpool-2', 'winpool-1'])

    def test_a_github_runner_lives_what_the_run_still_needs_one_to_five_hours(self):
        self.assertEqual([poolwatch.run_hours(s) for s in (0, 1800, 1801, 2 * 3600, 4 * 3600, 20 * 3600)], [1, 1, 2, 3, 5, 5])

    def test_a_failed_start_is_kept_for_the_cells_claims_and_cleared_by_the_next_good_one(self):
        """C2: a cell that gets no host names why the run could not start runners, not only the run's log."""
        self.script('circlepool', '#!/usr/bin/env bash\necho "circlepool: only 0 of 30 machines are free" >&2\nexit 1\n')
        starter = self.starter(2)
        starter.round(report=False)
        self.settle(starter)
        problem = (self.dir / 'pool-starts' / 'circlepool').read_text()
        self.assertIn('only 0 of 30 machines are free', problem)
        with mock.patch.dict('os.environ', {'E2E_RUN_DIR': str(self.dir)}), \
                mock.patch.object(pool, 'candidates', lambda *a, **k: []):
            with self.assertRaises(pool.V.SetupError) as raised:
                pool.claim_prepared('circlepool', 1800, 'golden G-12', lambda name: None, wait=0)
        self.assertIn('the run could not start circlepool runners:', str(raised.exception))
        self.assertIn('only 0 of 30 machines are free', str(raised.exception))
        self.script('circlepool', CIRCLE)
        starter.retry.clear()
        starter.round(report=False)
        self.settle(starter)
        self.assertFalse((self.dir / 'pool-starts' / 'circlepool').exists())
        with mock.patch.dict('os.environ', {'E2E_RUN_DIR': str(self.dir)}):
            self.assertEqual(pool.start_problem('circlepool'), '')
        (self.dir / 'pool-starts').mkdir(exist_ok=True)
        (self.dir / 'pool-starts' / 'winpool').write_text('12:00:00 the last run\'s problem\n')
        with mock.patch.object(poolwatch, 'INTERVAL', 0.01), self.starter(0):
            pass
        self.assertFalse((self.dir / 'pool-starts' / 'winpool').exists(), 'a rerun in the same directory starts clean')

    def gh_note(self, pool_name, slot, left):
        """A GitHub pool runner up and free with `left` seconds of its job left, started by this run."""
        notes = self.dir / 'ssh' / f'{pool_name}-claims'
        notes.mkdir(parents=True, exist_ok=True)
        (notes / str(slot)).write_text('owner\n')
        (notes / f'{slot}.end').write_text(f'{int(time.time() + left)}\n')
        self.board += f'{pool_name}-{slot} up FREE\n'
        self.ours_named(f'{pool_name}-{slot}')

    def ours_named(self, name):
        (self.dir / 'started').mkdir(exist_ok=True)
        (self.dir / 'started' / name).write_text('1\n')

    def test_a_mac_or_windows_start_that_fails_is_kept_for_the_cells_and_retried_later(self):
        """C3: macpool's and winpool's start error goes the same way as circlepool's: logged, kept for the cells'
        claims, and the pool not asked again before START_RETRY."""
        for name in ('macpool', 'winpool'):
            self.script(name, f'#!/usr/bin/env bash\necho "{name} $*" >> "$CALLS"\necho "{name}: no runner account" >&2\nexit 1\n')
        starter = poolwatch.Starter(self.dir / 'started', lambda: {'macpool': 1, 'winpool': 2}, lambda: 0,
                                    self.lines.append, remaining=lambda: 3600)
        with mock.patch.object(pool, 'START_TRIES', 1):
            starter.round(report=False)
            self.settle(starter)
            for name in ('macpool', 'winpool'):
                self.assertIn(f'{name}: no runner account', (self.dir / 'pool-starts' / name).read_text())
                self.assertTrue(any(line.startswith(f'pools: could not start') and name in line for line in self.lines))
            starter.round(report=False)  # within START_RETRY: neither pool is asked again
            self.settle(starter)
        self.assertEqual(sorted(call.split(' end=')[0] for call in self.calls()), ['macpool start 1 2', 'winpool start 2 2'])

    def test_a_replacement_asks_what_the_run_still_needs_and_a_long_run_stays_within_five_hours(self):
        """R4: a run of 7 h starts its Mac runner for 5 h (the most); when that runner's job runs short, it is ended and
        its replacement is asked for what the run then still needs (2 h left + 30 min: 3 h), never more than 5."""
        self.script('macpool', '#!/usr/bin/env bash\necho "macpool $* end=${POOL_END:-}" >> "$CALLS"\n'
                               'case "$1" in start) echo "started machines 7 for $3 h; waiting for SSH" >&2 ;; esac\n')
        left = [7 * 3600]
        starter = poolwatch.Starter(self.dir / 'started', lambda: {'macpool': 1}, lambda: 1800, self.lines.append,
                                    remaining=lambda: left[0])
        starter.round(report=False)
        self.settle(starter)
        self.gh_note('macpool', 3, 600)  # hours later: a runner of this run with 10 minutes of its job left, free
        left[0] = 2 * 3600
        starter.round(report=False)
        self.settle(starter)
        self.assertEqual([call.split(' end=')[0] for call in self.calls()],
                         ['macpool start 1 5', 'macpool stop 3', 'macpool start 1 3'])

    def test_one_start_per_pool_at_a_time(self):
        release, asked = threading.Event(), []

        def slow(*arguments, **_):
            asked.append(arguments[:2])
            release.wait(10)
            return []
        starter = self.starter(4)
        with mock.patch.object(pool, 'start_one', slow):
            starter.round(report=False)
            starter.round(report=False)
            release.set()
            self.settle(starter)
        self.assertEqual(asked, [('circlepool', 4)])

    def test_a_host_no_new_cell_can_take_is_missing_and_ended_once_nobody_holds_it(self):
        """A circlepool host lives 60 minutes; past the hold plus the take margin it takes no new cell, but its job still
        counts against CircleCI's 30: free, it is ended so that its replacement can run."""
        self.note(3, 3600 - 600)
        self.note(4, 3600 - 600, held_by='golden G-14 linux#2 abc target linux')
        self.ours(3, 4)
        starter = self.starter(2)
        starter.round(report=True)
        self.settle(starter)
        self.assertEqual(self.reports(), ['pools: circlepool held 1, up 2 (0 usable), coming 0, need 2 STARVING'])
        calls = self.calls()
        self.assertIn('circlepool stop 3 end=1 wait=0', calls)
        self.assertNotIn('circlepool stop 4 end=1 wait=0', calls)
        self.assertIn('circlepool start 2 1 end= wait=0', calls)

    def test_the_end_a_runner_reports_is_written_and_read_before_the_dispatch_note(self):
        """A job CircleCI queued for 30 minutes ends 30 minutes after its dispatch note says: the hand-run lease refresh
        of golden-20261217 wrote N.end; now the run does, once per dispatch."""
        self.note(5, 3600 - 900)  # the note says 15 minutes left: no new cell would take it
        self.left['circlepool-5'] = 'lease-left 2700\n'
        starter = self.starter(1)
        starter.round(report=True)
        self.settle(starter)
        self.assertAlmostEqual(pool.lease_left('circlepool-5'), 2700, delta=5)
        self.assertIn('up 1 (1 usable)', self.reports()[0])
        self.left['circlepool-5'] = 'lease-left 1\n'
        starter.round(report=False)  # the same dispatch: not asked again
        self.assertAlmostEqual(pool.lease_left('circlepool-5'), 2700, delta=5)

    def test_another_lanes_host_is_not_counted_and_a_short_one_is_replaced_but_kept_for_shorter_cells(self):
        self.note(1, 60, held_by='lane 7: build')  # held by another lane: not ours to count
        self.note(2, 3600 - 2000)  # 33 minutes left: a take still gives it, the longest cell (40 minutes) does not fit
        self.ours(2)
        starter = self.starter(2, longest=2400)
        starter.round(report=True)
        self.settle(starter)
        self.assertEqual(self.reports(), ['pools: circlepool held 0, up 2 (0 usable), coming 0, need 2 STARVING'])
        self.assertEqual([call.split(' end=')[0] for call in self.calls()], ['circlepool start 2 1'])  # nothing ended

    def test_a_lease_that_could_not_be_read_is_asked_again_next_round(self):
        self.note(5, 3600 - 900)
        starter = self.starter(1)
        starter.round(report=False)
        self.assertFalse((self.notes / '5.end').exists())  # the runner did not say yet
        self.left['circlepool-5'] = 'lease-left 2700\n'
        starter.round(report=False)
        self.settle(starter)
        self.assertAlmostEqual(pool.lease_left('circlepool-5'), 2700, delta=5)

    def test_a_start_still_running_at_the_end_is_waited_for_and_what_it_started_is_ended(self):
        def slow(pool_name, count, hours, log, ledger, stop=None):
            time.sleep(0.3)
            ledger.mkdir(parents=True, exist_ok=True)
            (ledger / 'circlepool-11').write_text('1\n')
            return ['circlepool-11']
        with mock.patch.object(pool, 'start_one', slow), mock.patch.object(poolwatch, 'INTERVAL', 0.01):
            with self.starter(1):
                time.sleep(0.05)
        self.assertEqual([call.split(' end=')[0] for call in self.calls()], ['circlepool stop 11'])

    def test_sigterm_leaves_through_the_same_end(self):
        import signal
        before = signal.getsignal(signal.SIGTERM)
        with mock.patch.object(poolwatch, 'INTERVAL', 0.01), self.assertRaises(SystemExit):
            with self.starter(0):
                self.assertIs(signal.getsignal(signal.SIGTERM), poolwatch._stop)
                poolwatch._stop(signal.SIGTERM, None)
        self.assertIs(signal.getsignal(signal.SIGTERM), before)

    def test_the_run_end_ends_every_runner_it_started_that_nobody_holds(self):
        self.note(5, 60)
        self.note(6, 60, held_by='golden another lane took it')
        self.ours(5, 6, 7)  # 7 is still queued: not up
        self.starter(0).end_all()
        calls = [call.split(' end=')[0] for call in self.calls()]
        self.assertEqual(sorted(calls), ['circlepool stop 5', 'circlepool stop 7'])

    def test_it_reports_at_the_start_and_then_only_every_report_interval(self):
        with mock.patch.object(poolwatch, 'INTERVAL', 0.01), mock.patch.object(poolwatch, 'REPORT_EVERY', 1000):
            with self.starter(0):
                time.sleep(0.3)
        self.assertEqual(self.reports(), ['pools: circlepool held 0, up 0 (0 usable), coming 0, need 0'])


if __name__ == '__main__':
    unittest.main()


class RunWiring(unittest.TestCase):
    def test_the_run_asks_its_starter_for_mac_and_windows_runners_up_to_each_pools_size(self):
        """C3: needed() of a run with macOS and Windows cells names macpool and winpool, each at most its pool's size."""
        import contextlib
        import tempfile
        from pathlib import Path
        from e2e import __main__ as cli
        from e2e.core import plan as plans
        from e2e.fixtures import build
        given = []
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)

        def starter(ledger, wanted, longest, log, remaining):
            given.append(wanted())
            return contextlib.nullcontext()
        with mock.patch.object(build, 'ensure', return_value=Path('/nonexistent/manifest.json')), \
                mock.patch.object(poolwatch, 'Starter', starter), \
                mock.patch.object(plans, 'pool_sizes', lambda: dict(plans.POOL_DEFAULT, macos=1, windows=30, browser=24)), \
                mock.patch.object(cli.runner, 'run', lambda run_dir, *a, **_: (run_dir / 'report.md').write_text('') or []), \
                mock.patch.object(cli.V, 'worst', return_value=cli.V.PASS), mock.patch('builtins.print'), \
                mock.patch.dict('os.environ', {'E2E_EGRESS_ECHO_URL': 'https://echo.example.test'}):
            cli.main(['run', '--tests', 'G-59', '--platforms', 'macos,windows', '--copies', '3', '--jobs', '6',
                      '--run-dir', directory.name])
        self.assertEqual(len(given), 1)
        self.assertEqual(given[0].get('macpool'), 1, f'three Mac cells, one Mac in the pool: {given[0]}')
        self.assertEqual(given[0].get('winpool'), 3, f'three Windows cells: {given[0]}')
