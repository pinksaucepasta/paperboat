"""A Mac is claimed after every other host of its cell, is not kept waiting for setup it has no part in, and is freed
first. A fake runner tool records the order of claims; the claim code is the real one. No ssh, no runners."""
from pathlib import Path
import re
import tempfile
import unittest
from unittest import mock

from e2e.core import meta, platforms as P, verdict as V
from e2e.core.context import T
from e2e.fixtures import accounts, browser, build, devices, pool, serverlogs, teams
from e2e.platforms import guard
from e2e.suites.golden import common, sshsetup

E2E = Path(__file__).resolve().parents[1]
MAC_ROWS = {test_id: test for test_id, test in meta.collect().items() if P.MACOS in test.platforms}
BOARD = ''.join(f'{kind}-{slot} up FREE\n' for kind in ('linuxpool', 'macpool', 'winpool') for slot in range(1, 10))


class FirstStep(BaseException):
    """The body reached its first test step: its hosts are claimed."""


class World:
    """The runner tool, the machines and the fixtures, all writing into one list of events."""

    def __init__(self, case):
        self.events, self.devices = [], []
        directory = tempfile.TemporaryDirectory()
        case.addCleanup(directory.cleanup)
        self.directory = Path(directory.name)
        self.locks = self.directory / 'locks'
        fakes = [
            (pool, 'run_tool', self.tool), (pool, 'LOCKS', self.locks), (pool, 'SSH_DIR', self.directory / 'ssh'),
            (pool, 'STATIC_HOSTS', self.directory / 'none.tsv'),
            (pool, 'golden_host', lambda name: mock.MagicMock(**{'probe.return_value': True})),
            (pool, 'require_lease', lambda *a: 9000), (guard, 'require_wipeable', lambda host: None),
            (devices, 'ensure_clean', lambda t, device: None), (devices, 'make', self.make),
            (browser, 'check_console', lambda t: None), (browser, 'BrowserHost', self.browser_host),
            (browser, 'open_session', self.session), (serverlogs, 'collect', self.server_logs),
            (accounts, 'create', self.account), (accounts, 'pending', self.account),
        ]
        for target, name, fake in fakes:
            patcher = mock.patch.object(target, name, fake)
            patcher.start()
            case.addCleanup(patcher.stop)
        environment = mock.patch.dict('os.environ', {'E2E_BUILD': '', 'E2E_CONTAINER_INSTALL': '',
                                                     'E2E_NETBLOCK_STATE': str(self.directory / 'netblocks')})
        environment.start()
        case.addCleanup(environment.stop)

    def tool(self, command, *arguments, **_):
        done = mock.Mock(returncode=0, stdout='', stderr='')
        if command == 'board':
            done.stdout = ''.join(line.replace(' FREE', ' held 20m a cell')
                                  if (self.locks / line.split()[0] / 'owner').exists() else line
                                  for line in BOARD.splitlines(keepends=True))
        elif command == 'take':
            name, _minutes, purpose = arguments
            if (self.locks / name / 'owner').exists():
                done.returncode = 3
                return done
            (self.locks / name).mkdir(parents=True, exist_ok=True)
            (self.locks / name / 'owner').write_text(purpose + '\n')
            self.events.append(('take', name))
            done.stdout = name + '\n'
        elif command == 'free':
            self.events.append(('free', arguments[0]))
            (self.locks / arguments[0] / 'owner').unlink(missing_ok=True)
        return done

    def work(self, what, platform):
        """Setup that takes time, and the platform of the machine it is about (None: no machine's)."""
        self.events.append(('work', what, platform))

    def make(self, platform, label, host, log):
        device = mock.MagicMock(label=label, platform=platform, host=host, os=platform,
                                is_windows=platform == P.WINDOWS, pb_installs={}, box_on=None)
        # a real device's workdir is a string and path() joins strings (platforms/base.py, windows.py): a row
        # that shlex.quote()s or ps_quote()s a path it built needs the string, not a mock
        device.workdir = 'C:\\work' if platform == P.WINDOWS else '/tmp/work'
        device.path.side_effect = lambda *parts: ('\\'.join(str(part).rstrip('\\') for part in parts)
                                                  if platform == P.WINDOWS else '/'.join(str(part) for part in parts))
        # G-33 makes a user at sysadminctl's prompt and will not go on without having been asked
        device.terminal.return_value.screen.return_value = 'User password:'
        ruled = []

        def shell(script, **_):
            ruled.extend(['rule'] if 'visudo -cf' in script else [])
            done = mock.MagicMock(code=0)
            for line in ('PBE2E-HOSTMARK-WRITTEN', 'PBE2E-HOSTMARK-READ'):  # a host pb was never installed on
                if line in script:
                    done.stdout = line + '\n'
            if 'PBE2E-INBOX-READ' in script:
                done.stdout = 'PBE2E-INBOX-READ\n'
            if 'PBE2E-OPENSSH-READ' in script:  # a Windows machine without OpenSSH
                done.stdout = 'now\t2026-12-01T08:00:00Z\nfolder\tFalse\nPBE2E-OPENSSH-READ\n'
            if '/usr/bin/sudo -n /usr/bin/true' in script:
                done.code, done.output = (1, 'sudo: a password is required') if ruled else (0, '')
            return done
        device.sh.side_effect = shell
        device.install_build.side_effect = lambda *a, **k: self.work('install', platform) or mock.MagicMock()
        device.pair.side_effect = lambda *a, **k: self.work('pair', platform) or mock.MagicMock(code=0)
        device.collect.side_effect = lambda *a: self.events.append(('collect', platform))
        device.cleanup.side_effect = lambda: self.events.append(('cleanup', platform))
        self.devices.append(device)
        return device

    def browser_host(self, t, device):
        host = mock.MagicMock(device=device)
        host.prepare.side_effect = lambda: t.collector('browser', lambda path: self.events.append(('collect', 'browser')))
        return host

    def session(self, t, account=None, name='browser'):
        if account is None:
            browser.host_for(t)
        session = mock.MagicMock()
        session.prepare.side_effect = lambda *engines: self.work('browser engines', None)
        return session

    def account(self, t, role='owner'):
        browser.host_for(t)
        self.work(f'account {role}', None)
        account = mock.MagicMock()
        account.runner.node.side_effect = lambda *a, **k: self.work('invitee inbox', None) or {'email': 'x@example.test'}
        return account

    def server_logs(self, *a):
        self.events.append(('collect', 'server logs'))

    def row_fakes(self):
        """What a row's setup calls besides claims."""
        def provision(t, device, account, name):
            self.work('install and pair', device.platform)
            return device

        def team(*a, **k):
            self.work('team', None)
            return mock.MagicMock()
        return [
            mock.patch.object(devices, 'provision', provision),
            mock.patch.object(devices, 'wait_online', return_value={'id': 'machine_1'}),
            mock.patch.object(devices, 'published_install',
                              lambda t, device, *a, **k: self.work('install', device.platform) or mock.MagicMock()),
            mock.patch.object(devices, 'published_paired_install',
                              lambda t, device, *a, **k: self.work('install', device.platform) or mock.MagicMock()),
            mock.patch.object(common, 'sign_in',
                              lambda t, device, account: self.work('pb login', device.platform)),
            mock.patch.object(common, 'pb_json', return_value=mock.MagicMock()),
            mock.patch.object(sshsetup, 'ensure_sshd'), mock.patch.object(sshsetup, 'ensure_client_tools'),
            mock.patch.object(teams, 'create_with_member', team), mock.patch.object(teams, 'leave_first'),
            mock.patch.object(teams, 'slug', return_value='team-x'),
            mock.patch.object(build, 'manifest', return_value=mock.MagicMock()),
            mock.patch.object(build, 'check_published', return_value='2026.11.20.1'),
            mock.patch.object(build, 'release_before', return_value='2026.11.18.1'),
            mock.patch.object(build, 'broken', return_value=mock.MagicMock()),
            mock.patch('e2e.core.config.install_url', return_value='https://get.example.test'),
            mock.patch('e2e.suites.golden.lifecycle.installed_version', return_value='2026.11.18.1'),
            # rows' own helpers that need a real machine's answers
            mock.patch('e2e.suites.golden.g05_install_macos.manifest_version', return_value='0.0.0'),
            mock.patch('e2e.suites.golden.g06_install_windows.manifest_version', return_value='0.0.0'),
            mock.patch('e2e.suites.golden.g14_file_tools.files', return_value={}),
            mock.patch('e2e.suites.golden.g14_file_tools.make_tree', return_value={}),
            mock.patch('e2e.suites.golden.g22_config_sync.Repository'),
            mock.patch('e2e.fixtures.smoke_g45.build_helper', return_value='/built'),  # G-45 builds its helper in setup
            mock.patch('e2e.fixtures.smoke_g45.stage', return_value='/work/smoke'),
            mock.patch('e2e.suites.golden.lifecycle.wait_offline'),
            mock.patch.object(T, 'secret', lambda self, value: value),
            mock.patch.object(T, 'equal'), mock.patch.object(T, 'check'),
        ]

    def cell(self, test, platform=P.MACOS, broken=''):
        return T(test, platform, 'run', 1, Path(tempfile.mkdtemp(dir=self.directory)), broken=broken)

    def takes(self):
        return [event[1] for event in self.events if event[0] == 'take']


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
                    self.assertEqual([name for name in takes if name.startswith('macpool-')], takes[-1:],
                                     f'{test_id} must claim exactly one Mac, before its first step and last: {takes}')
                    claimed = world.events.index(('take', takes[-1]))
                    first_free = next(i for i, event in enumerate(world.events) if event[0] == 'free')
                    others = [event for event in world.events[claimed:first_free]
                              if event[0] == 'work' and event[2] != P.MACOS]
                    self.assertEqual(others, [], f'{test_id}: the Mac is held during setup that does not need it')
                    self.assertEqual(world.events[first_free], ('free', takes[-1]), f'{test_id}: the Mac is freed first')


