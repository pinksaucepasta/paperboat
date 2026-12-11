"""G-39 (machines and teams, by wrapping tools/device-smoke): how a smoke script's result becomes a golden verdict, which
settings and environment each script is given, the claim order, and the SSO/Require-SSO sequence that replaces the Windows-only
sso_windows.py. The smoke scripts' own logic is theirs to test (tools/device-smoke/test_*.py): nothing of it is repeated."""
import contextlib
import json
import os
from pathlib import Path
import shlex
import tempfile
import threading
import unittest
from types import SimpleNamespace
from unittest import mock

from e2e.core import config, meta, platforms as P, verdict as V
from e2e.fixtures import bundlecache, identity, smoke_g39 as S, team_hosts_g39 as H
from e2e.suites.golden import g39_machines_teams as g39


class Ticket:
    """The parts of the cell's T a wrapper touches."""

    def __init__(self):
        self.cleanups, self.secrets, self.logs, self.tag = [], [], [], 'abc123'
        self.notes, self.broken_switches = {}, {}

    def broken(self, name):
        return bool(self.broken_switches.get(name))

    def step(self, *args, **kwargs):
        return contextlib.nullcontext()

    def setup(self, *args, **kwargs):
        return contextlib.nullcontext()

    def note(self, key, value):
        self.notes[key] = value

    def check(self, condition, message):
        if not condition:
            raise V.CheckFailed(message)
        return condition

    def equal(self, got, want, what):
        self.check(got == want, f'{what}: got {got!r}, want {want!r}')

    def cleanup(self, action, what):
        self.cleanups.append((what, action))

    def secret(self, value):
        self.secrets.append(value)
        return value

    def redact(self, text):
        for value in self.secrets:
            text = text.replace(value, '<secret>')
        return text

    def log(self, text):
        self.logs.append(text)

    def unique(self, prefix='gp'):
        return f'{prefix}-abc-12'

    def wait_until(self, probe, timeout, what, interval=1.0, error=V.CheckFailed):
        import time
        deadline = time.monotonic() + timeout
        while True:
            value = probe()
            if value:
                return value
            if time.monotonic() >= deadline:
                raise error(f'not within {timeout}s: {what}')
            time.sleep(min(interval, 0.01))


class Shell:
    """A device: sh() records its script, stdin and env and answers from a script of (code, stdout)."""

    def __init__(self, answers=(), label='box'):
        self.label, self.workdir, self.answers = label, '/work/w', list(answers)
        self.calls, self.written = [], {}
        self.host = SimpleNamespace(argv=lambda command: ['ssh', '-o', 'BatchMode=yes', 'box.example.test', command])

    def sh(self, script, timeout=0, input=None, env=None):
        self.calls.append({'script': script, 'input': input, 'env': env, 'timeout': timeout})
        code, out = self.answers.pop(0) if self.answers else (0, '')
        return SimpleNamespace(code=code, stdout=out, stderr='', ok=lambda: SimpleNamespace(code=code, stdout=out))

    def write(self, path, data):
        self.written[path] = data

    def pb(self, *args, timeout=0, input=None, env=None):
        return self.sh('pb ' + ' '.join(args), timeout, input, env)


class Row(unittest.TestCase):
    def test_registered_on_linux_and_macos_with_the_hosts_it_claims_and_five_sabotage_switches(self):
        test = meta.load('G-39')
        self.assertIn('G-39', meta.IDS)
        self.assertEqual(tuple(test.platforms), (P.LINUX, P.MACOS))
        self.assertEqual(test.needs, ('account:2', 'team', 'devices:5'))
        self.assertEqual(set(test.breaks), {'foreign-team', 'sso-not-enforced', 'store-down', 'directory-map-cleared',
                                            'mac-keep-awake-not-set'})
        # copies run at the same time: only the SSO-team steps take turns (smoke_g39.team_lock), and the billing
        # browsers run on the cell's browser runner
        self.assertFalse(test.operator)
        self.assertLessEqual(test.timeout, 3600)

    def test_every_host_is_claimed_before_any_fixture_is_read(self):
        """With no smoke fixture configured the body stops in setup, after its two accounts and five machines."""
        t = mock.MagicMock()
        t.platform = P.LINUX
        t.setup = lambda what: contextlib.nullcontext()
        t.broken = lambda name: False
        seen = []
        t.account.side_effect = lambda role='owner': seen.append(('account', role)) or mock.MagicMock()
        t.machine.side_effect = lambda account, role='target', **k: seen.append(('machine', role)) or mock.MagicMock()
        t.device.side_effect = lambda role='target', **k: seen.append(('device', role)) or mock.MagicMock()
        with mock.patch('e2e.suites.golden.common.sign_in'), mock.patch('e2e.fixtures.teams.create_with_member'), \
                mock.patch.object(config, 'setting', side_effect=V.SetupError('not configured')):
            with self.assertRaises(V.SetupError):
                g39.run(t)
        self.assertEqual(seen, [('account', 'owner'), ('account', 'member'), ('machine', 'machine'), ('machine', 'peer'),
                                ('machine', 'member-machine'), ('device', 'biz'), ('device', 'biz-peer')])


