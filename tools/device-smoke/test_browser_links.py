#!/usr/bin/env python3
"""The browser rows (browser_links.py): each row passes only when every step it stands for ran and passed, and smoke.sh
and the preflight know all five. The browsers themselves are the live run."""
import contextlib, json, re, sys, unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import browser_links as links  # noqa: E402

EDGES = ['192.0.2.1', '192.0.2.2']


def green_run():
    steps = [{'step': 'browser_session', 'ok': True}, {'step': 'browser_preview_create', 'ok': True}]
    for name in ('browser_tunnel_out_', 'browser_tunnel_owner_', 'browser_preview_out_', 'browser_preview_owner_'):
        steps += [{'step': name + edge, 'ok': True, 'scenarios': [{'engine': e} for e in ('chromium', 'webkit')]} for edge in EDGES]
    return {'steps': steps + [{'step': name, 'ok': True} for name in links.STATUS_STEPS]}


class Rows(unittest.TestCase):
    def test_all_pass_on_a_green_run_through_both_edges(self):
        for row in links.ROWS:
            ok, detail = links.row_result(row, green_run(), EDGES)
            self.assertTrue(ok, (row, detail))

    def test_one_edge_failing_fails_its_row_only_with_the_reference(self):
        run = green_run()
        step = next(s for s in run['steps'] if s['step'] == 'browser_tunnel_owner_192.0.2.2')
        step.update(ok=False, error='webkit: expected content, got paperboat_error (HTTP 404)', evidence=[{'reference': 'support_x'}])
        got = {row: links.row_result(row, run, EDGES)[0] for row in links.ROWS}
        self.assertEqual([row for row, ok in got.items() if not ok], ['browser-tunnel-owner'])
        self.assertIn('ref=support_x', links.row_result('browser-tunnel-owner', run, EDGES)[1])

    def test_a_step_that_did_not_run_never_passes(self):
        run = {'steps': [{'step': 'browser', 'ok': False, 'error': 'docker is gone'}]}
        for row in links.ROWS:
            ok, detail = links.row_result(row, run, EDGES)
            self.assertFalse(ok, row)
            self.assertIn('docker is gone', detail)
        one_edge = green_run()
        one_edge['steps'] = [s for s in one_edge['steps'] if not s['step'].endswith('192.0.2.2')]
        self.assertFalse(links.row_result('browser-preview-owner', one_edge, EDGES)[0])

    def test_a_broken_fixture_fails_every_requested_row(self):
        fixtures = contextlib.nullcontext(SimpleNamespace(leftovers=[]))  # the real one needs the controller's smoke settings
        with patch.object(links.fx, 'Machines', lambda: fixtures), \
             patch.object(links, 'canary_run', side_effect=RuntimeError('no fixture host')), patch('builtins.print') as printed:
            self.assertEqual(links.main([','.join(links.ROWS)]), 1)
        rows = [json.loads(call.args[0]) for call in printed.call_args_list]
        self.assertEqual([r['check'] for r in rows], list(links.ROWS))
        self.assertTrue(all(r['status'] == 'FAIL' and 'no fixture host' in r['detail'] for r in rows))

    def test_the_suite_runs_and_preflights_every_row(self):
        smoke = (HERE / 'smoke.sh').read_text()
        listed = re.search(r'^BROWSER_LINK_CHECKS="([^"]+)"', smoke, re.M).group(1).split()
        self.assertEqual(listed, list(links.ROWS))
        self.assertIn('\nbrowser_links_run\n', smoke)
        self.assertIn('harness_checks_run browser_links.py "$BROWSER_LINK_CHECKS" ""', smoke)
        import preflight_fixtures
        for row in links.ROWS:
            self.assertIn('edge_addresses', preflight_fixtures.NEEDS[row])
        self.assertIn('edge_addresses', preflight_fixtures.VERIFIERS)
        self.assertIn('| F9-10 |', (HERE.parents[1] / 'CHECKLIST.md').read_text())


if __name__ == '__main__':
    unittest.main()
