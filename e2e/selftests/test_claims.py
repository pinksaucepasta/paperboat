"""Claiming listed machines: one cell at a time per machine, all Linux machines of a cell or none, SETUP-FAIL when the
list can never serve it, nothing outside the list, and each row claims what it declares. No ssh."""
import contextlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

from e2e.core import context, machines, meta, platforms as P, verdict as V
from e2e.fixtures import claims, controller_pb
from e2e.platforms import guard
from e2e.selftests.world import World

ROWS = [(test, platform) for _, test in sorted(meta.collect().items()) for platform in test.platforms]
TWO_LINUX = [('linux-1', P.LINUX), ('linux-2', P.LINUX)]


def listed(case, text):
    """E2E_MACHINES and the lock folder for one test."""
    directory = tempfile.TemporaryDirectory()
    case.addCleanup(directory.cleanup)
    path = Path(directory.name) / 'machines.tsv'
    path.write_text(text)
    environment = mock.patch.dict('os.environ', {'E2E_MACHINES': str(path), 'E2E_RUN_DIR': directory.name + '/run',
                                                 'E2E_REBOOT_HOSTS': ''})
    environment.start()
    case.addCleanup(environment.stop)
    return Path(directory.name)


def never():
    return False


class List(unittest.TestCase):
    def test_a_line_is_name_alias_platform_and_maybe_reboot(self):
        listed(self, '# mine\n\nbox me@box.example.test linux reboot  # comes back\nmini mini macos\n')
        self.assertEqual(machines.read(), {'box': ('box', 'me@box.example.test', 'linux', True),
                                           'mini': ('mini', 'mini', 'macos', False)})

    def test_a_bad_line_is_named_and_one_machine_is_one_line(self):
        for bad in ('box box plan9', 'box -oProxyCommand=x linux', 'box box linux later', 'box box',
                    'box one linux\nbox two linux', 'one box linux\ntwo box linux'):
            with self.subTest(bad=bad):
                listed(self, bad + '\n')
                with self.assertRaisesRegex(V.SetupError, r'line [12]:'):
                    machines.read()

    def test_no_file_says_where_to_put_it(self):
        with mock.patch.dict('os.environ', {'E2E_MACHINES': '/nonexistent/machines.tsv'}):
            with self.assertRaisesRegex(V.SetupError, 'machines.example.tsv'):
                machines.read()

    def test_the_example_file_can_be_read(self):
        with mock.patch.dict('os.environ', {'E2E_MACHINES': str(machines.DEFAULT.parent / 'machines.example.tsv')}):
            self.assertEqual({machine.platform for machine in machines.read().values()}, set(P.HOSTS))


class Unlisted(unittest.TestCase):
    def test_only_a_listed_machine_under_its_own_alias_may_be_wiped(self):
        listed(self, 'box box-alias linux\n')
        guard.require_golden('box', 'box-alias')
        for name, alias in (('other', 'other'), ('box', 'other'), (None, 'box-alias')):
            with self.subTest(name=name, alias=alias), self.assertRaises(V.SetupError):
                guard.require_golden(name, alias)
        with self.assertRaises(V.SetupError):
            claims.golden_host('other')


class Locks(unittest.TestCase):
    def test_a_machine_is_one_cells_until_released(self):
        listed(self, 'box box linux\n')
        first = claims.try_claim('box')
        self.assertIsNone(claims.try_claim('box'))
        first.release()
        first.release()  # again is harmless
        claims.try_claim('box').release()

    def test_a_process_that_died_holds_nothing(self):
        directory = listed(self, 'box box linux\n')
        code = ('import sys, time\nfrom e2e.fixtures import claims\nheld = claims.try_claim("box")\n'
                'print("held", flush=True)\ntime.sleep(60)\n')
        other = subprocess.Popen([sys.executable, '-c', code], stdout=subprocess.PIPE, text=True,
                                 cwd=Path(__file__).resolve().parents[2], env=dict(os.environ))
        try:
            self.assertEqual(other.stdout.readline(), 'held\n')
            self.assertIsNone(claims.try_claim('box'), f'two processes on one machine ({directory})')
        finally:
            other.kill()
            other.wait()
            other.stdout.close()
        claims.try_claim('box').release()

    def test_a_kept_machine_stays_taken(self):
        listed(self, 'box box linux\n')
        claim = claims.try_claim('box')
        self.addCleanup(claims._KEPT.clear)
        claim.keep('a block on it')
        claim.release()
        self.assertIsNone(claims.try_claim('box'))