class Results(unittest.TestCase):
    def test_receipts_and_pass_fail_lines_are_read_from_mixed_output(self):
        out = ('noise\n{"check": "machine-rename", "status": "PASS", "enrollment_preserved": true}\n'
               'PASS the team has another active member\nFAIL pb team role sets auditor: boom\n{not json}\n'
               '{"verdict": "FAIL", "fails": ["x"]}\n')
        done = S.Run(0, out)
        self.assertEqual(done.receipt('machine-rename')['status'], 'PASS')
        self.assertIsNone(done.receipt('nothing'))
        self.assertEqual(done.lines(), [('PASS', 'the team has another active member'), ('FAIL', 'pb team role sets auditor: boom')])
        failed = done.failed()
        self.assertEqual(len(failed), 2)
        self.assertIn('boom', done.detail())

    def test_a_clean_exit_with_a_pass_receipt_passes(self):
        t = Ticket()
        item = S.expect(t, S.Run(0, '{"check": "team-commands", "status": "PASS"}'), 'team_commands.py', check='team-commands')
        self.assertEqual(item['status'], 'PASS')

    def test_each_way_to_fail_fails(self):
        t = Ticket()
        cases = {'a nonzero exit': S.Run(1, '{"check": "c", "status": "PASS"}'),
                 'a FAIL receipt behind exit 0': S.Run(0, '{"check": "c", "status": "FAIL", "detail": "x"}'),
                 'a FAIL line behind exit 0': S.Run(0, 'FAIL a step: why\n{"check": "c", "status": "PASS"}'),
                 'no receipt of the check': S.Run(0, '{"check": "other", "status": "PASS"}'),
                 'a timed out run': S.Run(124, 'timed out after 900s')}
        for name, done in cases.items():
            with self.subTest(name), self.assertRaises(V.CheckFailed):
                S.expect(t, done, 'script', check='c')

    def test_without_a_named_receipt_the_exit_and_the_lines_decide(self):
        t = Ticket()
        S.expect(t, S.Run(0, 'PASS one\nRESULT PASS'), 'team_business.py')
        with self.assertRaises(V.CheckFailed):
            S.expect(t, S.Run(1, 'PASS one\nRESULT FAIL x'), 'team_business.py')


BUSINESS = [('PASS', 'the team has another active member'), ('PASS', 'pb team role sets auditor'),
            ('PASS', 'pb team sso status reads the add-on and SSO state'), ('FAIL', 'pb team scim status reads the directory state: x'),
            ('PASS', 'filter by action finds the 3 role changes'), ('PASS', 'an event has actor email, IP'),
            ('PASS', 'free-text search'), ('PASS', 'cursor paging returns the next older event'),
            ('PASS', 'CSV export has the documented columns and the role changes'), ('PASS', 'both exports are recorded'),
            ('PASS', 'publish the receiver with pb tunnel'), ('PASS', 'send a test event: signed, custom header, NDJSON'),
            ('PASS', 'a refused batch shows the error and pending events'),
            ('PASS', 'it is retried and delivered once the receiver is back'), ('PASS', 'stop the HTTPS stream'),
            ('PASS', 'the S3 test upload is accepted (SigV4 verified by the store)'),
            ('PASS', 'events land as gzip NDJSON at the current prefix/team-<team>/YYYY/MM/DD/<first>-<last>.ndjson.gz'),
            ('PASS', 'stop the S3 stream')]


class Business(unittest.TestCase):
    def test_team_business_lines_fall_into_their_parts_and_a_failure_stays_in_its_part(self):
        parts = g39.group_lines(BUSINESS)
        self.assertEqual(set(parts), {name for name, _ in g39.BUSINESS_GROUPS})
        self.assertEqual(set(g39.GROUP_ASSERT), set(parts))
        self.assertEqual([text for verdict, text in parts['identity'] if verdict == 'FAIL'],
                         ['pb team scim status reads the directory state: x'])
        self.assertEqual(len(parts['roles']), 2)
        self.assertEqual(len(parts['search']), 4)
        self.assertEqual(len(parts['export']), 2)
        self.assertEqual(len(parts['https']), 5)
        self.assertEqual(len(parts['s3']), 3)
        self.assertEqual(sum(len(found) for found in parts.values()), len(BUSINESS))

    def test_the_identity_parts_run_on_the_sso_team_through_the_owners_profile(self):
        arguments = g39.identity_arguments('sso-team', 'https://api.example.test', '/w/sso-admin/pb', 'ssh b', 'user_m')
        self.assertEqual(arguments[arguments.index('--team') + 1], 'sso-team')
        self.assertEqual(arguments[arguments.index('--parts') + 1], 'identity')
        self.assertEqual(arguments[arguments.index('--pb') + 1], '/w/sso-admin/pb')
        self.assertEqual(arguments[arguments.index('--member') + 1], 'user_m')
        self.assertIn('--identity-commands', arguments)

    def test_the_command_line_wires_both_machines_the_store_and_the_identity_commands(self):
        arguments = g39.business_arguments('smoke-team', 'https://api.example.test', '/usr/local/bin/pb',
                                           SimpleNamespace(name='biz-1'), SimpleNamespace(name='peer-1'),
                                           'ssh a env X=1', 'ssh b env X=1', 'ssh a sudo -n docker exec -i vgw')
        self.assertEqual(arguments[arguments.index('--team') + 1], 'smoke-team')
        self.assertEqual(arguments[arguments.index('--alias') + 1], 'biz-1')
        self.assertEqual(arguments[arguments.index('--peer-alias') + 1], 'peer-1')
        self.assertEqual(arguments[arguments.index('--peer-cmd') + 1], 'ssh b env X=1')
        self.assertEqual(arguments[arguments.index('--s3-origin') + 1], '127.0.0.1:7070')
        self.assertEqual(arguments[arguments.index('--s3-list-cmd') + 1], 'ssh a sudo -n docker exec -i vgw')
        self.assertEqual(arguments[arguments.index('--parts') + 1], 'business')  # the identity parts run on the SSO team
        self.assertNotIn('--identity-commands', arguments)

    def test_the_ssh_prefix_keeps_the_hosts_own_options_and_adds_the_environment(self):
        device = Shell()
        self.assertEqual(S.ssh_prefix(device), 'ssh -o BatchMode=yes box.example.test')
        self.assertEqual(S.ssh_prefix(device, 'XDG_RUNTIME_DIR=/run/user/1001'),
                         'ssh -o BatchMode=yes box.example.test env XDG_RUNTIME_DIR=/run/user/1001')
        self.assertEqual(shlex.split(S.ssh_prefix(device, 'A=b c'))[-1], 'A=b c')

    def test_the_store_runs_on_the_hosts_loopback_with_keys_from_a_file_that_is_removed(self):
        command = S.s3_run_command('vgw1', 'img:1', '/work/vgw1.env')
        for part in ('--network host', '--env-file /work/vgw1.env', '127.0.0.1:7070', 'posix --nometa /tmp/vgw', 'sudo -n docker'):
            self.assertIn(part, command)
        self.assertIn('rm -f /work/vgw1.env', command)

    def test_starting_the_store_never_puts_a_key_in_a_command_and_registers_both_first(self):
        with tempfile.TemporaryDirectory() as home:
            Path(home, '.f19-s3ak').write_text('AKEY123\n')
            Path(home, '.f19-s3sk').write_text('SKEY456\n')
            t, device = Ticket(), Shell()
            with mock.patch.object(Path, 'home', return_value=Path(home)), \
                    mock.patch.object(config, 'setting', side_effect=lambda env, smoke=None, default=None: default):
                prefix = S.start_s3(t, device, 'vgw1')
        self.assertEqual(t.secrets[:2], ['AKEY123', 'SKEY456'])
        for call in device.calls:
            self.assertNotIn('AKEY123', call['script'])
            self.assertNotIn('SKEY456', call['script'])
        self.assertTrue(any('ROOT_ACCESS_KEY_ID=AKEY123' in str(call['input']) for call in device.calls))
        self.assertEqual(sum('.f19-s3' in call['script'] for call in device.calls), 2)
        self.assertEqual(prefix, 'ssh -o BatchMode=yes box.example.test sudo -n docker exec -i vgw1')
        self.assertEqual(len(t.cleanups), 1)


