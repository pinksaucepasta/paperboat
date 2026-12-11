"""A run's verdicts are sticky: a rerun is the next attempt of the same cell, never a replacement, and no log is overwritten."""
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest import mock

from e2e import __main__ as cli
from e2e.core import meta, runner, verdict as V
from e2e.core.platforms import LINUX


def record(copy, verdict, attempt=None, **more):
    found = {'id': 'G-12', 'platform': LINUX, 'copy': copy, 'verdict': verdict, 'step': 's', 'reason': f'{verdict} {copy}',
             'run': 'run', 'directory': f'/runs/{copy}'}
    if attempt:
        found['attempt'] = attempt
    return {**found, **more}


class Fold(unittest.TestCase):
    def test_a_fail_seen_in_any_attempt_stays_fail_whatever_a_rerun_did(self):
        for attempts in ((V.FAIL, V.PASS), (V.PASS, V.FAIL), (V.FAIL, V.SETUP_FAIL, V.PASS)):
            cell, = runner.fold([record(3, verdict, n) for n, verdict in enumerate(attempts, 1)])
            self.assertEqual((cell['verdict'], cell['copy']), (V.FAIL, 3))
            self.assertEqual([a['verdict'] for a in cell['attempts']], list(attempts))
            self.assertIn(V.FAIL, cell['reason'], 'the cell is the failing attempt: its reason and evidence')

    def test_a_setup_fail_is_cleared_by_a_later_pass_and_both_attempts_are_shown(self):
        cell, = runner.fold([record(2, V.SETUP_FAIL, 1, directory='/first'), record(2, V.PASS, 2, directory='/first/attempt-2')])
        self.assertEqual(cell['verdict'], V.PASS)
        self.assertEqual([(a['attempt'], a['verdict'], a['directory']) for a in cell['attempts']],
                         [(1, V.SETUP_FAIL, '/first'), (2, V.PASS, '/first/attempt-2')])

    def test_setup_fail_in_every_attempt_is_setup_fail(self):
        cell, = runner.fold([record(1, V.SETUP_FAIL, 1), record(1, V.SETUP_FAIL, 2)])
        self.assertEqual(cell['verdict'], V.SETUP_FAIL)

    def test_a_cell_that_ran_once_is_its_own_record_and_cells_stay_apart(self):
        once = record(1, V.PASS)
        folded = runner.fold([once, record(2, V.FAIL), record(2, V.PASS, 2)])
        self.assertIs(folded[0], once)
        self.assertNotIn('attempts', once)
        self.assertEqual([(c['copy'], c['verdict']) for c in folded], [(1, V.PASS), (2, V.FAIL)])

    def test_the_summary_counts_a_cell_once(self):
        attempts = [record(1, V.PASS), record(2, V.FAIL), record(2, V.PASS, 2), record(3, V.SETUP_FAIL), record(3, V.PASS, 2)]
        self.assertEqual(runner.summarise(attempts)[('G-12', LINUX)][:3], (V.FAIL, 2, 3))

    def test_the_report_and_results_show_every_attempt(self):
        run = Path(tempfile.mkdtemp())
        attempts = [record(1, V.FAIL, reason='ssh failed'), record(1, V.PASS, 2), record(2, V.SETUP_FAIL, 1),
                    record(2, V.PASS, 2), record(3, V.PASS)]
        runner.write_report(run, attempts, 3)
        results = json.loads((run / 'results.json').read_text())
        self.assertEqual([(r['copy'], r['verdict']) for r in results], [(1, V.FAIL), (2, V.PASS), (3, V.PASS)])
        self.assertEqual(len(json.loads((run / 'attempts.json').read_text())), 5)
        report = (run / 'report.md').read_text()
        self.assertIn('3/3 cells finished', report)
        self.assertIn('| G-12 | linux | FAIL | 2/3 |', report)
        self.assertIn('### G-12 linux #1: FAIL', report)
        self.assertRegex(report, r'(?s)## Cells with more than one attempt.*G-12 linux #1: FAIL\n  - attempt 1: FAIL .*ssh failed'
                                 r'.*  - attempt 2: PASS.*G-12 linux #2: PASS\n  - attempt 1: SETUP-FAIL.*  - attempt 2: PASS')
        self.assertNotIn('### G-12 linux #2', report, 'a cell cleared by a rerun is not listed as not passed')

    def test_leftovers_of_an_earlier_attempt_stay_in_the_report(self):
        run = Path(tempfile.mkdtemp())
        runner.write_report(run, [record(1, V.FAIL, leftovers=['a VM is still up']), record(1, V.PASS, 2)], 1)
        self.assertIn('a VM is still up', (run / 'report.md').read_text())


