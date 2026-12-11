"""A row that must start where pb never was gets such a host or none: used and unreadable ones are released untouched
and another is claimed, and every Mac or Windows claim leaves the marker. The claim code is the real one; the runner
tool and the machines are faked. The Mac scripts also run for real, in a directory with a stand-in sudo."""
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest
from unittest import mock

from e2e.core import platforms as P, verdict as V
from e2e.core.context import T
from e2e.core import meta
from e2e.fixtures import blacksmith, devices, hostbudget, hostmark, pool
from e2e.platforms.macos import MacDevice
from e2e.platforms.windows import WindowsDevice
from e2e.selftests import test_mac_last as mac_last

E2E = Path(__file__).resolve().parents[1]


class Claims(unittest.TestCase):
    """devices.acquire over a pool where each host says what `self.hosts` gives it (a host not named is fresh)."""

    def setUp(self):
        self.world = mac_last.World(self)
        self.hosts, self.did = {}, []
        for target, name, fake in ((devices, 'make', self.make), (devices, 'ensure_clean', self.clean),
                                   (pool, 'order', lambda names, need: sorted(names, key=self.number))):
            patcher = mock.patch.object(target, name, fake)
            patcher.start()
            self.addCleanup(patcher.stop)
        patcher = mock.patch.object(blacksmith, 'KIND', {})  # no paid VM is ever asked for
        patcher.start()
        self.addCleanup(patcher.stop)
        patcher = mock.patch.object(pool, 'start_runners', lambda *args, **kwargs: [])  # on-demand start: none here
        patcher.start()
        self.addCleanup(patcher.stop)
        # no waiting for another runner: the first pass over the pool is the only one
        patcher = mock.patch.object(pool.time, 'sleep', lambda seconds: self.fail('waited for a runner'))
        patcher.start()
        self.addCleanup(patcher.stop)

    @staticmethod
    def number(name):
        return int(name.rsplit('-', 1)[1])

    def clean(self, t, device):
        self.did.append(('clean', device.label.split('-', 1)[1]))

    def make(self, platform, label, host, log):
        name = label.split('-', 1)[1]
        said = self.hosts.get(name, {})
        device = self.world.make(platform, label, host, log)
        answered = device.sh.side_effect

        def shell(script, **keywords):
            done = answered(script, **keywords)
            if hostmark.READ_TO_THE_END in script:
                self.did.append(('read', name))
                rows = ''.join(f'used\t{what}\n' for what in said.get('used', ()))
                done.code, done.stdout = said.get('read', (0, rows + hostmark.READ_TO_THE_END + '\n'))
                done.output = done.stdout
            if hostmark.WRITTEN in script:
                self.did.append(('mark', name))
                done.code, done.stdout = said.get('mark', (0, hostmark.WRITTEN + '\n'))
                done.output = done.stdout
            return done
        device.sh.side_effect = shell
        residue = said.get('leftovers', [])
        if isinstance(residue, BaseException):
            device.leftovers.side_effect = residue
        else:
            device.leftovers.return_value = residue
        return device

    def cell(self, platform):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        t = T(meta.collect()['G-33'], platform, 1, 'run1', Path(directory.name))
        t.runner_wait = mock.Mock(left=0)
        return t

    def claim(self, platform, unused=True):
        return devices.acquire(self.cell(platform), 'machine', platform, unused=unused)

    def of(self, name):
        return [what for what, host in self.did if host == name]

    def taken_and_freed(self, name):
        return [what for what, host in (event for event in self.world.events if len(event) == 2) if host == name]

    def test_a_fresh_host_is_accepted_and_marked_before_it_is_cleaned(self):
        for platform, first in ((P.MACOS, 'macpool-1'), (P.WINDOWS, 'winpool-1')):
            device = self.claim(platform)
            self.assertEqual(device.label, f'machine-{first}')
            self.assertEqual(self.of(first), ['read', 'mark', 'clean'])

    def test_a_used_host_is_released_untouched_and_the_next_one_is_taken(self):
        for platform, kind in ((P.MACOS, 'macpool'), (P.WINDOWS, 'winpool')):
            self.hosts = {f'{kind}-1': {'used': [hostmark.MAC_MARKER]}, f'{kind}-2': {'leftovers': ['state /x/Paperboat']}}
            device = self.claim(platform)
            self.assertEqual(device.label, f'machine-{kind}-3')
            for used in (f'{kind}-1', f'{kind}-2'):
                self.assertEqual(self.of(used), ['read'], 'a refused host is neither marked nor cleaned')
                self.assertEqual(self.taken_and_freed(used), ['take', 'free'])
            self.assertEqual(self.of(f'{kind}-3'), ['read', 'mark', 'clean'])

    def test_a_host_whose_evidence_cannot_be_read_is_refused(self):
        unreadable = {'macpool-1': {'read': (3, '')},                                    # sudo failed
                      'macpool-2': {'read': (0, 'used\t/x\n')},                          # cut off before its end
                      'macpool-3': {'read': (0, '')},                                    # said nothing
                      'macpool-4': {'read': (1, hostmark.READ_TO_THE_END + '\n')},       # failed, whatever it printed
                      'macpool-5': {'leftovers': V.SetupError('cannot inspect machine')}}
        self.hosts = unreadable
        self.assertEqual(self.claim(P.MACOS).label, 'machine-macpool-6')
        for name in unreadable:
            self.assertEqual(self.of(name), ['read'], name)

    def test_with_no_unused_host_left_the_cell_is_setup_fail_and_says_why_of_each(self):
        self.hosts = {f'macpool-{n}': {'used': [hostmark.MAC_MARKER]} for n in range(1, 9)}
        self.hosts['macpool-9'] = {'read': (4, '')}
        with self.assertRaises(V.SetupError) as refused:
            self.claim(P.MACOS)
        said = str(refused.exception)
        self.assertIn('no usable macpool runner', said)
        for n in range(1, 10):
            self.assertIn(f'macpool-{n}: refusing it for a row', said)
        self.assertIn(hostmark.MAC_MARKER, said)
        self.assertIn('cannot read whether pb was ever installed here (exit 4)', said)
        self.assertEqual([name for what, name in self.did if what == 'clean' and name.startswith('mac')], [])

    def test_every_mac_or_windows_claim_marks_and_other_rows_still_take_a_used_host(self):
        for platform, first in ((P.MACOS, 'macpool-1'), (P.WINDOWS, 'winpool-1')):
            self.hosts = {first: {'used': ['anything']}}
            self.assertEqual(self.claim(platform, unused=False).label, f'machine-{first}')
            self.assertEqual(self.of(first), ['mark', 'clean'])

    def test_a_host_that_cannot_be_marked_is_not_used_by_any_row(self):
        self.hosts = {'winpool-1': {'mark': (1, '')}}
        for unused, taken in ((True, 'winpool-2'), (False, 'winpool-3')):  # the first claim still holds winpool-2
            self.did.clear()
            self.assertEqual(self.claim(P.WINDOWS, unused=unused).label, f'machine-{taken}')
            self.assertNotIn('clean', self.of('winpool-1'))

    def test_only_a_mac_or_windows_claim_can_ask_for_an_unused_host(self):
        with self.assertRaisesRegex(V.SetupError, 'harness bug'):
            self.claim(P.LINUX)

    def test_a_linux_claim_is_not_marked(self):
        self.claim(P.LINUX, unused=False)
        self.assertNotIn('mark', [what for what, _ in self.did])


