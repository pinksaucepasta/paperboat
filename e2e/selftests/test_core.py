"""The harness must never say PASS for a run that did not show it. No devices, no network: `python3 -m unittest`."""
import contextlib
import dataclasses
import io
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time
import unittest
from unittest import mock

from e2e.core import meta, platforms as P, runner, verdict as V
from e2e.core.context import T
from e2e.core.redact import Redactor


def declare(body, timeout=60, test_id='G-12'):
    return meta.golden(test_id, title='t', platforms=(P.LINUX,), asserts=['a'], timeout=timeout,
                       breaks={'x': 'break x'})(body).golden


def execute(body, broken=''):
    directory = Path(tempfile.mkdtemp())
    t = T(declare(body), P.LINUX, 'run', 1, directory, broken=broken)
    with mock.patch.object(T, 'evidence', lambda self: self.log('evidence taken')):
        record = t.execute()
    return record, directory


class Verdicts(unittest.TestCase):
    def test_pass(self):
        record, directory = execute(lambda t: t.broken('x'))
        self.assertEqual(record['verdict'], V.PASS)
        self.assertEqual(json.loads((directory / 'result.json').read_text())['verdict'], V.PASS)

    def test_failed_check_is_fail_and_names_the_step(self):
        def body(t):
            with t.step('exit code'):
                t.equal(1, 7, 'exit code')
        record, _ = execute(body)
        self.assertEqual((record['verdict'], record['step']), (V.FAIL, 'exit code'))

    def test_an_independent_step_failure_goes_on_and_the_cell_still_fails(self):
        ran = []

        def body(t):
            with t.step('first', independent=True):
                t.check(False, 'one')
            with t.step('second', independent=True):
                ran.append(2)
                {}['missing']
            with t.step('third'):
                ran.append(3)
        record, directory = execute(body)
        self.assertEqual(ran, [2, 3])
        self.assertEqual((record['verdict'], record['step']), (V.FAIL, 'first'))
        self.assertEqual([failed['step'] for failed in record['failed_steps']], ['first', 'second'])
        self.assertEqual(json.loads((directory / 'result.json').read_text())['verdict'], V.FAIL)

    def test_a_setup_error_after_a_recorded_failure_is_still_fail(self):
        def body(t):
            with t.step('first', independent=True):
                t.check(False, 'one')
            with t.setup('claim'):
                raise V.SetupError('no runner')
        self.assertEqual(execute(body)[0]['verdict'], V.FAIL)

    def test_setup_trouble_inside_an_independent_step_stops_the_body(self):
        ran = []

        def body(t):
            with t.step('first', independent=True):
                with t.setup('claim'):
                    raise AssertionError('no runner')
            ran.append(1)
        self.assertEqual(execute(body)[0]['verdict'], V.SETUP_FAIL)
        self.assertEqual(ran, [])

    def test_unexpected_error_in_the_test_phase_is_fail(self):
        record, _ = execute(lambda t: {}['missing'])
        self.assertEqual(record['verdict'], V.FAIL)

    def test_anything_raised_in_setup_is_setup_fail(self):
        def body(t):
            with t.setup('claim'):
                raise AssertionError('no runner')
        self.assertEqual(execute(body)[0]['verdict'], V.SETUP_FAIL)

    def test_setup_error_outside_setup_is_setup_fail(self):
        def body(t):
            raise V.SetupError('lease ended')
        self.assertEqual(execute(body)[0]['verdict'], V.SETUP_FAIL)

    def test_cleanup_failure_is_listed_and_every_cleanup_still_runs(self):
        done = []

        def body(t):
            t.cleanup(lambda: done.append(1), 'first')
            t.cleanup(lambda: 1 / 0, 'second')
        record, _ = execute(body)
        self.assertEqual(done, [1])
        self.assertEqual(len(record['leftovers']), 1)

    def test_a_sabotage_the_body_never_reaches_is_not_a_proof(self):
        record, _ = execute(lambda t: None, broken='x')
        self.assertEqual(record['verdict'], V.SETUP_FAIL)

    def test_undeclared_sabotage_is_refused(self):
        self.assertEqual(execute(lambda t: t.broken('y'))[0]['verdict'], V.SETUP_FAIL)

    def test_wait_until_fails_at_its_bound(self):
        started = time.monotonic()
        record, _ = execute(lambda t: t.wait_until(lambda: False, 1, 'never', interval=0.1))
        self.assertEqual(record['verdict'], V.FAIL)
        self.assertLess(time.monotonic() - started, 5)

    def test_worst(self):
        self.assertEqual(V.worst([]), V.SETUP_FAIL)
        self.assertEqual(V.worst([V.PASS, V.SETUP_FAIL, V.FAIL]), V.FAIL)
        self.assertEqual(V.worst([V.PASS, V.SETUP_FAIL]), V.SETUP_FAIL)