def group_cell(verdict, attempt=None):
    return record(1, verdict, attempt, id='CELL-g', rows=['G-90', 'G-91'], leftovers=[])


def row(test_id, verdict, attempt=None):
    return record(1, verdict, attempt, id=test_id)


class GroupRecord(unittest.TestCase):
    """A group cell's own record follows its rows once `e2e rerun` ran them again."""

    def settle(self, *attempts):
        return {r['id']: r for r in runner.fold(list(attempts))}

    def test_a_setup_fail_group_record_becomes_pass_when_every_row_passes_after_the_rerun(self):
        found = self.settle(group_cell(V.SETUP_FAIL), row('G-90', V.SETUP_FAIL), row('G-90', V.PASS, 2), row('G-91', V.PASS))
        self.assertEqual(found['CELL-g']['verdict'], V.PASS)
        self.assertEqual([(a['attempt'], a['verdict']) for a in found['CELL-g']['attempts']], [(1, V.SETUP_FAIL), (2, V.PASS)])
        self.assertEqual(found['G-90']['verdict'], V.PASS)

    def test_it_stays_fail_when_any_row_fails_and_stays_setup_fail_while_a_row_is_still_setup_fail(self):
        found = self.settle(group_cell(V.SETUP_FAIL), row('G-90', V.SETUP_FAIL), row('G-90', V.FAIL, 2), row('G-91', V.PASS))
        self.assertEqual(found['CELL-g']['verdict'], V.FAIL)
        self.assertIn('G-90 FAIL', found['CELL-g']['reason'])
        found = self.settle(group_cell(V.SETUP_FAIL), row('G-90', V.SETUP_FAIL), row('G-90', V.SETUP_FAIL, 2), row('G-91', V.PASS))
        self.assertEqual(found['CELL-g']['verdict'], V.SETUP_FAIL)
        found = self.settle(group_cell(V.FAIL), row('G-90', V.SETUP_FAIL), row('G-90', V.PASS, 2), row('G-91', V.PASS))
        self.assertEqual(found['CELL-g']['verdict'], V.FAIL, 'a FAIL of the group record itself is never cleared')

    def test_nothing_changes_before_a_row_was_rerun_and_a_pass_stays_one(self):
        found = self.settle(group_cell(V.SETUP_FAIL), row('G-90', V.SETUP_FAIL), row('G-91', V.PASS))
        self.assertEqual((found['CELL-g']['verdict'], 'attempts' in found['CELL-g']), (V.SETUP_FAIL, False))
        found = self.settle(group_cell(V.PASS), row('G-90', V.FAIL), row('G-90', V.PASS, 2), row('G-91', V.PASS))
        self.assertEqual((found['CELL-g']['verdict'], 'attempts' in found['CELL-g']), (V.PASS, False))

    def test_a_rerun_runs_the_rows_not_the_group_record_and_the_report_shows_both_attempts(self):
        attempts = [group_cell(V.SETUP_FAIL), row('G-90', V.SETUP_FAIL), row('G-91', V.PASS)]
        tests = {'G-90': object(), 'G-91': object()}
        with mock.patch.object(runner, 'longest_first', lambda cells: cells):
            self.assertEqual([(t, p, c) for t, p, c in runner.rerun_cells(attempts, tests)], [(tests['G-90'], LINUX, 1)])
        run = Path(tempfile.mkdtemp())
        runner.write_report(run, attempts + [row('G-90', V.PASS, 2)], 3)
        report = (run / 'report.md').read_text()
        self.assertIn('- CELL-g linux #1: PASS\n  - attempt 1: SETUP-FAIL', report)
        self.assertIn('  - attempt 2: PASS', report)
        self.assertNotIn('### CELL-g', report)