class Wiring(unittest.TestCase):
    def test_a_script_runs_in_the_staged_directory_as_the_device_under_test_with_sigint_first(self):
        t, device = Ticket(), Shell()
        device.smoke_tools = '/work/w/pbts'
        S.run(t, device, 'machine_lifecycle.py', 'revoke', '--machine-id', 'machine_x', limit=600, input='\n')
        call = device.calls[0]
        self.assertTrue(call['script'].startswith('cd /work/w/pbts && PB_SMOKE_ALLOW_REAL_HOME=1 timeout -s INT -k 60 600 '
                                                  'python3 machine_lifecycle.py revoke --machine-id machine_x'))
        self.assertGreater(call['timeout'], 600)
        self.assertEqual(call['input'], '\n')

    def test_staging_packs_the_smoke_scripts_once_and_cleans_up(self):
        t, device = Ticket(), Shell()
        packed = SimpleNamespace(returncode=0, stdout=b'tar-bytes')
        # a cold bundle cache: the shared on-disk cache may already hold this pack from an earlier test or run
        with tempfile.TemporaryDirectory() as cache, mock.patch.object(bundlecache, 'CACHE', Path(cache)), \
                mock.patch.object(bundlecache, '_memory', {}), \
                mock.patch.object(S.subprocess, 'run', return_value=packed) as packer:
            first = S.stage(t, device)
            second = S.stage(t, device)
            self.assertEqual(packer.call_count, 1)
        self.assertEqual(first, second)
        self.assertEqual(first, '/work/w/pbts')
        self.assertEqual(device.calls[0]['input'], b'tar-bytes')
        self.assertIn('umask 077', device.calls[0]['script'])
        self.assertEqual(len(t.cleanups), 1)
        with tempfile.TemporaryDirectory() as cache, mock.patch.object(bundlecache, 'CACHE', Path(cache)), \
                mock.patch.object(bundlecache, '_memory', {}), \
                mock.patch.object(S.subprocess, 'run', return_value=SimpleNamespace(returncode=1, stdout=b'', stderr=b'boom')):
            with self.assertRaises(V.SetupError):
                S.stage(t, Shell())

    def test_the_fixture_settings_are_the_smokes_own_names(self):
        asked = {}

        def setting(env, smoke=None, default=None):
            asked[env] = smoke
            return '~/x'
        with mock.patch.object(config, 'setting', side_effect=setting):
            S.smoke_team(), S.operator_state(), S.member_state(), S.s3_image(), S.sso_team()
        self.assertEqual(asked, {'E2E_SMOKE_TEAM': 'PAPERBOAT_SMOKE_TEAM', 'E2E_SMOKE_OPERATOR_STATE': 'SMOKE_OPERATOR_STATE',
                                 'E2E_SSO_TEAM': 'SMOKE_SSO_TEAM',
                                 'E2E_SMOKE_MEMBER_STATE': 'SMOKE_MEMBER_STATE',
                                 'E2E_S3_IMAGE': 'SMOKE_F19_S3_IMAGE'})

    def test_the_s3_keys_are_read_by_path_from_the_controllers_home(self):
        names = [path.name for path in S.s3_keys()]
        self.assertEqual(names, ['.f19-s3ak', '.f19-s3sk'])

    def test_without_the_stripe_sandbox_settings_the_row_is_setup_fail_and_names_both(self):
        with mock.patch.object(config, 'setting', side_effect=V.SetupError('not configured')):
            with self.assertRaises(V.SetupError) as error:
                S.require_stripe_sandbox()
        self.assertIn('SMOKE_STRIPE_SANDBOX_HOST', str(error.exception))
        self.assertIn('SMOKE_STRIPE_SANDBOX_KEY_FILE', str(error.exception))

    def test_with_them_billing_gets_them_as_the_smoke_names_and_the_key_stays_a_path(self):
        values = {'SMOKE_STRIPE_SANDBOX_HOST': 'root@sandbox.example.test', 'SMOKE_STRIPE_SANDBOX_KEY_FILE': '/keys/stripe'}
        fixture = {name: 'x' for name in S.FIXTURE_SETTINGS}
        with mock.patch.object(config, 'setting', side_effect=lambda env, smoke=None, default=None: {**values, **fixture}[smoke]):
            S.require_stripe_sandbox()
            self.assertEqual(S.stripe_env(), values)

    def test_the_registration_is_read_from_the_platforms_runtime_root(self):
        seen = []

        def device(platform, is_windows):
            fake = SimpleNamespace(platform=platform, is_windows=is_windows)
            fake.sh = lambda script, timeout=60: seen.append(script) or SimpleNamespace(
                ok=lambda: SimpleNamespace(stdout='{"machine_id": "m1"}'))
            return fake

        self.assertEqual({'machine_id': 'm1'}, S.registration(device(P.LINUX, False)))
        self.assertEqual({'machine_id': 'm1'}, S.registration(device(P.MACOS, False)))
        self.assertEqual({'machine_id': 'm1'}, S.registration(device(P.WINDOWS, True)))
        self.assertIn('/var/lib/paperboat/user/runtime/machine-registration.json', seen[0])
        self.assertIn('/Library/Application Support/Paperboat/user/runtime/machine-registration.json', seen[1])
        self.assertIn(r'$env:ProgramData\Paperboat\user\runtime\machine-registration.json', seen[2])
        self.assertNotIn('.local/state/paperboat', ' '.join(seen))

    def test_a_reset_peer_that_never_paired_is_revoked_by_the_record_it_had(self):
        device, t = mock.Mock(), mock.Mock()
        device.sh.return_value.ok.side_effect = RuntimeError('no such file')
        self.assertEqual({'machine_id': 'old'}, S.latest_registration(t, device, [{'machine_id': 'old'}]))
        with self.assertRaises(RuntimeError):
            S.latest_registration(t, device, [])

    def test_a_missing_fixture_setting_is_setup_fail_naming_it_not_a_keyerror(self):
        values = {'SMOKE_STRIPE_SANDBOX_HOST': 'h', 'SMOKE_STRIPE_SANDBOX_KEY_FILE': 'k', 'SMOKE_CONSOLE_ORIGIN': 'o',
                  'SMOKE_PW_CHROMIUM': 'c', 'SMOKE_FIXTURE_HOST': ''}
        with mock.patch.object(config, 'setting', side_effect=lambda env, smoke=None, default=None: values.get(smoke, default)):
            with self.assertRaises(V.SetupError) as error:
                S.require_stripe_sandbox()
        self.assertIn('SMOKE_FIXTURE_HOST', str(error.exception))
        self.assertIn('SMOKE_FIXTURE_PB', str(error.exception))
        self.assertNotIn('SMOKE_CONSOLE_ORIGIN', str(error.exception))

    def test_missing_s3_key_files_are_setup_fail_naming_the_files(self):
        with tempfile.TemporaryDirectory() as directory:
            present = Path(directory) / '.f19-s3ak'
            present.write_text('SECRETVALUE')
            with mock.patch.object(S, 's3_keys', return_value=(present, Path(directory) / '.f19-s3sk')):
                with self.assertRaises(V.SetupError) as error:
                    S.require_s3_keys()
        self.assertIn('.f19-s3sk', str(error.exception))
        self.assertNotIn('SECRETVALUE', str(error.exception))
        self.assertNotIn('.f19-s3ak', str(error.exception))

    def test_a_fixture_session_is_copied_privately_to_the_browser_runner_only(self):
        t = Ticket()
        runner = mock.MagicMock(root='/run/r')
        with tempfile.TemporaryDirectory() as directory:
            source = Path(directory, 'state.json')
            source.write_text('{"cookies": []}')
            with mock.patch('e2e.fixtures.browser.host_for', return_value=runner):
                account = S.fixture_account(t, 'operator', source)
            self.assertEqual(account.state_path, '/run/r/accounts/fixture-operator.json')
            script, = [call.args[0] for call in runner.must.call_args_list]
            self.assertTrue(script.startswith('umask 077; cat > '))
            self.assertEqual(runner.must.call_args.kwargs['input'], b'{"cookies": []}')
            with mock.patch('e2e.fixtures.browser.host_for', return_value=runner):
                with self.assertRaises(V.SetupError) as error:
                    S.fixture_account(t, 'sso-user', Path(directory, 'missing.json'))
            self.assertIn('sso-user', str(error.exception))

    def test_a_background_script_keeps_its_result_or_its_problem_for_whoever_reads_it(self):
        gate = threading.Event()
        work = S.Background(lambda: gate.wait(5) and 'done')
        gate.set()
        self.assertEqual(work.result(), 'done')

        def broken():
            raise V.SetupError('nope')
        with self.assertRaises(V.SetupError):
            S.Background(broken).result()

    def test_the_controller_runs_the_script_unchanged_with_the_extra_environment(self):
        t = Ticket()
        done = SimpleNamespace(returncode=1, stdout='{"check": "billing-topup", "status": "FAIL"}\n', stderr='')
        with mock.patch.object(S.subprocess, 'run', return_value=done) as called:
            result = S.controller(t, 'fixture_checks.py', 'billing-topup', env={'SMOKE_X': 'y'})
        argv = called.call_args.args[0]
        self.assertEqual([Path(argv[1]).name, argv[2]], ['fixture_checks.py', 'billing-topup'])
        self.assertEqual(called.call_args.kwargs['env']['SMOKE_X'], 'y')
        self.assertEqual(called.call_args.kwargs['cwd'], config.DEVICE_SMOKE)
        self.assertEqual(result.receipt('billing-topup')['status'], 'FAIL')

    def test_every_billing_check_exists_in_billing_checks_py(self):
        text = (config.DEVICE_SMOKE / 'billing_checks.py').read_text()
        names = {name for chain in g39.BILLING for name in chain}
        self.assertEqual(len(names), 6)
        for name in names:
            self.assertIn(f"'{name}':", text)

    def test_every_wrapped_script_is_in_the_smoke_directory_and_the_staged_set(self):
        for script in ('machine_lifecycle.py', 'reset_lifecycle.py', 'team_commands.py', 'team_lifecycle.py', 'team_business.py',
                       'teammate_login.py', 'fixture_checks.py'):
            self.assertTrue((config.DEVICE_SMOKE / script).is_file(), script)
            self.assertFalse(script.startswith('test_'))