class EveryInstallPath(unittest.TestCase):
    """The marker is written where a Mac or Windows host is claimed, so what has to hold is that no cell gets such a
    host any other way: rows install in many ways (the drivers, `pb install` by hand, a typed one-liner)."""

    def sources(self):
        for path in sorted(E2E.rglob('*.py')):
            if 'selftests' not in path.parts and 'platforms' not in path.parts:
                yield path.relative_to(E2E).as_posix(), path.read_text(encoding='utf-8')

    def test_only_devices_makes_a_mac_or_windows_device(self):
        found = {name for name, text in self.sources()
                 if re.search(r'\b(MacDevice|WindowsDevice)\b|\bdevices\.make\(|\bHOST_DRIVERS\b', text)}
        self.assertEqual(found, {'fixtures/devices.py'})

    def test_only_these_claim_a_pool_runner_and_all_but_devices_take_linux_ones(self):
        claims = {}
        for name, text in self.sources():
            for call in re.findall(r'(?<!def )\b(?:claim_prepared|try_claim)\(([^,\n)]*)', text):
                claims.setdefault(name, set()).add(call)
        self.assertEqual(sorted(claims), ['fixtures/build.py', 'fixtures/devices.py', 'fixtures/hostbudget.py',
                                          'fixtures/pool.py', 'fixtures/sso_idp.py', 'fixtures/warm.py'])
        self.assertEqual(claims['fixtures/sso_idp.py'], {'pool.POOLS[P.LINUX]'})  # one Linux runner for the SSO IdP
        self.assertEqual(claims['fixtures/warm.py'], {'name'})  # `e2e run --preclaim`: pool hosts, adopted by the cells
        self.assertEqual(claims['fixtures/build.py'], {'P.LINUX_POOL'})
        self.assertEqual((claims['fixtures/hostbudget.py'], hostbudget.LINUX), ({'name'}, 'linuxpool'))
        taken_from = set(re.findall(r'pool\.candidates\((\w+),', (E2E / 'fixtures' / 'hostbudget.py').read_text()))
        self.assertEqual(taken_from, {'LINUX'})  # the names it tries to claim are Linux ones

    def test_the_real_user_row_asks_for_an_unused_host(self):
        t = mock.Mock()
        t.device.side_effect = mac_last.FirstStep()
        with self.assertRaises(mac_last.FirstStep):
            meta.collect()['G-33'].body(t)
        t.device.assert_called_once_with('machine', unused=True)


