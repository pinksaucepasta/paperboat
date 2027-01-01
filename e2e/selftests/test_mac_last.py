"""A Mac is claimed after every other machine of its cell, is not kept waiting for setup it has no part in, and is freed
first. The fake machines record the order of claims; the claim code is the real one. No ssh."""
from pathlib import Path
import re
import tempfile
import unittest
from unittest import mock

from e2e.core import meta, platforms as P, verdict as V
from e2e.core.context import T
from e2e.selftests.world import World, synthetic

E2E = Path(__file__).resolve().parents[1]
MAC_ROWS = {test_id: test for test_id, test in meta.collect().items() if P.MACOS in test.platforms}


class FirstStep(BaseException):
    """The body reached its first test step: its machines are claimed."""


def stop_at_the_first_step(self, what, independent=False):
    raise FirstStep(what)


class EveryMacRow(unittest.TestCase):
    def dry_run(self, test, broken=''):
        """The row's own body on macOS up to its first step. -> World"""
        world = World(self)
        t = world.cell(test, broken=broken)
        patches = world.row_fakes() + [mock.patch.object(T, 'step', stop_at_the_first_step)]
        for patch in patches:
            patch.start()
        try:
            with self.assertRaises(FirstStep):
                test.body(t)
        finally:
            for patch in reversed(patches):
                patch.stop()
            t.run_cleanups()
        return world

    def test_the_rows_are_found(self):
        self.assertGreaterEqual(len(MAC_ROWS), 19)

    def test_the_mac_is_the_last_host_claimed_and_waits_for_no_one_elses_setup(self):
        for test_id, test in sorted(MAC_ROWS.items()):
            for broken in ('', *test.breaks):
                with self.subTest(row=test_id, broken=broken):
                    world = self.dry_run(test, broken)
                    takes = world.takes()
                    self.assertEqual([name for name in takes if name.startswith('mac-')], takes[-1:],
                                     f'{test_id} must claim exactly one Mac, before its first step and last: {takes}')
                    claimed = world.events.index(('take', takes[-1]))
                    first_free = next(i for i, event in enumerate(world.events) if event[0] == 'free')
                    others = [event for event in world.events[claimed:first_free]
                              if event[0] == 'work' and event[2] != P.MACOS]
                    self.assertEqual(others, [], f'{test_id}: the Mac is held during setup that does not need it')
                    self.assertEqual(world.events[first_free], ('free', takes[-1]), f'{test_id}: the Mac is freed first')


class Refused(unittest.TestCase):
    """A new row cannot get it wrong: after its Mac a cell gets no host at all."""

    def refused(self, after):
        world = World(self)

        def body(t):
            t.account()
            t.device('machine')
            after(t)
        t = world.cell(synthetic(body))
        record = t.execute()
        self.assertEqual(record['verdict'], V.SETUP_FAIL)
        self.assertRegex(record['reason'], r'harness bug: G-12 asks for a \w+ machine .* while it holds the Mac mac-')
        self.assertEqual([name.split('-')[0] for name in world.takes()], ['linux', 'mac'])

    def test_another_linux_host_after_the_mac(self):
        self.refused(lambda t: t.device('peer', platform=P.LINUX))

    def test_a_second_mac(self):
        self.refused(lambda t: t.device('second'))

    def test_inside_an_independent_step(self):
        def later(t):
            with t.step('later', independent=True):
                t.device('peer', platform=P.LINUX)
        self.refused(later)

    def test_a_browser_runner_first_asked_for_after_the_mac(self):
        world = World(self)

        def body(t):
            t.device('machine')
            t.browser()
        record = world.cell(synthetic(body)).execute()
        self.assertEqual(record['verdict'], V.SETUP_FAIL)
        self.assertIn('while it holds the Mac', record['reason'])
        self.assertEqual(len(world.takes()), 1)

    def test_nothing_else_in_the_harness_claims_a_cells_hosts(self):
        callers = {str(path.relative_to(E2E)) for path in E2E.rglob('*.py')
                   if 'selftests' not in path.parts
                   and re.search(r'\bclaims\.(claim|take|try_claim)\(', path.read_text(encoding='utf-8'))}
        # claims.py is the claim loop itself; build.py takes a linux builder before any cell starts; sso_idp.py takes one
        # Linux machine for the minutes it makes the SSO console session (freed before it returns)
        self.assertEqual(callers, {'fixtures/devices.py', 'fixtures/build.py', 'fixtures/sso_idp.py'})


class FreedFirst(unittest.TestCase):
    def run_cell(self, fail, mac_cleanup_breaks=False):
        world = World(self)

        def body(t):
            t.account()
            t.device('peer', platform=P.LINUX)
            mac = t.device('machine')
            if mac_cleanup_breaks:
                mac.cleanup.side_effect = RuntimeError('the Mac does not answer')
            t.cleanup(lambda: world.events.append(('row cleanup', 'on the Mac')), 'a row cleanup')
            t.collector('after the Mac', lambda path: world.events.append(('collect', 'row, needs the Mac')))
            t.check(not fail, 'the product failed')
        # declared as a real row declares them
        record = world.cell(synthetic(body, needs=('account', 'devices:2'))).execute()
        names = {name.split('-')[0]: name for name in world.takes()}
        return world, record, names

    def test_a_pass_frees_the_mac_before_every_other_host(self):
        world, record, names = self.run_cell(fail=False)
        self.assertEqual(record['verdict'], V.PASS)
        self.assertEqual([e for e in world.events if e[0] in ('row cleanup', 'free')][:2],
                         [('row cleanup', 'on the Mac'), ('free', names['mac'])])
        self.assertEqual(len([e for e in world.events if e[0] == 'free']), 3)

    def test_a_fail_takes_only_the_macs_own_evidence_before_freeing_it(self):
        world, record, names = self.run_cell(fail=True)
        self.assertEqual(record['verdict'], V.FAIL)
        freed = world.events.index(('free', names['mac']))
        collected = [e[1] for e in world.events if e[0] == 'collect']
        self.assertEqual([e[1] for e in world.events[:freed] if e[0] == 'collect'], [P.MACOS, 'row, needs the Mac'])
        # then the peer's and the browser runner's logs and the cell's browser files
        self.assertEqual(collected[2:], [P.LINUX, P.LINUX, 'browser', 'server logs'])
        self.assertLess(world.events.index(('row cleanup', 'on the Mac')), freed)
        self.assertEqual(len([e for e in world.events if e[0] == 'free']), 3)
        self.assertEqual(record['leftovers'], [])

    def test_a_mac_whose_cleanup_fails_is_still_freed(self):
        world, record, names = self.run_cell(fail=True, mac_cleanup_breaks=True)
        self.assertIn(('free', names['mac']), world.events)
        self.assertEqual(len(record['leftovers']), 1)


if __name__ == '__main__':
    unittest.main()