class Calls:
    """A device whose pb() and sh() answer from a script of (code, stdout, stderr) per command prefix."""

    def __init__(self, rules):
        self.rules, self.seen = rules, []
        self.label, self.workdir = 'peer', '/work/p'

    def answer(self, text):
        self.seen.append(text)
        for needle, reply in self.rules:
            if needle in text:
                code, out, err = reply(text) if callable(reply) else reply
                return SimpleNamespace(code=code, stdout=out, stderr=err, ok=lambda: None)
        return SimpleNamespace(code=0, stdout='{}', stderr='', ok=lambda: None)

    def pb(self, *args, timeout=0, input=None, env=None):
        return self.answer('pb ' + ' '.join(args))

    def sh(self, script, timeout=0, input=None, env=None):
        return self.answer(script)

    def write(self, path, data):
        pass


class Sso(unittest.TestCase):
    def sequence(self, enforced_works=False):
        state = {'required': False, 'exempt': False}

        def team_get(text):
            if state['required'] and not state['exempt']:
                return 1, '', '{"error": {"code": "team_sso_required"}}'
            return 0, '{}', ''

        def enforce(text):
            if '--confirm' in text:
                state['required'] = True and not enforced_works
                return 0, '', ''
            if ' on' in text:
                return 2, 'review: rerun with --confirm CODE9\n', ''
            state['required'] = False
            return 0, '', ''

        def exempt(text):
            state['exempt'] = '--remove' not in text
            return 0, '', ''
        return state, [('team get', team_get), ('sso enforce', enforce), ('sso exempt', exempt),
                       ('auth status', (0, json.dumps({'signed_in': True, 'account': {'id': 'account_m'}}), '')),
                       ('config show', (0, json.dumps({'server_url': 'https://api.example.test'}), ''))]

    def run_flow(self, skip_enforce=False, enforced_works=False):
        t, device = Ticket(), Calls([])
        state, device.rules = self.sequence(enforced_works)
        logged = mock.MagicMock(return_value=SimpleNamespace(code=0))
        with mock.patch.object(identity, 'login_as', logged), \
                mock.patch.object(identity.common, 'pb_json', side_effect=lambda t, d, *a, **k: (
                    {'server_url': 'https://api.example.test'} if a[0] == 'config' else json.loads(d.pb(*a).stdout))):
            identity.require_sso(t, device, 'member-account', 'tok', 'smoke-team', skip_enforce=skip_enforce)
        return t, device, state, logged

    def test_the_full_sequence_passes_against_a_team_that_behaves(self):
        t, device, state, logged = self.run_flow()
        self.assertEqual(logged.call_count, 1)
        self.assertEqual(state, {'required': False, 'exempt': False})
        self.assertEqual(len(t.cleanups), 2)  # the isolated profile and the restore
        self.assertTrue(any('--confirm CODE9' in text or 'CODE9' in text for text in device.seen))

    def test_a_team_that_never_refuses_the_member_fails_the_step(self):
        # sabotage in the product: Require SSO turns on, but the member is not refused (modelled by exempt always true)
        t, device = Ticket(), Calls([])
        state, device.rules = self.sequence()
        state['exempt'] = True
        device.rules.insert(0, ('sso exempt', (0, '', '')))
        with mock.patch.object(identity, 'login_as', return_value=SimpleNamespace(code=0)), \
                mock.patch.object(identity.common, 'pb_json', return_value={'account': {'id': 'account_m'},
                                                                           'server_url': 'https://api.example.test'}):
            with self.assertRaises(V.CheckFailed):
                identity.require_sso(t, device, 'm', 'tok', 'smoke-team')

    def test_the_sabotage_switch_leaves_require_sso_off_and_the_expected_refusal_fails_the_step(self):
        t, device = Ticket(), Calls([])
        state, device.rules = self.sequence()
        with mock.patch.object(identity, 'login_as', return_value=SimpleNamespace(code=0)), \
                mock.patch.object(identity.common, 'pb_json', side_effect=lambda t, d, *a, **k: (
                    {'server_url': 'https://api.example.test'} if a[0] == 'config' else json.loads(d.pb(*a).stdout))):
            with self.assertRaises(V.CheckFailed):
                identity.require_sso(t, device, 'member-account', 'tok', 'smoke-team', skip_enforce=True)
        self.assertFalse(any('--confirm' in text for text in device.seen))
        self.assertFalse(state['required'])

    def test_a_refusal_is_exit_1_with_the_team_code_and_nothing_else(self):
        self.assertTrue(identity.refused(SimpleNamespace(code=1, stdout='', stderr='{"error": {"code": "team_sso_required"}}')))
        self.assertFalse(identity.refused(SimpleNamespace(code=1, stdout='', stderr='unreachable')))
        self.assertFalse(identity.refused(SimpleNamespace(code=0, stdout='team_sso_required', stderr='')))

    def test_the_owner_profile_is_isolated_in_its_own_xdg_and_home_directories(self):
        profile = identity.Profile(Ticket(), Calls([]), 'sso-owner')
        for name in ('HOME', 'XDG_CONFIG_HOME', 'XDG_DATA_HOME', 'XDG_STATE_HOME', 'XDG_CACHE_HOME'):
            self.assertIn(f'{name}=/work/p/sso-owner/', profile.environment)
        self.assertEqual(profile.pb, '/usr/local/bin/pb')
        self.assertEqual(profile.config, '/work/p/sso-owner/config.json')


