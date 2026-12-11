"""G-58 with fake ssh and a fake browser: the refusals, the order (logs before the restart), the exact commands each host
gets (only the session's edge container restarts), the gap reading and one cell per run."""
import json
import os
from pathlib import Path
import re
import shlex
import tempfile
import threading
import time
import unittest
from unittest import mock

from e2e.core import meta, plan, runner, verdict as V
from e2e.core.context import T
from e2e.suites.golden import g58_edge_restart_terminal as g58

NODES = {'root@eu': 'node_' + '1' * 8 + '-1111-1111-1111-' + '1' * 12,
         'root@us': 'node_' + '2' * 8 + '-2222-2222-2222-' + '2' * 12}
CONFIG = {'regions': [{'name': 'europe', 'host': 'root@eu', 'vantage': 'europe'},
                      {'name': 'us', 'host': 'root@us', 'vantage': 'us'}],
          'vantages': [{'name': 'europe', 'host': 'root@eu-canary', 'check': 'x'},
                       {'name': 'us', 'host': 'root@us-canary', 'check': 'x'}]}
GOOD = {'before': {'reconnects': '0', 'replays': '0', 'gaps': '0'},
        'after': {'reconnects': '1', 'replays': '1', 'gaps': '0'},
        'numbers': list(range(1, g58.LINES + 1)), 'phase': 'attached', 'phases': ['attached', 'reconnecting'],
        'echo': '', 'serverErrors': []}


class Hosts:
    """remote(): every (host, script) in order; the edge hosts answer as pbh nodes, the canary hosts with a green run."""

    def __init__(self, nodes=NODES, canary_ok=True):
        self.calls, self.nodes, self.canary_ok = [], nodes, canary_ok

    def __call__(self, host, script, timeout=120):
        self.calls.append((host, script))
        if script == g58.NODE_SCAN:
            return (0, f'PAPERBOAT_SENTRY_NODE={self.nodes[host]}\n') if host in self.nodes else (0, '')
        if script == g58.RUNNING:
            return 0, 'true\n'
        if script == g58.METRICS:
            return 0, 'paperboat_reporting_enabled 1\n'
        if script == g58.CANARY:
            return 0, json.dumps({'started': g58.now(), 'ok': self.canary_ok}) + '\n'
        return 0, 'log line\n'

    def to(self, host):
        return [script for at, script in self.calls if at == host]


class Session:
    """The browser runner's files and a driver that plays g58_edge_term.mjs's side of the handshake."""

    out = '/runner/out/edgeterm-1'

    def __init__(self, result, ticket=None):
        self.files, self.result, self.lock = {}, result, threading.Lock()
        self.ticket = ticket or {'edge': NODES['root@eu'], 'host': 'm.runtime.example.test'}
        self.runner = self

    def ssh(self, script, input=None, timeout=60):
        wrote = re.fullmatch(r'umask 077; printf %s (.+) > (\S+)', script)
        with self.lock:
            if wrote:
                self.files[shlex.split(wrote[2])[0]] = shlex.split(wrote[1])[0]
                return 0, '', ''
            path = shlex.split(script)[1]
            return (0, self.files[path], '') if path in self.files else (1, '', 'No such file')

    def wait(self, *names):
        for _ in range(200):
            found = [name for name in names if f'{self.out}/{name}' in self.files]
            if found:
                return found[0]
            threading.Event().wait(0.05)  # time.sleep is patched out for the body
        raise V.CheckFailed(f'no {names}')

    def run(self, script, args=None, env=None, timeout=300):
        assert script == 'g58_edge_term' and args['lines'] == g58.LINES
        with self.lock:
            self.files[f'{self.out}/edge.json'] = json.dumps(self.ticket)
        if self.wait('go', 'abort') == 'abort':
            raise V.CheckFailed('the controller stopped the row')
        with self.lock:
            self.files[f'{self.out}/printing'] = 'now'
        if self.wait('restarted', 'abort') == 'abort':
            raise V.CheckFailed('the controller stopped the row')
        return self.result