class MarkerSurvives(unittest.TestCase):
    def test_no_cleanup_or_leftover_list_names_or_matches_the_marker(self):
        for marker in (hostmark.MAC_MARKER, hostmark.WINDOWS_MARKER):
            name = re.split(r'[/\\]', marker)[-1]
            self.assertNotIn('paperboat', name.lower())
            for script in (MacDevice.LEFTOVERS, MacDevice.PURGE, WindowsDevice.LEFTOVERS, WindowsDevice.PURGE):
                self.assertNotIn(name, script)
                self.assertNotIn('Users/Shared', script)
        for path in E2E.rglob('*.py'):
            if 'selftests' not in path.parts and path.name != 'hostmark.py':
                self.assertNotIn('pbe2e-host-used', path.read_text(encoding='utf-8'), path.name)

    def test_what_every_mac_and_windows_machine_has_is_not_evidence(self):
        self.assertNotRegex(hostmark.WINDOWS_READ, r'(?i)system32')
        # a runner image's own OpenSSH-Win64 is not pb's: only the exact folder pb installs counts
        self.assertNotIn('Program Files\\OpenSSH*', hostmark.WINDOWS_READ)
        self.assertIn("$e.TrimEnd('\\') -ieq (Join-Path $env:ProgramFiles 'OpenSSH')", hostmark.WINDOWS_READ)
        self.assertNotIn('authorized_keys', hostmark.MAC_READ)