class Runner(unittest.TestCase):
    def test_a_cell_without_a_result_is_not_a_pass(self):
        test = declare(lambda t: None)
        record = runner.read_result(tempfile.mkdtemp(), test, P.LINUX, 1, 0, False)
        self.assertEqual(record['verdict'], V.SETUP_FAIL)

    def test_a_pass_with_a_bad_exit_or_a_hang_is_fail(self):
        test = declare(lambda t: None)
        for code, hung in ((1, False), (0, True)):
            directory = Path(tempfile.mkdtemp())
            (directory / 'result.json').write_text(json.dumps({'verdict': V.PASS}))
            self.assertEqual(runner.read_result(directory, test, P.LINUX, 1, code, hung)['verdict'], V.FAIL)

    def test_one_failed_copy_fails_the_cell_group(self):
        records = [{'id': 'G-12', 'platform': 'linux', 'copy': n, 'verdict': v}
                   for n, v in enumerate((V.PASS, V.FAIL, V.PASS), 1)]
        self.assertEqual(runner.summarise(records)[('G-12', 'linux')][:3], (V.FAIL, 2, 3))

    def test_an_empty_selection_is_an_error(self):
        tests = {'G-12': declare(lambda t: None)}
        with self.assertRaises(ValueError):
            runner.plan(tests, ['G-12'], [P.MACOS], 3)
        with self.assertRaises(ValueError):
            runner.plan(tests, ['G-99'], None, 3)
        self.assertEqual(len(runner.plan(tests, None, None, 3)), 3)


class StartOrder(unittest.TestCase):
    """`e2e run` starts the longest cells first, so that the tail of a run is short. Which cells run does not change."""
    DATA = {'cells': {'G-03/linux': {'p95': 562}, 'G-03/macos': {'p95': 653}, 'G-01/web': {'p95': 506},
                      'G-05/macos': {'p95': 653}, 'G-08/linux': {'p95': 1200}},
            'tests': {'G-08': {'p95': 1000}, 'G-09': {'p95': 400}}}

    def tests(self):
        def test(test_id, platforms, timeout):
            return dataclasses.replace(declare(lambda t: None), id=test_id, platforms=tuple(platforms), timeout=timeout)
        return {test_id: test(test_id, platforms, timeout) for test_id, platforms, timeout in (
            ('G-01', [P.WEB], 600), ('G-02', [P.LINUX, P.WINDOWS], 900), ('G-03', [P.LINUX, P.MACOS], 900),
            ('G-05', [P.MACOS], 900), ('G-08', [P.LINUX, P.DEBIAN], 1500), ('G-09', [P.LINUX], 600),
            ('G-33', [P.MACOS, P.WINDOWS], 2100))}

    def order(self, copies=3, **selection):
        return [(test.id, platform, copy)
                for test, platform, copy in runner.plan(self.tests(), copies=copies, data=self.DATA, **selection)]

    def test_unmeasured_rows_first_by_declared_timeout_then_measured_longest_first_ties_by_id(self):
        rows = list(dict.fromkeys((test_id, platform) for test_id, platform, _ in self.order()))
        self.assertEqual(rows, [
            ('G-33', P.MACOS), ('G-33', P.WINDOWS),            # no measurement: declared 2100 s
            ('G-02', P.LINUX), ('G-02', P.WINDOWS),            # no measurement: declared 900 s
            ('G-08', P.LINUX),                                 # p95 1200 of its own
            ('G-08', P.DEBIAN),                                # none of its own: the row's 1000
            ('G-03', P.MACOS), ('G-05', P.MACOS),              # 653 each: by id
            ('G-03', P.LINUX), ('G-01', P.WEB),                # 562, 506
            ('G-09', P.LINUX)])                                # the row's 400

    def test_the_copies_of_a_row_stay_together_in_copy_order(self):
        order = self.order()
        for row in {(test_id, platform) for test_id, platform, _ in order}:
            positions = [index for index, (test_id, platform, _) in enumerate(order) if (test_id, platform) == row]
            self.assertEqual(positions, list(range(positions[0], positions[0] + 3)), row)
            self.assertEqual([order[index][2] for index in positions], [1, 2, 3])

    def test_the_same_cells_run_whatever_the_order(self):
        tests = self.tests()
        every = [(tests[test_id], platform, copy) for test_id in tests for platform in tests[test_id].platforms
                 for copy in (1, 2, 3)]
        by_id = lambda cells: sorted(cells, key=lambda cell: (cell[0].id, cell[1], cell[2]))
        self.assertEqual(by_id(runner.plan(tests, copies=3, data=self.DATA)), by_id(every))
        self.assertEqual(len(runner.plan(tests, ['G-03', 'G-33'], [P.MACOS], 2, data=self.DATA)), 4)

    def test_with_no_durations_every_row_goes_by_its_declared_timeout_then_id(self):
        empty = {'cells': {}, 'tests': {}}
        order = [(test.id, platform) for test, platform, copy in runner.plan(self.tests(), copies=1, data=empty)]
        self.assertEqual([test_id for test_id, _ in order],
                         ['G-33', 'G-33', 'G-08', 'G-08', 'G-02', 'G-02', 'G-03', 'G-03', 'G-05', 'G-01', 'G-09'])

    def test_a_durations_file_that_cannot_be_read_does_not_stop_the_plan(self):
        with mock.patch.object(runner.durations, 'load', side_effect=OSError('gone')):
            self.assertEqual(len(runner.plan(self.tests(), copies=1)), 11)

    def test_the_result_tables_stay_sorted_by_id(self):
        records = [{'id': test_id, 'platform': platform, 'copy': 1, 'verdict': V.PASS}
                   for test_id, platform in (('G-33', 'macos'), ('G-08', 'linux'), ('G-01', 'web'))]
        self.assertEqual(list(runner.summarise(records)), [('G-01', 'web'), ('G-08', 'linux'), ('G-33', 'macos')])