class Claim(unittest.TestCase):
    def setUp(self):
        listed(self, 'a a linux\nb b linux\nc c linux reboot\nmini mini macos\n')

    def claim(self, count, prepare=lambda name: name, pause=never, platform=P.LINUX, **how):
        found = claims.claim(platform, count, prepare, pause, **how)
        self.addCleanup(claims.release, [claim for claim, _ in found])
        return [value for _, value in found]

    def free(self, name):
        claim = claims.try_claim(name)
        if claim:
            claim.release()
        return claim is not None

    def test_containers_run_on_linux_machines_and_reboot_ones_come_last_but_in_a_reboot_cell_first(self):
        self.assertEqual(self.claim(3, platform=P.ALPINE), ['a', 'b', 'c'])
        with mock.patch.dict('os.environ', {'E2E_REBOOT_HOSTS': '1'}):
            self.assertEqual(claims.candidates(P.LINUX), ['c', 'a', 'b'])

    def test_more_than_are_listed_is_setup_fail_at_once_naming_the_platform_and_the_file(self):
        for platform, count in ((P.LINUX, 4), (P.WINDOWS, 1), (P.MACOS, 2)):
            with self.subTest(platform=platform):
                with self.assertRaisesRegex(V.SetupError, rf'{count} {platform} machine.*machines.tsv'):
                    claims.claim(platform, count, lambda name: None, self.fail)

    def test_all_or_nothing_while_others_hold_them(self):
        held = [claims.try_claim('a'), claims.try_claim('b')]
        self.addCleanup(claims.release, held)
        with self.assertRaisesRegex(V.SetupError, 'no free machine in time: 2 linux'):
            self.claim(2)
        self.assertTrue(self.free('c'), 'nothing is kept')

    def test_it_waits_for_a_machine_another_cell_frees(self):
        other = claims.try_claim('a')
        self.assertEqual(self.claim(3, pause=lambda: other.release() or True), ['a', 'b', 'c'])

    def test_a_rejected_machine_frees_all_and_another_is_taken(self):
        def prepare(name):
            if name == 'a':
                raise V.SetupError('does not answer over ssh')
            return name
        self.assertEqual(self.claim(2, prepare), ['b', 'c'])
        self.assertTrue(self.free('a'))

    def test_when_too_few_are_usable_it_says_why_and_holds_nothing(self):
        def prepare(name):
            raise V.SetupError('docker is not usable')
        with self.assertRaisesRegex(V.SetupError, 'not usable: a: docker is not usable'):
            self.claim(2, prepare)
        self.assertEqual([name for name in 'abc' if not self.free(name)], [])

    def test_a_stop_while_preparing_frees_everything(self):
        class CellTimeout(BaseException):
            pass

        def prepare(name):
            raise CellTimeout('signal 15')
        with self.assertRaises(CellTimeout):
            self.claim(3, prepare)
        self.assertEqual([name for name in 'abc' if not self.free(name)], [])


@contextlib.contextmanager
def carry_on(self, what, independent=False):
    """Every step runs, whatever the ones before it made of the fakes' answers: claims inside steps count too."""
    with contextlib.suppress(Exception):
        yield


def linux(names):
    return [name for name in names if name.startswith('linux-')]


