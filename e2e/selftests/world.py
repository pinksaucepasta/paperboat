"""The fake machines of the selftests that run real claim code: a temporary machine list, no ssh."""
from pathlib import Path
import tempfile
from unittest import mock

from e2e.core import meta, platforms as P
from e2e.core.context import T
from e2e.fixtures import accounts, browser, build, claims, devices, serverlogs, teams
from e2e.platforms import guard
from e2e.suites.golden import common, sshsetup

KINDS = (('linux', P.LINUX), ('mac', P.MACOS), ('win', P.WINDOWS))


class World:
    """A machine list of made-up machines, the machines and the fixtures, all writing into one list of events."""

    def __init__(self, case, machines=None):
        self.events, self.devices = [], []
        directory = tempfile.TemporaryDirectory()
        case.addCleanup(directory.cleanup)
        self.directory = Path(directory.name)
        listed = machines or [(f'{name}-{number}', platform) for name, platform in KINDS for number in range(1, 10)]
        path = self.directory / 'machines.tsv'
        path.write_text(''.join(f'{name} {name} {platform}\n' for name, platform in listed))
        take, release = claims.try_claim, claims.Claim.release

        def taken(name, log=lambda text: None):
            claim = take(name, log)
            if claim:
                self.events.append(('take', name))
            return claim

        def freed(claim):
            held = not claim._handle.closed
            release(claim)
            if held and claim._handle.closed:
                self.events.append(('free', claim.name))
        fakes = [
            (claims, 'try_claim', taken), (claims.Claim, 'release', freed),
            (claims, 'golden_host', lambda name: mock.MagicMock(**{'probe.return_value': True, 'run.return_value.code': 0})),
            (guard, 'require_wipeable', lambda host: None),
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
                                                     'E2E_MACHINES': str(path), 'E2E_RUN_DIR': str(self.directory / 'run'),
                                                     'E2E_NETBLOCK_STATE': str(self.directory / 'netblocks')})
        environment.start()
        case.addCleanup(environment.stop)
        self.try_claim = take

    def held(self, name):
        claim = self.try_claim(name)
        if claim:
            claim._handle.close()
        return claim is None

    def work(self, what, platform):
        """Setup that takes time, and the platform of the machine it is about (None: no machine's)."""
        self.events.append(('work', what, platform))

    def make(self, platform, label, host, log):
        device = mock.MagicMock(label=label, platform=platform, host=host, os=platform,
                                is_windows=platform == P.WINDOWS, pb_installs={})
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


def synthetic(body, needs=()):
    return meta.golden('G-12', title='t', platforms=(P.MACOS,), asserts=['a'], timeout=60,
                       breaks={'x': 'break x'}, needs=needs)(body).golden