class DirectoryGroupAudit(unittest.TestCase):
    """The group-role map audit: a fake team whose PUT writes an event only when the mapping changes, as the server does."""

    def run_audit(self, owner_status=400, writes_unchanged=False):
        roles, log, puts = {'g1': ''}, [], []

        def put(token, team, group_roles):
            puts.append(group_roles)
            (group, role), = group_roles.items()
            if role == 'owner':
                return owner_status
            if roles[group] != role or writes_unchanged:
                log.append({'id': f'e{len(log)}', 'details': {'group_id': group, 'role': role}})
            roles[group] = role
            return 200

        def admin_json(*args, **kwargs):
            if args[1] == 'scim':
                return {'directory': {'groups': [{'id': 'g1', 'name': 'eng', 'role': roles['g1']}]}}
            return {'items': list(log)}
        admin = SimpleNamespace(json=admin_json)
        identity.directory_group_audit(Ticket(), admin, 'tok', 'sso-team', put=put)
        return roles, log, puts

    def test_a_change_writes_one_event_a_repeat_none_and_owner_is_refused_then_the_group_is_restored(self):
        roles, log, puts = self.run_audit()
        self.assertEqual(log, [{'id': 'e0', 'details': {'group_id': 'g1', 'role': 'auditor'}},
                               {'id': 'e1', 'details': {'group_id': 'g1', 'role': ''}}])  # the second is the restore
        self.assertEqual(puts, [{'g1': 'auditor'}, {'g1': 'auditor'}, {'g1': 'owner'}, {'g1': ''}])
        self.assertEqual(roles, {'g1': ''})

    def test_an_event_for_an_unchanged_mapping_or_an_accepted_owner_fails_the_step(self):
        with self.assertRaises(V.CheckFailed):
            self.run_audit(writes_unchanged=True)
        with self.assertRaises(V.CheckFailed):
            self.run_audit(owner_status=200)