class ReleaseConfig(unittest.TestCase):
    """The operator-local file is never needed: a missing or empty one is a SetupError naming the file, the env
    var and the required shape (never the file's values)."""

    def at(self, text=None):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        path = Path(directory.name) / 'release.json'
        if text is not None:
            path.write_text(text)
        patch = mock.patch.dict(os.environ, {'E2E_RELEASE_CONFIG': str(path)})
        patch.start()
        self.addCleanup(patch.stop)
        return path

    def test_a_missing_file_names_the_file_the_env_var_and_the_shape(self):
        path = self.at()
        with self.assertRaises(V.SetupError) as raised:
            g58.release_config()
        message = str(raised.exception)
        self.assertIn(str(path), message)
        self.assertIn('E2E_RELEASE_CONFIG', message)
        self.assertIn('regions', message)
        self.assertIn('vantages', message)
        self.assertIn('deploy/release.example.json', message)

    def test_a_file_without_regions_or_vantages_is_refused_without_echoing_its_values(self):
        self.at(json.dumps({'regions': [], 'vantages': [{'name': 'us', 'host': 'root@secret.example.test'}]}))
        with self.assertRaises(V.SetupError) as raised:
            g58.release_config()
        message = str(raised.exception)
        self.assertIn('E2E_RELEASE_CONFIG', message)
        self.assertNotIn('secret.example.test', message)

    def test_the_env_var_is_read_when_the_config_is_asked_for(self):
        self.at(json.dumps(CONFIG))
        self.assertEqual(g58.release_config(), CONFIG)