class Cells(unittest.TestCase):
    """`runner.run` with a cell process that is faked: it writes what a cell writes, by (copy, attempt)."""

    def setUp(self):
        self.run_dir = Path(tempfile.mkdtemp())
        self.verdicts = {}
        self.test = meta.load('G-12')
        for patched in (mock.patch.object(runner.subprocess, 'Popen', self.popen),
                        mock.patch('e2e.fixtures.netblock.recover', lambda *a: []),
                        mock.patch('e2e.fixtures.blacksmith.sweep', lambda *a: []),
                        mock.patch('e2e.fixtures.macsudo.sweep', lambda *a: None)):
            patched.start()
            self.addCleanup(patched.stop)

    def popen(self, argv, stdout, **kwargs):
        directory = Path(argv[argv.index('--directory') + 1])
        copy = int(argv[6])
        attempt = int(directory.name.split('-')[1]) if directory.name.startswith('attempt-') else 1
        verdict = self.verdicts[(copy, attempt)]
        stdout.write(f'process {copy} attempt {attempt}\n'.encode())
        (directory / 'transcript.log').write_text(f'transcript {copy} attempt {attempt}\n')
        if verdict != V.PASS:
            (directory / 'evidence').mkdir()
            (directory / 'evidence' / 'device.log').write_text(f'evidence {copy} attempt {attempt}\n')
        (directory / 'result.json').write_text(json.dumps(
            {'id': 'G-12', 'platform': LINUX, 'copy': copy, 'verdict': verdict, 'step': 's', 'reason': f'{verdict} {copy}',
             'directory': str(directory)}))
        return mock.Mock(returncode=V.EXIT[verdict], pid=1, **{'wait.return_value': V.EXIT[verdict]})

    def go(self, copies, previous=()):
        cells = [(self.test, LINUX, copy) for copy in copies]
        return runner.run(self.run_dir, 'run', cells, 3, announce=lambda text: None, previous=previous)

    def files(self):
        return {str(path.relative_to(self.run_dir)): path.read_bytes() for path in self.run_dir.rglob('*')
                if path.is_file() and path.name in ('transcript.log', 'process.log', 'device.log')}

    def test_a_rerun_is_the_next_attempt_of_the_same_copy_and_keeps_every_file_of_the_first(self):
        self.verdicts = {(1, 1): V.PASS, (2, 1): V.SETUP_FAIL, (3, 1): V.FAIL,
                         (2, 2): V.PASS, (3, 2): V.PASS}
        self.go([1, 2, 3])
        first = self.files()
        previous = runner.load_attempts(self.run_dir)
        cells = runner.rerun_cells(previous, {'G-12': self.test})
        self.assertEqual(sorted(copy for _, _, copy in cells), [2, 3], 'the cell that passed is not run again')
        self.go([copy for _, _, copy in cells], previous)

        cell3 = self.run_dir / 'G-12' / LINUX / '3'
        self.assertTrue((cell3 / 'attempt-2' / 'result.json').exists(), 'copy 3 stays copy 3, in its own directory')
        self.assertFalse((self.run_dir / 'G-12' / LINUX / '1' / 'attempt-2').exists())
        now = self.files()
        for name, body in first.items():
            self.assertEqual(now[name], body, f'{name} was not left as the first attempt wrote it')
        self.assertEqual(len(now), len(first) + 4, 'two more transcripts and two more process logs, no other file added or lost')
        self.assertEqual((cell3 / 'evidence' / 'device.log').read_text(), 'evidence 3 attempt 1\n')

        results = {r['copy']: r for r in json.loads((self.run_dir / 'results.json').read_text())}
        self.assertEqual({copy: r['verdict'] for copy, r in results.items()}, {1: V.PASS, 2: V.PASS, 3: V.FAIL})
        self.assertEqual([a['verdict'] for a in results[3]['attempts']], [V.FAIL, V.PASS])
        self.assertEqual([a['verdict'] for a in results[2]['attempts']], [V.SETUP_FAIL, V.PASS])
        self.assertNotIn('attempts', results[1])
        self.assertEqual(len(json.loads((self.run_dir / 'attempts.json').read_text())), 5)
        report = (self.run_dir / 'report.md').read_text()
        self.assertIn('3/3 cells finished', report)
        self.assertIn('G-12 linux #3: FAIL', report)

    def test_a_cell_that_fails_again_gets_a_third_attempt_directory(self):
        self.verdicts = {(1, 1): V.SETUP_FAIL, (1, 2): V.SETUP_FAIL, (1, 3): V.PASS}
        self.go([1])
        self.go([1], runner.load_attempts(self.run_dir))
        self.go([1], runner.load_attempts(self.run_dir))
        cell, = json.loads((self.run_dir / 'results.json').read_text())
        self.assertEqual((cell['verdict'], [a['attempt'] for a in cell['attempts']]), (V.PASS, [1, 2, 3]))
        self.assertTrue((self.run_dir / 'G-12' / LINUX / '1' / 'attempt-3' / 'transcript.log').exists())

    def test_a_cell_process_log_is_appended_never_truncated(self):
        directory = runner.cell_directory(self.run_dir, self.test, LINUX, 1)
        directory.mkdir(parents=True)
        (directory / 'process.log').write_bytes(b'what the first process said\n')
        self.verdicts = {(1, 1): V.PASS}
        runner.launch(self.run_dir, 'run', self.test, LINUX, 1, '', None, lambda text: None)
        self.assertEqual((directory / 'process.log').read_bytes(),
                         b'what the first process said\nprocess 1 attempt 1\n')

    def test_nothing_of_a_cell_directory_is_ever_deleted_by_the_runner(self):
        self.verdicts = {(1, 1): V.FAIL}
        self.go([1])
        with mock.patch('shutil.rmtree', side_effect=AssertionError('rmtree')), \
                mock.patch.object(Path, 'unlink', side_effect=AssertionError('unlink')), \
                mock.patch('os.remove', side_effect=AssertionError('remove')):
            self.verdicts[(1, 2)] = V.PASS
            self.go([1], runner.load_attempts(self.run_dir))