class Suite(unittest.TestCase):
    def test_every_id_is_declared(self):
        self.assertEqual(sorted(meta.collect()), list(meta.IDS))

    def test_every_recorded_proof_names_a_declared_switch(self):
        tests = meta.collect()
        for test_id, entries in meta.proofs().items():
            for entry in entries:
                self.assertIn(entry['break'], tests[test_id].breaks, test_id)
                self.assertEqual(entry['verdict'], V.FAIL, test_id)

    def test_a_row_waiting_for_its_live_proof_has_none_recorded_and_is_listed_as_pending(self):
        from e2e import __main__ as cli
        tests, proofs = meta.collect(), meta.proofs()
        pending = [test_id for test_id, test in tests.items() if test.proof_pending]
        self.assertEqual(pending, ['G-32', 'G-58', 'G-59', 'G-60', 'G-61', 'G-62', 'G-63', 'G-64'])
        for test_id in pending:
            self.assertNotIn(test_id, proofs, 'a recorded proof removes the pending mark, and nothing else does')
            self.assertEqual(tests[test_id].export(proofs)['proof'], [])
            self.assertTrue(tests[test_id].export(proofs)['proof_pending'])
        said = io.StringIO()
        with contextlib.redirect_stdout(said):
            self.assertEqual(cli.main(['list']), 0)
        lines = {line.split()[0]: line for line in said.getvalue().splitlines() if line.startswith('G-')}
        self.assertIn(' proof=pending ', lines['G-32'])
        self.assertNotIn('pending', lines['G-12'])
        self.assertIn(f'{len(meta.IDS)}/{len(meta.IDS)} tests', said.getvalue())


class BuildSelection(unittest.TestCase):
    def test_a_web_row_that_pairs_a_machine_needs_a_build(self):
        from e2e.__main__ import build_platforms
        with_device = declare(lambda t: None)
        cells = [(dataclasses.replace(with_device, needs=('devices:1',)), P.WEB, 1)]
        self.assertEqual(build_platforms(cells), [P.LINUX, P.WEB])
        cells = [(dataclasses.replace(with_device, needs=('browser',)), P.WEB, 1)]
        self.assertEqual(build_platforms(cells), [P.WEB])


class FrozenBuild(unittest.TestCase):
    def pick(self, pinned, resolved='b' * 40, ancestor=0):
        from e2e.fixtures import build

        def git(*arguments, **options):
            code = ancestor if arguments[0] == 'merge-base' else (0 if resolved else 1)
            return mock.Mock(stdout=resolved + '\n', returncode=code)
        with mock.patch.object(build, 'origin_main', lambda: 'a' * 40), mock.patch.object(build, 'git', git), \
                mock.patch.dict('os.environ', {'E2E_BUILD_SHA': pinned}):
            return build.target_commit()

    def test_origin_main_unless_pinned(self):
        self.assertEqual(self.pick(''), 'a' * 40)
        self.assertEqual(self.pick('bbbbbbbbbbbb'), 'b' * 40)

    def test_an_unknown_or_off_main_pin_is_setup_fail(self):
        for options in ({'resolved': ''}, {'ancestor': 1}):
            with self.assertRaises(V.SetupError):
                self.pick('bbbbbbbbbbbb', **options)