class Row(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        config = Path(directory.name) / 'release.json'
        config.write_text(json.dumps(CONFIG))
        self.dir = Path(directory.name)
        for patch in (mock.patch.dict(os.environ, {'E2E_RELEASE_CONFIG': str(config)}),
                      mock.patch.object(g58.time, 'sleep', lambda s: None)):
            patch.start()
            self.addCleanup(patch.stop)

    def run_row(self, session, hosts):
        test = meta.load('G-58')
        t = T(test, 'linux', 'selftest', 1, self.dir / 'cell')
        t.account = lambda *a: object()
        t.browser = lambda *a, **k: session
        t.machine = lambda *a, **k: mock.Mock(machine_id='m_1')
        with mock.patch.object(g58, 'remote', hosts):
            try:
                g58.run(t)
            except V.CheckFailed as problem:
                return t, str(problem)
        return t, ''

    def test_the_logs_are_saved_before_only_the_edge_container_restarts(self):
        hosts = Hosts()
        t, failed = self.run_row(Session(GOOD), hosts)
        self.assertEqual((failed, t.failed_steps), ('', []))
        self.assertEqual(hosts.to('root@eu'), [g58.NODE_SCAN, 'pbh logs edge --since 30m --lines 10000', 'pbh restart edge',
                                               g58.RUNNING, g58.METRICS, hosts.to('root@eu')[-1]])
        self.assertRegex(hosts.to('root@eu')[-1], r'^pbh logs edge --since \d+s --lines 10000$')
        self.assertEqual(hosts.to('root@us'), [g58.NODE_SCAN])
        self.assertEqual(hosts.to('root@eu-canary'), [g58.CANARY])
        for _, script in hosts.calls:
            self.assertNotRegex(script, r'relay|drain|systemctl|psql|docker (stop|restart|rm|kill)')
        kept = sorted(p.name for p in (self.dir / 'cell' / 'evidence' / 'g58').iterdir())
        self.assertEqual(kept, ['edge-europe-after.log', 'edge-europe-before.log', 'terminal.json'])
        self.assertIn('europe', t.notes['session_edge'])

    def test_an_edge_no_release_region_runs_is_refused_and_nothing_restarts(self):
        hosts = Hosts()
        session = Session(GOOD, ticket={'edge': 'node_' + '9' * 8 + '-9999-9999-9999-' + '9' * 12, 'host': 'x'})
        t, failed = self.run_row(session, hosts)
        self.assertIn('refused', failed)
        self.assertEqual({script for _, script in hosts.calls}, {g58.NODE_SCAN})
        self.assertIn(f'{session.out}/abort', session.files)

    def test_a_ticket_without_an_edge_is_refused_before_any_host_is_asked(self):
        hosts = Hosts()
        t, failed = self.run_row(Session(GOOD, ticket={'edge': '', 'host': ''}), hosts)
        self.assertIn('refused: the browser ticket named no usable edge node', failed)
        self.assertEqual(hosts.calls, [])

    def test_the_only_edge_is_refused(self):
        hosts = Hosts(nodes={'root@eu': NODES['root@eu']})
        t, failed = self.run_row(Session(GOOD), hosts)
        self.assertIn('is the only edge serving', failed)
        self.assertNotIn('pbh restart edge', [script for _, script in hosts.calls])

    def test_a_gap_fails_the_terminal_step_and_the_health_checks_still_run(self):
        hosts = Hosts(canary_ok=True)
        gap = dict(GOOD, numbers=[n for n in range(1, g58.LINES + 1) if n not in (7, 8, 9)])
        t, failed = self.run_row(Session(gap), hosts)
        self.assertEqual(len(t.failed_steps), 1)
        self.assertIn('3 of 400 printed lines missing: 7-9', t.failed_steps[0]['reason'])
        self.assertIn(g58.METRICS, hosts.to('root@eu'))
        self.assertIn(g58.CANARY, hosts.to('root@us-canary'))


class Sequence(unittest.TestCase):
    def test_missing_duplicate_and_out_of_order_lines(self):
        self.assertEqual(g58.sequence_problems([1, 2, 3, 4], 4), [])
        self.assertEqual(g58.sequence_problems([1, 4, 5, 9], 10), ['6 of 10 printed lines missing: 2-3, 6-8, 10'])
        self.assertEqual(g58.sequence_problems([1, 2, 2, 3, 3, 4], 4), ['lines shown more than once: 2-3'])
        self.assertEqual(g58.sequence_problems([1, 3, 2, 4], 4), ['lines out of order: 3 before 2'])

    def test_the_agreed_hooks_only(self):
        self.assertEqual(g58.terminal_problems(GOOD, g58.LINES), [])
        old = dict(GOOD, numbers=None, after={'reconnects': '1', 'replays': '1', 'gaps': None})
        problems = g58.terminal_problems(old, g58.LINES)
        self.assertIn("data-terminal-gaps is None, want \"0\"", problems)
        self.assertTrue(any('no paperboatTerminalText()' in p for p in problems))
        still = dict(GOOD, after={'reconnects': '0', 'replays': '1', 'gaps': '2'}, phases=['attached', 'transport-error'],
                     echo='not echoed', serverErrors=[{'status': 502, 'method': 'GET', 'url': '/x'}])
        problems = ' | '.join(g58.terminal_problems(still, g58.LINES))
        for want in ('data-terminal-reconnects went from', 'data-terminal-gaps is \'2\'', 'transport-error',
                     'a marker typed after the reconnect', '5xx: 502 GET /x'):
            self.assertIn(want, problems)

    def test_carrier_refusals_of_removed_machines_are_excused(self):
        log = '\n'.join(['{"msg":"carrier_connection_failed","reason":"unknown_machine"}',
                         '{"msg":"carrier_connection_failed","reason":"bad_tls"}', '{"msg":"edge_control_request_failed"}'])
        self.assertEqual(g58.refusals(log), {'carrier_connection_failed': 1, 'edge_control_request_failed': 1})


class OnePerRun(unittest.TestCase):
    def test_three_copies_plan_one_cell(self):
        tests = meta.collect()
        groups, own = plan.group_cells(tests, ['G-58', 'G-10'], None, 3)
        self.assertEqual([(test.id, platform, copy) for test, platform, copy in own], [('G-58', 'linux', 1)])
        self.assertEqual(len([g for g in groups if 'G-10' in g.ids]), 9)  # linux, macos, windows x 3 copies
        cells = runner.plan(tests, ['G-58', 'G-12'], ['linux'], 3)
        self.assertEqual(sorted((test.id, copy) for test, _, copy in cells),
                         [('G-12', 1), ('G-12', 2), ('G-12', 3), ('G-58', 1)])


if __name__ == '__main__':
    unittest.main()