class DirectoryProvisioning(unittest.TestCase):
    """F19-05/06 against a fake directory team: the reconcile the server runs is modelled by `sync` (desired():
    an active user of a mapped group gets its mapped role, otherwise member, or nothing when only mapped groups
    provision; a suspended user loses the held invitation), and scim_idp.py by a runner over the same fake."""

    class Admin:
        def __init__(self, mapped_only=False):
            self.roles, self.held, self.events = {'eng': 'auditor', 'finance': ''}, {}, []
            self.mapped_only, self.n = mapped_only, 0
            self.email, self.group, self.active, self.exists = 'g39scim-abc-12@example.test', None, True, False

        def sync(self):
            if not self.exists:
                return
            mapped = self.roles.get(self.group or '')
            if not self.active or (self.group is None and self.mapped_only) or (self.mapped_only and not mapped):
                self.held.pop(self.email, None)
                return
            role = mapped or 'member'
            if self.held.get(self.email) is None:
                self.n += 1
                self.events.append({'id': f'e{self.n}', 'details': {'role': role}})
            self.held[self.email] = role

        def json(self, *args, timeout=120):
            a = list(args)
            if a[:3] == ['team', 'scim', 'status']:
                return {'directory': {'mapped_only': self.mapped_only, 'groups': [
                    {'id': f'g-{n}', 'name': n, 'role': self.roles[n]} for n in ('eng', 'finance')]}}
            if a[:3] == ['team', 'scim', 'map']:
                self.roles[a[4]] = '' if a[5] == 'none' else a[5]
                self.sync()
                return {}
            if a[:3] == ['team', 'sso', 'status']:
                return {'sso': {'domains': [{'domain': 'example.test', 'state': 'verified'}]}}
            if a[:2] == ['team', 'invitations']:
                self.sync()
                return [{'email': e, 'role': r} for e, r in self.held.items()]
            if a[:2] == ['team', 'activity']:
                return {'items': list(self.events)}
            if a[:2] == ['team', 'get']:
                return {'owner_account': 'owner1', 'members': [{'account_id': 'owner1', 'active': True}]}
            raise AssertionError(a)

    def runner(self, admin):
        def run(*args):
            if args[0] == 'user-add':
                admin.exists, admin.group, admin.active = True, args[2], True
                admin.sync()
                return 0, f'user-add {args[1]} {args[2]} 200'
            if args[0] == 'group-remove':
                admin.group = None
                admin.sync()
                return 0, f'group-remove {args[1]} {args[2]} 200'
            if args[0] == 'suspend':
                admin.active = False
                admin.sync()
                return 0, f'suspend {args[1]} 200'
            if args[0] == 'delete':
                admin.exists = False
                admin.held.pop(admin.email, None)
                return 0, f'delete {args[1]} 204'
            raise AssertionError(args)
        return run

    def test_billing_by_group_role_then_group_leave_and_suspend(self):
        for mapped_only in (False, True):
            with self.subTest(mapped_only=mapped_only):
                t, admin = Ticket(), self.Admin(mapped_only)
                identity.directory_provisioning(t, admin, 'sso-team', scim=self.runner(admin), bound=1)
                self.assertEqual(len(t.cleanups), 2)  # delete the user, restore the map (run LIFO, as the harness does)
                for _what, action in reversed(t.cleanups):
                    action()
                self.assertEqual(admin.roles, {'eng': 'auditor', 'finance': ''})  # as found
                self.assertEqual(admin.held, {})
                self.assertFalse(admin.exists)

    def test_the_sabotage_clear_map_never_gets_billing_and_restores_the_maps(self):
        t, admin = Ticket(), self.Admin()
        with self.assertRaises(V.CheckFailed):
            identity.directory_provisioning(t, admin, 'sso-team', clear_map=True, scim=self.runner(admin), bound=1)
        for _what, action in reversed(t.cleanups):  # the harness runs cleanups even on a failed step
            action()
        self.assertEqual(admin.roles, {'eng': 'auditor', 'finance': ''})
        self.assertFalse(admin.exists)

    def test_a_missing_scim_fixture_is_setup_fail_naming_the_paths_only(self):
        with mock.patch.dict(os.environ, {'PB_SCIM_DIR': '/nonexistent-g39-scim'}):
            with self.assertRaises(V.SetupError) as error:
                identity._scim(Ticket(), 'example.test', 'users')
        self.assertIn('/nonexistent-g39-scim/endpoint', str(error.exception))
        self.assertIn('/nonexistent-g39-scim/token', str(error.exception))


class TwoAccounts(unittest.TestCase):
    def test_the_table_of_team_two_account_py_is_read_row_by_row(self):
        out = ('PASS  F12-04 share, grant, revoke, unshare (member view exact)  3.2s  \n'
               'FAIL  F12-05 attach tunnel, explicit grant, revoke, detach  1.0s  member sees x\nnoise\n')
        self.assertEqual(H.results(out), [('PASS', 'F12-04 share, grant, revoke, unshare (member view exact)', ''),
                                          ('FAIL', 'F12-05 attach tunnel, explicit grant, revoke, detach', 'member sees x')])

    def test_the_command_line_names_the_owner_host_both_machines_and_skips_the_database_section(self):
        owner = SimpleNamespace(host=SimpleNamespace(alias='box.example.test'))
        arguments = H.two_account_arguments('team-x', owner, 'machine_o', 'ssh m env X=1', 'machine_m', '/usr/local/bin/pb')
        pairs = dict(zip(arguments[::2], arguments[1::2]))
        self.assertEqual(pairs, {'--team': 'team-x', '--owner-ssh': 'box.example.test', '--machine': 'machine_o',
                                 '--member-cmd': 'ssh m env X=1', '--member-machine': 'machine_m',
                                 '--member-pb': '/usr/local/bin/pb', '--skip': 'suspension'})

    def test_the_member_machine_is_reached_by_plain_ssh(self):
        self.assertEqual(H.member_prefix(Shell()), 'ssh -o BatchMode=yes box.example.test')

    def test_the_shell_script_runs_under_bash_on_the_controller(self):
        with mock.patch.object(S.subprocess, 'run', return_value=SimpleNamespace(returncode=0, stdout='', stderr='')) as called:
            S.controller(Ticket(), 'boxpool.sh', 'reap')
        self.assertEqual(called.call_args.args[0][0], 'bash')
        self.assertTrue((config.DEVICE_SMOKE / 'boxpool.sh').is_file())
        self.assertTrue((config.DEVICE_SMOKE / 'team_two_account.py').is_file())


