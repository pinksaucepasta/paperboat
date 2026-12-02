"""A golden run started in shards (later rows land after the first queues started) is reported as one run of one build."""
import json
import tempfile
import unittest
from pathlib import Path

from e2e.__main__ import main
from e2e.core import runner, verdict as V


def record(test_id, platform, copy, verdict, build='abc123', leftovers=()):
    return {'id': test_id, 'platform': platform, 'copy': copy, 'verdict': verdict, 'step': 's', 'reason': 'r',
            'failed_steps': [], 'notes': {'build_sha': build}, 'support_refs': [], 'leftovers': list(leftovers),
            'directory': f'/x/{test_id}/{platform}/{copy}', 'seconds': 1.0, 'blacksmith': []}


class Shards(unittest.TestCase):
    def shard(self, root, name, records):
        directory = Path(root) / name
        directory.mkdir()
        (directory / 'results.json').write_text(json.dumps(records))
        return str(directory)

    def test_two_shards_of_one_build_make_one_report(self):
        with tempfile.TemporaryDirectory() as root:
            first = self.shard(root, 'linux', [record('G-03', 'linux', 1, V.PASS), record('G-03', 'linux', 2, V.FAIL)])
            later = self.shard(root, 'wave2', [record('G-42', 'web', 1, V.PASS, leftovers=['account x'])])
            out = runner.combine_reports([first, later], str(Path(root) / 'all'))
            text = (Path(out) / 'report.md').read_text()
            self.assertIn('Shards: linux, wave2', text)
            self.assertIn('| G-03 | linux |', text)
            self.assertIn('| G-42 | web |', text)
            self.assertIn('3/3 cells finished', text)
            self.assertIn('Build under test: abc123', text)
            self.assertIn('G-42 web #1: account x', text)
            combined = json.loads((Path(out) / 'results.json').read_text())
            self.assertEqual({r['shard'] for r in combined}, {'linux', 'wave2'})

    def test_shards_of_different_builds_are_refused(self):
        with tempfile.TemporaryDirectory() as root:
            first = self.shard(root, 'a', [record('G-03', 'linux', 1, V.PASS, build='one')])
            later = self.shard(root, 'b', [record('G-42', 'web', 1, V.PASS, build='two')])
            with self.assertRaises(SystemExit):
                runner.combine_reports([first, later], str(Path(root) / 'all'))

    def test_a_shard_still_running_has_no_results_and_is_refused(self):
        with tempfile.TemporaryDirectory() as root:
            first = self.shard(root, 'a', [record('G-03', 'linux', 1, V.PASS)])
            running = Path(root) / 'b'
            running.mkdir()
            with self.assertRaises(SystemExit):
                runner.combine_reports([first, str(running)], str(Path(root) / 'all'))

    def test_the_report_command_takes_more_shards(self):
        with tempfile.TemporaryDirectory() as root:
            first = self.shard(root, 'a', [record('G-03', 'linux', 1, V.PASS)])
            later = self.shard(root, 'b', [record('G-42', 'web', 1, V.PASS)])
            self.assertEqual(main(['report', first, later, '--out', str(Path(root) / 'all')]), 0)
            self.assertTrue((Path(root) / 'all' / 'report.md').is_file())


if __name__ == '__main__':
    unittest.main()