class Command(unittest.TestCase):
    def rerun(self, attempts, **env):
        run_dir = Path(tempfile.mkdtemp())
        runner.write_report(run_dir, attempts, len(attempts))
        manifest = run_dir / 'manifest.json'
        manifest.write_text(json.dumps({'commit': 'abc123def'}))
        started = {}
        tests = {'G-12': meta.load('G-12')}
        parser = mock.Mock(error=mock.Mock(side_effect=SystemExit(2)))
        args = mock.Mock(run=str(run_dir), jobs=2, azure='')
        with mock.patch.dict(os.environ, env), mock.patch('e2e.fixtures.build.ensure', return_value=manifest), \
                mock.patch.object(cli, 'run_cells', lambda *a: started.update(args=a) or 0):
            code = cli.rerun(parser, tests, args)
            started['sha'] = os.environ.get('E2E_BUILD_SHA')
        return code, started

    def test_a_rerun_runs_the_cells_that_did_not_pass_under_the_same_run_and_build(self):
        notes = {'build_sha': 'abc123def'}
        code, started = self.rerun([record(1, V.PASS, notes=notes), record(2, V.FAIL, notes=notes),
                                    record(3, V.SETUP_FAIL, notes=notes)])
        cells, run_id, run_dir, manifest, args, broken, previous = started['args']
        self.assertEqual((code, sorted(copy for _, _, copy in cells), run_id, started['sha']), (0, [2, 3], 'run', 'abc123def'))
        self.assertEqual(len(previous), 3)

    def test_a_run_that_passed_has_nothing_to_rerun_and_a_sabotage_run_is_refused(self):
        code, started = self.rerun([record(1, V.PASS)])
        self.assertEqual((code, 'args' in started), (0, False))
        with self.assertRaises(SystemExit):
            self.rerun([record(1, V.FAIL, sabotage='daemon-stopped')])

    def test_a_rerun_of_another_build_is_refused(self):
        with self.assertRaises(SystemExit):
            self.rerun([record(1, V.FAIL, notes={'build_sha': 'fff000'})], E2E_BUILD_SHA='fff000')


if __name__ == '__main__':
    unittest.main()