class MacScripts(unittest.TestCase):
    """The Mac read and mark run by a real shell, their absolute paths moved under one directory; sudo is a stand-in."""

    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.home = self.root / 'home'
        (self.root / 'bin').mkdir()
        for folder in ('home', 'Users/Shared', 'var/log/com.apple.xpc.launchd'):
            (self.root / folder).mkdir(parents=True, exist_ok=True)
        self.log = self.root / 'var/log/com.apple.xpc.launchd/launchd.log'
        self.log.write_text('(com.apple.something) exited; checkout /Users/runner/work/github.com/pinksaucepasta/paperboat\n')
        self.sudo('shift; exec "$@"')

    def sudo(self, body):
        path = self.root / 'bin' / 'sudo'
        path.write_text(f'#!/bin/sh\n{body}\n')
        path.chmod(0o755)

    def moved(self, script):
        return re.sub(r'(?<![\w$}"])(/Users/Shared|/var/|/Library/|/usr/local/bin/pb|/opt/homebrew/)',
                      lambda found: str(self.root) + found[1], script).replace(
                          f'"{"/Library/"}', f'"{self.root}/Library/')

    def device(self):
        def sh(script, **_):
            done = subprocess.run(['/bin/sh', '-c', self.moved(script)], capture_output=True, text=True, timeout=30,
                                  env={'HOME': str(self.home), 'PATH': f'{self.root / "bin"}:/usr/bin:/bin'},
                                  stdin=subprocess.DEVNULL, check=False)
            return mock.Mock(code=done.returncode, stdout=done.stdout, output=done.stdout + done.stderr)
        return mock.Mock(os='macos', sh=sh, leftovers=lambda: [])

    def test_the_moved_script_reads_nothing_outside_the_directory(self):
        moved = self.moved(hostmark.MAC_READ)
        for found in re.finditer(r'(?<![\w$}])(/Users/Shared|/var/|/Library/|/usr/local/bin/pb|/opt/homebrew/)', moved):
            self.fail(f'not moved: {moved[found.start():found.start() + 60]}')

    def test_a_fresh_host_has_no_evidence_even_with_the_repository_named_in_the_log(self):
        self.assertEqual(hostmark.evidence(self.device()), [])

    def test_the_mark_is_read_back_by_the_next_claim(self):
        hostmark.mark(self.device(), "golden G-05 macos#1 tag 'quoted' $(touch gone) machine macos")
        marker = self.root / 'Users/Shared/pbe2e-host-used'
        self.assertIn("'quoted' $(touch gone)", marker.read_text())
        hostmark.mark(self.device(), 'a second claim')
        self.assertEqual(len(marker.read_text().splitlines()), 2)
        self.assertEqual(hostmark.evidence(self.device()), [str(marker)])
        with self.assertRaisesRegex(V.SetupError, 'it was used'):
            hostmark.require_unused(self.device())

    def test_folders_a_dangling_link_and_the_service_log_are_evidence(self):
        (self.home / 'Paperboat').mkdir()
        (self.root / 'usr/local/bin').mkdir(parents=True)
        (self.root / 'usr/local/bin/pb').symlink_to('/nowhere')
        (self.root / 'Library/Application Support/Paperboat').mkdir(parents=True)
        self.log.write_text('service state: com.pinksaucepasta.paperboat.hostd.x spawned\n')
        found = hostmark.evidence(self.device())
        self.assertEqual(found, [f'{self.home}/Paperboat', f'{self.root}/usr/local/bin/pb',
                                 f'{self.root}/Library/Application Support/Paperboat',
                                 'launchd.log names a Paperboat service'])

    def test_a_rotated_service_log_counts(self):
        Path(f'{self.log}.1').write_text('com.pinksaucepasta.paperboat.supervisor exited\n')
        self.assertEqual(hostmark.evidence(self.device()), ['launchd.log names a Paperboat service'])

    def test_a_sudo_that_fails_or_a_missing_service_log_is_unreadable_not_fresh(self):
        self.log.unlink()
        with self.assertRaisesRegex(V.SetupError, r'cannot read .*\(exit 4\)'):
            hostmark.evidence(self.device())
        self.sudo('exit 1')
        with self.assertRaisesRegex(V.SetupError, r'cannot read .*\(exit 3\)'):
            hostmark.evidence(self.device())
        with self.assertRaisesRegex(V.SetupError, 'cannot mark'):
            hostmark.mark(self.device(), 'x')


if __name__ == '__main__':
    unittest.main()