class DeclaredNeed(unittest.TestCase):
    def whole_row(self, test, platform):
        world = World(self)
        t = world.cell(test, platform)
        # G-58 reads the release config before it claims anything; give it a fake file
        release = world.directory / 'release.json'
        release.write_text(json.dumps({
            'regions': [{'name': 'europe', 'host': 'root@eu.example.test'}, {'name': 'us', 'host': 'root@us.example.test'}]}))
        placed = mock.patch.dict('os.environ', {
            'E2E_G32_EU_HOSTS': 'linux-1,linux-2', 'E2E_G32_US_HOSTS': 'linux-3',
            'E2E_G32_EU_NODE': 'eu.node.example.test', 'E2E_G32_US_NODE': 'us.node.example.test',
            'E2E_G32_EU_REGION': 'eu', 'E2E_EGRESS_ECHO_URL': 'https://echo.example.test',
            'E2E_RELEASE_CONFIG': str(release), 'E2E_GITHUB_CONFIG_REPO': 'owner/config.example.test',
            'E2E_GITHUB_OTHER_REPO': 'owner/other.example.test',
            'E2E_GITHUB_FIXTURE_STATE': str(world.directory / 'state.json')})
        placed.start()
        self.addCleanup(placed.stop)
        patches = world.row_fakes() + [
            mock.patch.object(context.T, 'step', carry_on), mock.patch('time.sleep'),
            mock.patch.object(context.T, 'wait_until', lambda *a, **k: mock.MagicMock()),
            mock.patch.object(context.T, 'pause', lambda *a: None),
            # a whole body reaches code the fakes do not cover: nothing of it may start a real process (ssh, copies)
            mock.patch.object(subprocess, 'run', side_effect=OSError('selftest: no processes')),
            mock.patch.object(subprocess, 'Popen', side_effect=OSError('selftest: no processes')),
            # Client copies the build's pb binary: with build.manifest() a mock, open(<mock>) reads int(mock) == 1 and
            # its `with` closes the real stdout (the interpreter then exits 120 and later prints fail with EBADF)
            mock.patch.object(controller_pb, 'Client')]
        for patch in patches:
            patch.start()
        stopped = None
        try:
            test.body(t)
        except Exception as problem:  # the fakes end most bodies somewhere after their claims
            stopped = problem
        finally:
            takes = world.takes()
            t.run_cleanups()  # before the real clock is back: the cleanups wait for fake devices
            for patch in reversed(patches):
                patch.stop()
        self.assertEqual([name for name in takes if world.held(name)], [], 'every claim is freed by the cleanups')
        return takes, stopped, (t.dir / 'transcript.log').read_text()

    def test_every_row_takes_its_declared_linux_machines_first_and_none_later(self):
        self.assertEqual(len(meta.collect()), len(meta.IDS))
        for test, platform in ROWS:
            with self.subTest(row=test.id, platform=platform):
                takes, stopped, transcript = self.whole_row(test, platform)
                os.fstat(1)  # a row body that closes stdout (an fd taken from a mock) would raise here
                wanted = claims.linux_need(test, platform) + claims.placed_need(test)
                self.assertEqual(takes[:wanted], linux(takes), f'{takes}; body ended: {stopped!r}')
                self.assertEqual(len(linux(takes)), wanted, f'{takes}; body ended: {stopped!r}')
                self.assertNotIn('more Linux machines than its needs declare', transcript)
                # no cell holds two Macs or two Windows machines
                self.assertLessEqual(len(takes) - len(linux(takes)), 1, takes)


def fast_idle(self, seconds):
    time.sleep(0.005)
    self.left -= seconds


def fast_queued(self, seconds):
    self.waiting = True
    time.sleep(0.005)
    self.waiting = False
    self.queue_left -= seconds


class TwoCells(unittest.TestCase):
    def test_two_cells_that_each_need_both_machines_both_finish(self):
        world = World(self, TWO_LINUX)
        both_hold_one = threading.Barrier(2)

        def body(t):
            t.device('first')
            with contextlib.suppress(threading.BrokenBarrierError):
                both_hold_one.wait(0.5)  # the other cell is still queued
            t.device('second')

        test = meta.golden('G-12', title='t', platforms=(P.LINUX,), asserts=['a'], timeout=60, needs=['devices:2'],
                           breaks={'x': 'break x'})(body).golden
        records = []
        patches = [mock.patch.object(context.RunnerWait, 'idle', fast_idle),
                   mock.patch.object(context.RunnerWait, 'queued', fast_queued)]
        for patch in patches:
            patch.start()
        try:
            cells = [world.cell(test, P.LINUX) for _ in range(2)]
            threads = [threading.Thread(target=lambda t=t: records.append(t.execute()), daemon=True) for t in cells]
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join(60)
                self.assertFalse(thread.is_alive())
        finally:
            for patch in reversed(patches):
                patch.stop()
        self.assertEqual([record['verdict'] for record in records], [V.PASS, V.PASS], records)
        held, most = set(), 0
        for kind, name, *_ in (event for event in world.events if event[0] in ('take', 'free')):
            held.add(name) if kind == 'take' else held.discard(name)
            most = max(most, len(held))
        self.assertEqual(most, 2)


if __name__ == '__main__':
    unittest.main()