class CandidateBranch(unittest.TestCase):
    """E2E_BUILD_REF against real repositories: an origin with main, a candidate branch and another branch, and a
    controller's clone that has fetched none of the candidate."""

    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        origin, self.clone = Path(directory.name) / 'origin', Path(directory.name) / 'controller'

        def run(where, *arguments):
            return subprocess.run(['git', '-C', str(where), '-c', 'user.name=t', '-c', 'user.email=t@invalid',
                                   '-c', 'commit.gpgsign=false', *arguments], check=True, capture_output=True,
                                  text=True, timeout=60).stdout.strip()

        def commit(message):
            run(origin, 'commit', '--quiet', '--allow-empty', '-m', message)
            return run(origin, 'rev-parse', 'HEAD')
        origin.mkdir()
        run(origin, 'init', '--quiet', '--initial-branch=main')
        self.base = commit('base')
        subprocess.run(['git', 'clone', '--quiet', '--no-local', str(origin), str(self.clone)], check=True,
                       capture_output=True, timeout=60)
        run(origin, 'checkout', '--quiet', '-b', 'rc/one')
        self.candidate = commit('candidate')
        run(origin, 'checkout', '--quiet', '-b', 'other', self.base)
        self.elsewhere = commit('elsewhere')
        run(origin, 'checkout', '--quiet', 'main')

    def pick(self, pinned, ref=None):
        from e2e.fixtures import build
        environment = {'E2E_BUILD_SHA': pinned}
        if ref is not None:
            environment['E2E_BUILD_REF'] = ref
        with mock.patch.object(build.config, 'REPO', self.clone), mock.patch.dict('os.environ', environment):
            if ref is None:
                os.environ.pop('E2E_BUILD_REF', None)
            return build.target_commit()

    def test_a_branch_commit_is_taken_only_when_the_named_branch_has_it(self):
        for ref in (None, '', 'other', 'main'):
            with self.subTest(ref=ref), self.assertRaisesRegex(V.SetupError, 'not a commit on origin/main'):
                self.pick(self.candidate, ref)
        self.assertEqual(self.pick(self.candidate, 'rc/one'), self.candidate)
        self.assertEqual(self.pick(self.candidate[:12], 'rc/one'), self.candidate)
        with self.assertRaisesRegex(V.SetupError, 'or on origin/rc/one'):
            self.pick(self.elsewhere, 'rc/one')

    def test_main_stays_accepted_and_an_unset_pin_is_main_whatever_the_branch(self):
        self.assertEqual(self.pick(self.base, 'rc/one'), self.base)
        self.assertEqual(self.pick('', 'rc/one'), self.base)

    def test_a_branch_origin_does_not_have_is_setup_fail(self):
        with self.assertRaisesRegex(V.SetupError, 'git fetch'):
            self.pick(self.candidate, 'rc/absent')

    def test_a_name_that_is_not_a_plain_branch_reaches_no_git_command(self):
        from e2e.fixtures import build
        ran = []
        real = build.git
        for ref in ('--upload-pack=touch x', '-q', 'rc/one:refs/heads/main', '+rc/one', 'rc/*', 'rc/one ', ' rc/one',
                    'rc/one\n', 'a..b', 'HEAD~1', 'rc/one^', 'refs/heads/rc/one', '/rc', 'rc/', 'rc//one', '.hidden',
                    'rc/.x', 'x.lock', 'x.', '@{-1}', 'a b', 'a\\b', 'x' * 201):
            ran.clear()
            with self.subTest(ref=ref), \
                    mock.patch.object(build, 'git', lambda *a, **k: ran.append(a) or real(*a, **k)), \
                    self.assertRaisesRegex(V.SetupError, 'not a plain branch name'):
                self.pick(self.candidate, ref)
            self.assertEqual([a for a in ran if a[0] == 'fetch'], [('fetch', '--quiet', 'origin', 'main')])


class Redaction(unittest.TestCase):
    def test_registered_values_and_shapes(self):
        redact = Redactor()
        redact.add('hunter2hunter2')
        text = redact('pw=hunter2hunter2 Authorization: Bearer abc.def\n{"enrollment_token":"abcdef123"} '
                      'a.person@example.com https://u:p@host/x?token=abc123 PAPERBOAT_ENROLLMENT_CREDENTIAL=zzz')
        for leaked in ('hunter2', 'abc.def', 'abcdef123', 'a.person@example.com', 'u:p@', 'abc123', 'zzz'):
            self.assertNotIn(leaked, text)


if __name__ == '__main__':
    unittest.main()