def synthetic(body, needs=()):
    return meta.golden('G-12', title='t', platforms=(P.MACOS,), asserts=['a'], timeout=60,
                       breaks={'x': 'break x'}, needs=needs)(body).golden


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
        self.assertRegex(record['reason'], r'harness bug: G-12 asks for a \w+ machine .* while it holds the Mac macpool-')
        self.assertEqual([name.split('-')[0] for name in world.takes()], ['linuxpool', 'macpool'])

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
                   and re.search(r'(?<!def )\b(claim_prepared|try_claim)\(', path.read_text(encoding='utf-8'))}
        # pool.py is the claim loop itself; build.py takes a linux builder before any cell starts; hostbudget.py takes
        # the cell's Linux hosts together, before its first claim in devices.py; sso_idp.py takes one Linux runner for
        # the minutes it makes the SSO console session (no Mac or Windows host, freed before it returns); warm.py
        # (`e2e run --preclaim`) takes the first wave's hosts before any cell starts and holds them without waiting:
        # a cell adopts them in its own claim
        self.assertEqual(callers, {'fixtures/devices.py', 'fixtures/pool.py', 'fixtures/build.py',
                                   'fixtures/hostbudget.py', 'fixtures/sso_idp.py', 'fixtures/warm.py'})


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
        # declared as a real row declares them: only a declared browser is a slot on a shared host
        record = world.cell(synthetic(body, needs=('account', 'devices:2'))).execute()
        names = {name.split('-')[0]: name for name in world.takes()}
        return world, record, names

    def test_a_pass_frees_the_mac_before_every_other_host(self):
        world, record, names = self.run_cell(fail=False)
        self.assertEqual(record['verdict'], V.PASS)
        self.assertEqual([e for e in world.events if e[0] in ('row cleanup', 'free')][:2],
                         [('row cleanup', 'on the Mac'), ('free', names['macpool'])])
        self.assertEqual(len([e for e in world.events if e[0] == 'free']), 3)

    def test_a_fail_takes_only_the_macs_own_evidence_before_freeing_it(self):
        world, record, names = self.run_cell(fail=True)
        self.assertEqual(record['verdict'], V.FAIL)
        freed = world.events.index(('free', names['macpool']))
        collected = [e[1] for e in world.events if e[0] == 'collect']
        self.assertEqual([e[1] for e in world.events[:freed] if e[0] == 'collect'], [P.MACOS, 'row, needs the Mac'])
        # the peer's logs; none of the shared browser host's, only this cell's own browser files
        self.assertEqual(collected[2:], [P.LINUX, 'browser', 'server logs'])
        self.assertLess(world.events.index(('row cleanup', 'on the Mac')), freed)
        self.assertEqual(len([e for e in world.events if e[0] == 'free']), 3)
        self.assertEqual(record['leftovers'], [])

    def test_a_mac_whose_cleanup_fails_is_still_freed(self):
        world, record, names = self.run_cell(fail=True, mac_cleanup_breaks=True)
        self.assertIn(('free', names['macpool']), world.events)
        self.assertEqual(len(record['leftovers']), 1)

    def test_a_dead_mac_is_asked_about_while_it_is_still_locked(self):
        asked = []
        world = World(self)

        def body(t):
            t.device('machine')
            t.watch_runner(mock.Mock(**{'gone.side_effect': lambda when: asked.append(
                [e[0] for e in world.events].count('free'))}))
            t.check(False, 'no answer')
        world.cell(synthetic(body)).execute()
        self.assertEqual(asked[:2], [0, 0])  # at the verdict, and again after the Mac's evidence, before it is freed


if __name__ == '__main__':
    unittest.main()