class MacFake:
    """A paired Mac: pb availability flips the pmset state the product's applier would set, nothing else responds."""

    platform = P.MACOS

    def __init__(self, t):
        self.t, self.mode, self.version, self.awake = t, 'allow_sleep', 1, False
        self.machine_id, self.modes, self.cleanups_at_set = 'machine_mac', [], []

    def pb(self, *args, timeout=0, input=None, env=None):
        if 'availability' in args:
            self.modes.append(args[args.index('--mode') + 1])
            self.cleanups_at_set.append(len(self.t.cleanups))
            self.mode = args[args.index('--mode') + 1].replace('-', '_')
            self.version += 1
            self.awake = self.mode == 'keep_awake'
            body = json.dumps({'availability': {'desired_mode': self.mode, 'desired_version': self.version}})
        elif 'list' in args:
            body = json.dumps({'machines': [{'id': self.machine_id, 'availability': {
                'desired_mode': self.mode, 'desired_version': self.version, 'observed_mode': self.mode,
                'observed_version': self.version, 'status': 'applied'}}]})
        else:
            body = '{}'
        return SimpleNamespace(code=0, stdout=body, stderr='')

    def sh(self, script, timeout=0, input=None, env=None):
        if 'pmset -g custom' in script:
            out = f"Battery Power:\n\t\t\t\tdisablesleep {int(self.awake)}\nAC Power:\n\t\t\t\tdisablesleep {int(self.awake)}\n"
        elif 'pmset -g' in script:
            out = f"System-wide power settings:\nCurrently in use:\n SleepDisabled {int(self.awake)}\n standby 0\n"
        else:
            out = ''
        return SimpleNamespace(code=0, stdout=out, stderr='', ok=lambda: SimpleNamespace(stdout=out))


class MacKeepAwake(unittest.TestCase):
    def test_pmset_custom_is_read_section_by_section_and_a_hidden_key_is_none(self):
        text = ('Battery Power:\n\t\t\t\tdisablesleep 1\n\t\t\t\tpowernap 1\nAC Power:\n\t\t\t\tdisablesleep 1\n'
                'UPS Power:\n\t\t\t\tpowernap 0\n')
        self.assertEqual(g39.pmset_custom(text), {'Battery Power': 1, 'AC Power': 1, 'UPS Power': None})
        hidden = 'Battery Power:\n powernap 1\nAC Power:\n powernap 1\n'  # macOS 26: no disablesleep anywhere
        self.assertEqual(g39.pmset_custom(hidden), {'Battery Power': None, 'AC Power': None})
        with self.assertRaises(ValueError):
            g39.pmset_custom('AC Power:\n disablesleep 2\n')

    def test_pmset_live_is_the_sleep_disabled_line_and_nothing_else(self):
        self.assertEqual(g39.pmset_live('Currently in use:\n SleepDisabled 1\n standby 0\n'), 1)
        self.assertIsNone(g39.pmset_live('Currently in use:\n standby 0\n'))
        with self.assertRaises(ValueError):
            g39.pmset_live(' SleepDisabled x\n')

    def test_keep_awake_agrees_only_when_the_live_value_and_ever_reported_source_say_so(self):
        self.assertTrue(g39.pmset_keep_awake_agrees(1, {'AC Power': 1, 'Battery Power': None}))
        self.assertFalse(g39.pmset_keep_awake_agrees(1, {'AC Power': 0}))
        self.assertFalse(g39.pmset_keep_awake_agrees(0, {'AC Power': 1}))
        self.assertFalse(g39.pmset_keep_awake_agrees(None, {'AC Power': 1}))
        self.assertFalse(g39.pmset_keep_awake_agrees(1, {}))

    def run_mac_leg(self, broken=None):
        t = Ticket()
        t.platform = P.MACOS
        t.broken_switches = broken or {}
        fake = MacFake(t)
        spares = []
        t.account = lambda role='owner': SimpleNamespace(role=role)
        t.device = lambda role='target', **k: spares.append((role, k.get('platform')))
        t.machine = lambda account, role='target', **k: fake
        with mock.patch.object(g39.common, 'sign_in', lambda *a: None):
            g39.mac_keep_awake(t)
        return t, fake, spares

    def test_the_mac_leg_sets_keep_awake_then_restores_pmset_with_the_cleanup_registered_first(self):
        t, fake, spares = self.run_mac_leg()
        self.assertEqual(spares, [(name, P.LINUX) for name in ('spare1', 'spare2', 'spare3', 'spare4')])
        self.assertEqual(fake.modes, ['keep-awake', 'allow-sleep'])
        self.assertEqual(fake.cleanups_at_set[0], 1)  # the restore was registered before the first change
        self.assertEqual((fake.mode, fake.awake), ('allow_sleep', False))
        self.assertEqual(len(t.cleanups), 1)
        t.cleanups[0][1]()  # the cleanup restores what it found, already there: it sets nothing again
        self.assertEqual(fake.modes, ['keep-awake', 'allow-sleep'])

    def test_the_sabotage_never_sets_keep_awake_and_the_pmset_wait_fails(self):
        t = Ticket()
        t.platform = P.MACOS
        t.broken_switches = {'mac-keep-awake-not-set': True}
        fake = MacFake(t)
        t.account = lambda role='owner': SimpleNamespace(role=role)
        t.device = lambda role='target', **k: None
        t.machine = lambda account, role='target', **k: fake
        with mock.patch.object(g39.common, 'sign_in', lambda *a: None), \
                mock.patch.object(g39, 'MAC_PMSET_BOUND', 0.2):
            with self.assertRaises(V.CheckFailed):
                g39.mac_keep_awake(t)
        self.assertEqual(fake.modes, ['allow-sleep'])
        self.assertEqual(len(t.cleanups), 1)


