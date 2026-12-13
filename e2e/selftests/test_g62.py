"""G-62's pure parts: the tagged cut rules and their undo, the dropped-packet count, which edges serve the
configured API, the outage watch, and that the dead-man timer is installed before the rules."""
import unittest
from types import SimpleNamespace
from unittest import mock

from e2e.core import meta, plan
from e2e.fixtures import release_edges as E
from e2e.suites.golden import g62_edge_outage as row

API = 'https://api.example.test'


def edge(region, control=API, idle=3600.0):
    return E.Edge(region, f'root@{region}', 'cid-' + region, 'node_' + region, control, idle)


class Clock:
    def __init__(self):
        self.now = 0.0

    def __call__(self):
        return self.now

    def sleep(self, seconds):
        self.now += seconds


class CutRules(unittest.TestCase):
    def test_the_rules_are_tagged_and_the_undo_removes_only_them(self):
        insert, undo = E.cut_rules('nsenter -t 4242 -n', 443, '10.0.0.3', 'g62cut-1')
        self.assertEqual(2, insert.count('--comment g62cut-1 -j DROP'))
        self.assertEqual(2, undo.count('--comment g62cut-1 -j DROP'))
        self.assertIn('--dport 443', insert)
        self.assertIn('-d 10.0.0.3', insert)
        self.assertNotIn(' -F', undo)

    def test_drop_packets_sums_only_this_runs_tagged_rules(self):
        text = ('Chain OUTPUT (policy ACCEPT)\n'
                ' pkts bytes target     prot opt in out     source               destination\n'
                '    7   420 DROP       tcp  --  *      *       0.0.0.0/0            0.0.0.0/0            /* g62cut-1 */ tcp dpt:443\n'
                '   11   660 DROP       tcp  --  *      *       0.0.0.0/0            10.0.0.3           /* g62cut-1 */\n'
                '    5   300 DROP       tcp  --  *      *       0.0.0.0/0            0.0.0.0/0            /* other */\n')
        self.assertEqual(18, E.drop_packets(text, 'g62cut-1'))
        self.assertEqual(0, E.drop_packets(text, 'g62cut-2'))
        self.assertEqual(0, E.drop_packets('', 'g62cut-1'))

    def test_only_edges_reporting_to_the_configured_api_serve(self):
        found = [edge('eu'), edge('us', control='https://api.example.test/'), edge('other', control='https://x.example.test')]
        self.assertEqual(['eu', 'us'], [e.region for e in E.serving(API, found)])
        self.assertEqual(['eu', 'us'], [e.region for e in E.serving(API + '/', found)])


class Watch(unittest.TestCase):
    def test_a_fully_served_outage_has_no_problems(self):
        clock = Clock()
        seen = row.watch(lambda url: (200, True), ['https://a/', 'https://b/'], 10, every=2,
                         clock=clock, sleep=clock.sleep)
        self.assertEqual([], row.served_problems(seen, 'during the control outage'))
        self.assertTrue(all(samples >= 5 for samples, _ in seen.values()))

    def test_a_miss_and_too_few_samples_are_named(self):
        clock = Clock()
        calls = {'n': 0}

        def served(url):
            calls['n'] += 1
            return (502, False) if calls['n'] == 2 else (200, True)
        seen = row.watch(served, ['https://a/'], 10, every=2, clock=clock, sleep=clock.sleep)
        problems = row.served_problems(seen, 'during the control outage')
        self.assertEqual(1, len(problems))
        self.assertIn('https://a/', problems[0])
        self.assertIn('502', problems[0])
        self.assertTrue(row.served_problems({'https://a/': [2, []]}, 'during the control outage'))


class ApplyCut(unittest.TestCase):
    def test_the_dead_man_is_installed_before_the_rules(self):
        calls = []

        def fake_remote(host, script, timeout=120):
            calls.append((host, script))
            return 0, ''

        with mock.patch.object(E, 'remote', fake_remote):
            undo = E.apply_cut(SimpleNamespace(log=lambda *a: None), edge('eu'), 'nsenter -t 4242 -n', 443, '10.0.0.3', 'g62cut-1')
        self.assertEqual(2, len(calls))
        self.assertIn('nohup', calls[0][1])
        self.assertIn('sleep %d' % E.OUTAGE_DEAD_MAN, calls[0][1])
        self.assertIn('iptables -D', calls[0][1])
        self.assertIn('iptables -I OUTPUT', calls[1][1])
        self.assertIn('g62cut-1', undo)


class Registration(unittest.TestCase):
    def test_the_row_is_linux_only_own_and_once_per_run(self):
        test = meta.collect()['G-62']
        self.assertEqual(('linux',), test.platforms)
        self.assertIn('edge-not-cut', test.breaks)
        self.assertEqual(plan.OWN, plan.kind('G-62'))
        self.assertTrue(plan.ROWS['G-62'].once)
        self.assertEqual(1, plan.copies_of('G-62', 3))


if __name__ == '__main__':
    unittest.main()
