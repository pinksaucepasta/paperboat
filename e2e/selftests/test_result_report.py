"""What a cell and a run write down: no final verdict before cleanup is over, and every cleanup failure listed."""
import json
from pathlib import Path
import tempfile
import unittest
from unittest import mock

from e2e.core import meta, platforms as P, runner, verdict as V
from e2e.core.context import T

STEP = 'cleanup: pb uninstall leaves nothing behind'


def row():
    return meta.golden('G-12', title='t', platforms=(P.LINUX,), asserts=['a'], timeout=60,
                       breaks={'x': 'break x'})(lambda t: None).golden


def execute(body):
    directory = Path(tempfile.mkdtemp())
    test = meta.golden('G-12', title='t', platforms=(P.LINUX,), asserts=['a'], timeout=60,
                       breaks={'x': 'break x'})(body).golden
    t = T(test, P.LINUX, 'run', 1, directory)
    with mock.patch.object(T, 'evidence', lambda self: None):
        return t.execute(), directory


def on_disk(directory):
    return json.loads((directory / 'result.json').read_text())


class Provisional(unittest.TestCase):
    def during_cleanup(self, fail_in_cleanup):
        """result.json as a reader sees it from the cell's last cleanup, and the cell's end."""
        seen = []

        def body(t):
            t.cleanup(lambda: seen.append(on_disk(t.dir)), 'the last cleanup: a reader looks')
            if fail_in_cleanup:
                t.cleanup(lambda: t.cleanup_failure(STEP, 'left behind'), 'uninstall')
        record, directory = execute(body)
        return seen[0], record, on_disk(directory)

    def test_a_pass_so_far_does_not_read_as_a_verdict_while_cleanup_runs(self):
        seen, record, final = self.during_cleanup(fail_in_cleanup=False)
        self.assertEqual((seen['verdict'], seen['provisional_verdict']), (V.PROVISIONAL, V.PASS))
        self.assertNotIn(V.PROVISIONAL, V.VERDICTS)
        self.assertEqual((record['verdict'], final['verdict']), (V.PASS, V.PASS))
        self.assertNotIn('provisional_verdict', final)

    def test_a_failure_found_by_cleanup_stays_provisional_until_cleanup_ends(self):
        seen, record, final = self.during_cleanup(fail_in_cleanup=True)
        self.assertEqual((seen['verdict'], seen['provisional_verdict']), (V.PROVISIONAL, V.FAIL))
        self.assertEqual([item['step'] for item in seen['failed_steps']], [STEP])
        self.assertEqual((record['verdict'], final['verdict']), (V.FAIL, V.FAIL))

    def test_the_run_never_takes_an_unfinished_cell_for_a_pass(self):
        for so_far, expected in ((V.PASS, V.FAIL), (V.FAIL, V.FAIL), (V.SETUP_FAIL, V.SETUP_FAIL)):
            for code, hung in ((-9, True), (0, False)):
                directory = Path(tempfile.mkdtemp())
                (directory / 'result.json').write_text(json.dumps(
                    {'verdict': V.PROVISIONAL, 'provisional_verdict': so_far, 'reason': 'so far'}))
                record = runner.read_result(directory, row(), P.LINUX, 1, code, hung)
                with self.subTest(so_far=so_far, code=code):
                    self.assertEqual(record['verdict'], expected)
                    self.assertRegex(record['reason'], r'^so far \| the cell never finished its cleanup')
                    self.assertNotIn('provisional_verdict', record)


class EveryCleanupFailureIsListed(unittest.TestCase):
    def test_in_the_result_and_the_report_after_other_failed_steps_with_long_reasons(self):
        def body(t):
            t.cleanup(lambda: t.cleanup_failure(STEP, 'box-b: left behind'), 'uninstall b')
            t.cleanup(lambda: t.cleanup_failure(STEP, 'box-a: left behind'), 'uninstall a')
            for name in ('first', 'second'):
                with t.step(name, independent=True):
                    t.check(False, 'a long reason\n' * 200)
        record, directory = execute(body)
        self.assertEqual([item['step'] for item in on_disk(directory)['failed_steps']], ['first', 'second', STEP, STEP])
        run = Path(tempfile.mkdtemp())
        runner.write_report(run, [record], 1)
        report = (run / 'report.md').read_text()
        self.assertIn('- failed steps (4):', report)
        self.assertIn(f'  - {STEP}: box-a: left behind', report)
        self.assertIn(f'  - {STEP}: box-b: left behind', report)
        self.assertEqual(len(json.loads((run / 'results.json').read_text())[0]['failed_steps']), 4)

    def test_in_a_setup_fail_cell_too_whose_verdict_stays(self):
        def body(t):
            t.cleanup(lambda: t.cleanup_failure(STEP, 'left behind'), 'uninstall')
            with t.setup('a runner'):
                raise V.SetupError('no runner')
        record, directory = execute(body)
        self.assertEqual((record['verdict'], on_disk(directory)['verdict']), (V.SETUP_FAIL, V.SETUP_FAIL))
        self.assertEqual([item['step'] for item in on_disk(directory)['failed_steps']], [STEP])


if __name__ == '__main__':
    unittest.main()