if __name__ == '__main__':
    unittest.main()


class SharedTeam(unittest.TestCase):
    """The SSO team is the one fixture copies share: its steps take turns under one controller lock."""

    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        patcher = mock.patch.object(S, 'LOCKS', Path(directory.name))
        patcher.start()
        self.addCleanup(patcher.stop)

    def test_two_copies_take_turns_and_a_third_team_does_not_wait(self):
        t = mock.MagicMock()
        inside, overlap, entered = [], [], threading.Event()

        def copy(team, hold):
            with S.team_lock(t, team):
                inside.append(team)
                if len([name for name in inside if name == team]) > 1:
                    overlap.append(team)
                entered.set()
                hold.wait(5)
                inside.remove(team)
        hold, other_hold = threading.Event(), threading.Event()
        first = threading.Thread(target=copy, args=('sso-a', hold))
        first.start()
        entered.wait(5)
        second = threading.Thread(target=copy, args=('sso-a', other_hold))
        second.start()
        third_done = threading.Event()
        threading.Thread(target=lambda: (S.team_lock(t, 'sso-b').__enter__(), third_done.set())).start()
        self.assertTrue(third_done.wait(5), 'another team waited for this one')
        self.assertEqual(inside.count('sso-a'), 1)  # the second copy waits
        hold.set()
        other_hold.set()
        first.join(5)
        second.join(5)
        self.assertEqual(overlap, [])

    def test_jit_is_switched_on_through_the_api_with_the_owners_token(self):
        seen = {}

        class Response:
            def __init__(self, body):
                self.body = body

            def __enter__(self):
                return self

            def __exit__(self, *a):
                return False

            def read(self):
                return self.body

        def opener(request, timeout):
            seen.update(url=request.full_url, method=request.get_method(), body=json.loads(request.data),
                        auth=request.get_header('Authorization'))
            return Response(json.dumps({'data': {'sso': {'jit': True}}}).encode())
        with mock.patch.object(config, 'api_url', return_value='https://api.example.test'):
            self.assertTrue(S.set_jit(mock.MagicMock(), 'tok', 'sso-team', opener=opener))
        self.assertEqual(seen, {'url': 'https://api.example.test/v1/teams/sso-team/identity/sso', 'method': 'PUT',
                                'body': {'jit': True}, 'auth': 'Bearer tok'})



class JoinTeam(unittest.TestCase):
    def test_the_second_account_joins_by_invitation_and_a_cleanup_takes_it_out_again(self):
        t = Ticket()
        admin = mock.MagicMock()
        state = {'generation': 7, 'members': [{'account_id': 'user_m', 'active': True}]}
        admin.json.side_effect = lambda *a, **k: {'invitation_id': 'inv_1'} if a[1] == 'invite' else state
        invited = []
        admin.json.side_effect = lambda *a, **k: (invited.append(a) or {'invitation_id': 'inv_1'}) if a[1] == 'invite' else state
        member = SimpleNamespace(email='m@example.test', account_id='user_m', role='member')
        device = mock.MagicMock(label='member-machine')
        device.pb.return_value = SimpleNamespace(code=0, stderr='')
        leave = identity.join_team(t, admin, 'sso-team', member, device)
        device.pb.assert_called_once_with('team', 'accept', 'inv_1', timeout=90)
        self.assertEqual(invited, [('team', 'invite', 'sso-team', 'm@example.test', '--generation', '7')])  # pb refuses it without
        self.assertEqual(len(t.cleanups), 1)
        leave()
        admin.run.assert_called_with('team', 'remove', 'sso-team', 'user_m', '--generation', '7', '--json', timeout=90)
        state['members'] = []  # never joined: the invitation is cancelled instead
        leave()
        admin.run.assert_called_with('team', 'cancel-invite', 'sso-team', 'inv_1', '--generation', '7', timeout=90)
        t2 = Ticket()
        identity.join_team(t2, admin, 'sso-team', member, device, cleanup=False)
        self.assertEqual(t2.cleanups, [])  # the caller restores the team under its lock

    def test_a_failed_accept_fails_the_step_after_the_cleanup_is_registered(self):
        t = Ticket()
        admin = mock.MagicMock()
        admin.json.return_value = {'invitation_id': 'inv_1'}
        device = mock.MagicMock(label='m')
        device.pb.return_value = SimpleNamespace(code=1, stderr='seat limit')
        with self.assertRaisesRegex(V.CheckFailed, 'seat limit'):
            identity.join_team(t, admin, 'sso-team', SimpleNamespace(email='e', account_id='a', role='member'), device)
        self.assertEqual(len(t.cleanups), 1)


class Restore(unittest.TestCase):
    def test_the_sso_team_is_put_back_under_its_lock_and_jit_as_found(self):
        events = []

        @contextlib.contextmanager
        def lock(t, team):
            events.append(('lock', team))
            yield
            events.append(('unlock', team))
        admin = mock.MagicMock()
        admin.run.side_effect = lambda *a, **k: events.append(a[:4])
        restore = g39.SsoTeamRestore(mock.MagicMock(), 'sso-team')
        restore()  # nothing set up yet: nothing to put back, no lock taken
        self.assertEqual(events, [])
        restore.admin, restore.member_id, restore.jit, restore.token = admin, 'user_m', False, 'tok'
        restore.leave = lambda: events.append('leave')
        with mock.patch.object(S, 'team_lock', lock), \
                mock.patch.object(S, 'set_jit', side_effect=lambda t, token, team, on: events.append(('jit', on))):
            restore()
        self.assertEqual(events, [('lock', 'sso-team'), ('team', 'sso', 'exempt', 'sso-team'), ('team', 'sso', 'enforce', 'sso-team'),
                                  'leave', ('jit', False), ('unlock', 'sso-team')])
