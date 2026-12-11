"""G-35 (recipe machine gets the vault value system-wide, follows a change, loses it on uninstall): names, values and the
commands each surface runs, with fake devices."""
import json
import unittest
from types import SimpleNamespace

from e2e.core import meta, platforms as P
from e2e.suites.golden import g35_recipe_env as g35


class Shell:
    """A device whose sh() records the script and answers with a fixed stdout."""

    def __init__(self, platform, stdout=''):
        self.platform, self.is_windows, self.stdout, self.scripts = platform, platform == P.WINDOWS, stdout, []

    def sh(self, script, timeout=0, input=None):
        self.scripts.append(script)
        result = SimpleNamespace(stdout=self.stdout)
        result.ok = lambda: result
        return result


class Row(unittest.TestCase):
    def test_registered_on_the_three_hosts_and_one_container(self):
        test = meta.load('G-35')
        self.assertEqual(tuple(test.platforms), (P.LINUX, P.MACOS, P.WINDOWS, P.DEBIAN))
        self.assertEqual(len(test.asserts), 11)
        self.assertEqual(set(test.breaks), {'value-not-changed', 'value-left-behind', 'normal-value-kept',
                                            'scopes-wrong-target', 'vault-wrong-password'})
        self.assertEqual(sorted(test.needs), ['account:2', 'browser', 'devices:4', 'team'])
        self.assertIn('G-35', meta.IDS)

    def test_the_row_does_not_stop_a_container_surface_from_being_judged(self):
        self.assertIn(P.DEBIAN, P.CONTAINERS)
        self.assertNotIn(P.LINUX, P.CONTAINERS)


class Names(unittest.TestCase):
    def test_the_variable_name_is_valid_and_never_reserved(self):
        for tag in ('g35-ab12cd', 'g35-0f0f0f', 'g35-x'):
            name = g35.variable_name(tag)
            self.assertRegex(name, r'^[A-Z][A-Z0-9_]*$')
            self.assertTrue(name.startswith('G35_'))
            self.assertFalse(name.upper().startswith(('LD_', 'DYLD_', 'PAPERBOAT_')))

    def test_the_value_has_a_space_a_quote_and_a_dollar_and_differs_per_word(self):
        first, second = g35.value_of('t1', 'first'), g35.value_of('t1', 'second')
        for value in (first, second):
            self.assertIn(' ', value)
            self.assertIn("'", value)
            self.assertIn('$', value)
            self.assertNotIn('\x00', value)
        self.assertNotEqual(first, second)

    def test_the_recipe_reads_the_vault(self):
        self.assertEqual(json.loads(g35.recipe_source('v1')), {'env': {'vaults': ['v1']}})

    def test_same_ignores_a_final_newline_and_windows_line_ends_only(self):
        self.assertTrue(g35.same('a b\n', 'a b'))
        self.assertTrue(g35.same('a b\r\n', 'a b'))
        self.assertFalse(g35.same('a  b\n', 'a b'))
        self.assertFalse(g35.same('', 'a b'))


class Sources(unittest.TestCase):
    """GET /machines?source=recipe|direct: the recipe machine only in the first list, carrying the recipe's name."""
    creator = {'alias': 'creator-1'}
    target = {'alias': 'g35m-ab12', 'recipe': 'g35r-ab12'}

    def test_a_recipe_machine_in_its_own_list_only_passes(self):
        self.assertEqual(g35.source_problems([self.target], [self.creator], 'g35m-ab12', 'g35r-ab12'), [])

    def test_a_taken_name_gets_a_number_and_still_passes(self):
        row = dict(self.target, alias='g35m-ab12-2')
        self.assertEqual(g35.source_problems([row], [self.creator], 'g35m-ab12', 'g35r-ab12'), [])

    def test_each_wrong_list_is_named(self):
        self.assertIn('lists 0 machines', g35.source_problems([], [self.creator], 'g35m-ab12', 'g35r-ab12')[0])
        self.assertIn("recipe 'other'", g35.source_problems([dict(self.target, recipe='other')], [], 'g35m-ab12', 'g35r-ab12')[0])
        self.assertIn('source=direct lists the recipe machine',
                      g35.source_problems([self.target], [self.target], 'g35m-ab12', 'g35r-ab12')[0])
        self.assertTrue(g35.source_problems([self.target], [dict(self.creator, recipe='x')], 'g35m-ab12', 'g35r-ab12'))
        self.assertEqual(len(g35.source_problems([self.target, self.target], [], 'g35m-ab12', 'g35r-ab12')), 1)

    def test_a_longer_name_is_not_this_machine(self):
        self.assertTrue(g35.source_problems([dict(self.target, alias='g35m-ab12x')], [], 'g35m-ab12', 'g35r-ab12'))


class Commands(unittest.TestCase):
    def test_each_os_prints_just_the_variable(self):
        self.assertEqual(g35.echo_command(Shell(P.LINUX), 'G35_X'), 'printenv G35_X')
        self.assertEqual(g35.echo_command(Shell(P.WINDOWS), 'G35_X'), '[Console]::Out.Write($env:G35_X)')
        self.assertEqual(g35.ssh_command(Shell(P.WINDOWS), 'G35_X'), 'echo %G35_X%')
        self.assertEqual(g35.ssh_command(Shell(P.MACOS), 'G35_X'), 'printenv G35_X')
        self.assertEqual(g35.echo_argv(Shell(P.LINUX), 'G35_X'), ['printenv', 'G35_X'])
        self.assertEqual(g35.echo_argv(Shell(P.WINDOWS), 'G35_X')[:2], ['powershell', '-NoProfile'])

    def test_the_scan_names_every_place_the_hook_writes(self):
        script = g35.scan_command(Shell(P.LINUX), 'G35_X')
        for place in ('/etc/environment', '/etc/profile.d', '/etc/systemd', '/etc/bash.bashrc', '/etc/zshenv', '/etc/fish',
                      '/etc/paperboat'):
            self.assertIn(place, script)
        self.assertIn('G35_X', g35.windows_scan('G35_X'))
        self.assertIn('Machine', g35.windows_scan('G35_X'))
        self.assertIn('env-hook.json', g35.windows_scan('G35_X'))

    def test_a_service_manager_job_per_os(self):
        linux = Shell(P.LINUX, 'a value\n')
        self.assertEqual(g35.service_value(linux, 'G35_X', 't1'), 'a value')
        self.assertIn('sudo -n systemd-run', linux.scripts[0])  # a job of the system manager, which the hook reaches
        self.assertNotIn('--user', linux.scripts[0])
        self.assertIn('printenv G35_X', linux.scripts[0])
        mac = Shell(P.MACOS, 'a value\n')
        self.assertEqual(g35.service_value(mac, 'G35_X', 't1'), 'a value')
        self.assertIn('sudo -n launchctl submit', mac.scripts[0])  # root: the system domain the machine-wide values reach
        self.assertIn('sudo -n launchctl remove', mac.scripts[0])
        windows = Shell(P.WINDOWS, 'a value\r\n')
        self.assertEqual(g35.service_value(windows, 'G35_X', 't1'), 'a value')
        self.assertIn('Register-ScheduledTask', windows.scripts[0])
        self.assertIn('Unregister-ScheduledTask', windows.scripts[0])
        self.assertIn('SYSTEM', windows.scripts[0])
        self.assertNotIn('$env:TEMP', windows.scripts[0])  # inside the action's literal argument it never expands
        self.assertIn('C:\\Windows\\Temp\\pbe2e-t1.txt', windows.scripts[0])

    def test_job_names_are_per_cell_so_parallel_copies_cannot_collide(self):
        one, two = Shell(P.LINUX), Shell(P.LINUX)
        g35.service_value(one, 'N', 'tag-1')
        g35.service_value(two, 'N', 'tag-2')
        self.assertNotEqual(one.scripts[0], two.scripts[0])
        self.assertRegex(one.scripts[0], r'--unit=pbe2e-tag-1\b')


class ListenerDevice:
    """A Windows device just enough for the env-change listener: records commands, writes and reads."""

    def __init__(self, seen=''):
        self.workdir = r'C:\Users\runner\AppData\Local\Temp\pbe2e.test'
        self.is_windows, self.platform, self.seen = True, P.WINDOWS, seen
        self.scripts, self.written = [], {}

    def path(self, *parts):
        return '\\'.join(str(p).rstrip('\\') for p in parts)

    def sh(self, script, timeout=0, input=None, env=None):
        self.scripts.append(script)
        out = '4242' if 'Win32_Process' in script and 'Stop-Process' not in script else ''
        result = SimpleNamespace(code=0, stdout=out, stderr='')
        result.ok = lambda: result
        return result

    def write(self, path, data):
        self.written[path] = data

    def exists(self, path):
        return path.endswith('ready.txt')

    def read(self, path):
        if path.endswith('ready.txt'):
            return b'2026-12-11T00:00:00.0000000Z 4242\n'
        return self.seen.encode()


class ListenerT:
    """wait_until that asks once, records cleanups, and a check that raises like the real one."""

    def __init__(self):
        self.cleanups = []

    def wait_until(self, probe, timeout, what, interval=1.0):
        value = probe()
        if not value:
            raise AssertionError(what)
        return value

    def cleanup(self, action, what):
        self.cleanups.append((what, action))

    def check(self, condition, message):
        if not condition:
            raise AssertionError(message)
        return condition


class EnvBroadcast(unittest.TestCase):
    """The Windows WM_SETTINGCHANGE listener: the script it runs, what counts as hearing the broadcast, and the
    commands that start and stop it."""

    def test_the_script_is_a_bounded_window_that_records_the_broadcast_name(self):
        script = g35.env_change_listener_script()
        self.assertIn('param([string]$SeenFile, [string]$ReadyFile, [int]$Seconds = 600)', script)
        for needle in ('WM_SETTINGCHANGE = 0x001A', 'RegisterClassW', 'CreateWindowExW', 'PeekMessageW',
                       'PtrToStringUni', 'AppendAllText', 'AddSeconds(seconds)', "'.error'"):
            self.assertIn(needle, script)

    def test_only_an_environment_broadcast_after_the_listener_was_ready_counts(self):
        since = '2026-12-11T00:00:10.0000000Z'
        self.assertTrue(g35.broadcast_seen_in(since + ' Environment\n', since))
        self.assertTrue(g35.broadcast_seen_in('2026-12-11T00:00:09.0000000Z Environment\n'
                                              '2026-12-11T00:01:00.0000000Z Environment\n', since))
        self.assertFalse(g35.broadcast_seen_in('2026-12-11T00:00:09.0000000Z Environment\n', since))
        self.assertFalse(g35.broadcast_seen_in('2026-12-11T00:01:00.0000000Z International\n', since))
        self.assertFalse(g35.broadcast_seen_in('', since))

    def test_start_writes_the_script_detaches_it_registers_its_cleanup_and_waits_for_ready(self):
        device, t = ListenerDevice(), ListenerT()
        listener = g35.start_env_change_listener(t, device)
        directory, _seen, since, pid = listener
        self.assertEqual((since, pid), ('2026-12-11T00:00:00.0000000Z', 4242))
        script_path = device.path(directory, 'listener.ps1')
        self.assertIn(b'Pbe2eEnvListener', device.written[script_path])
        start = device.scripts[1]
        self.assertIn('Invoke-CimMethod -ClassName Win32_Process -MethodName Create', start)
        self.assertIn(f'"{script_path}"', start)
        self.assertIn('-Seconds 600', start)
        self.assertEqual(len(t.cleanups), 1)
        self.assertIn('WM_SETTINGCHANGE listener', t.cleanups[0][0])
        t.cleanups[0][1]()  # the registered cleanup stops it through the same guarded command

    def test_stop_only_kills_the_pid_while_it_is_still_the_listener_and_removes_its_files(self):
        device, t = ListenerDevice(), ListenerT()
        listener = g35.start_env_change_listener(t, device)
        self.assertTrue(g35.stop_env_change_listener(device, listener))
        stop = device.scripts[-1]
        self.assertIn('Stop-Process -Force -Id 4242', stop)
        self.assertIn("CommandLine -like '*g35-env-change-listener*'", stop)
        self.assertIn(r'Remove-Item -Recurse -Force -LiteralPath', stop)
        self.assertIn('g35-env-change-listener', stop)

    def test_the_probe_reads_what_the_listener_recorded(self):
        device, t = ListenerDevice(), ListenerT()
        listener = g35.start_env_change_listener(t, device)
        self.assertFalse(g35.env_change_seen(device, listener))
        device.seen = '2026-12-11T00:05:00.0000000Z Environment\n'
        self.assertTrue(g35.env_change_seen(device, listener))

    def test_the_listener_starts_and_is_cleaned_up_before_the_value_changes(self):
        """The order inside the changed-value step is the check: only a listener started before the creator's
        set can hear that set's broadcast, and its cleanup must be registered before the change too."""
        text = open(g35.__file__, encoding='utf-8').read()
        step = text[text.index('a changed value arrives within 6 minutes'):text.index('pb uninstall removes')]
        self.assertIn('if target.is_windows else None', step)  # platform gate: never started off Windows
        self.assertLess(step.index('start_env_change_listener(t, target)'), step.index("creator.pb('env', 'set', name"))
        self.assertLess(step.index("creator.pb('env', 'set', name"), step.index('env_change_seen(target, listener)'))
        self.assertIn('t.cleanup(', text[text.index('def start_env_change_listener'):text.index('def stop_env_change_listener')])


class Calls:
    """A creator whose pb() records its arguments and answers from a script of (code, stdout)."""

    def __init__(self, answers):
        self.answers, self.calls = list(answers), []

    def pb(self, *args, input=None, timeout=0, env=None):
        self.calls.append(args)
        code, out = self.answers.pop(0) if self.answers else (0, '')
        return SimpleNamespace(code=code, stdout=out, stderr='')


class Unset(unittest.TestCase):
    def test_unset_confirms_with_yes_in_one_call_and_never_raises(self):
        for answer in ((0, '{}'), (1, json.dumps({'ok': False, 'error': {'code': 'not_found'}}))):
            creator = Calls([answer])
            g35.unset(creator, 'G35N_X')
            self.assertEqual(creator.calls, [('env', 'unset', 'G35N_X', '--yes', '--json')])


class Leftovers(unittest.TestCase):
    def test_the_platform_lists_know_the_recipe_env_files(self):
        from e2e.platforms import container, linux, macos
        source = {}
        for name, module in (('linux', linux), ('macos', macos), ('container', container)):
            with open(module.__file__, encoding='utf-8') as handle:
                source[name] = handle.read()
        for needle in ('/etc/profile.d/paperboat-env.sh', '/etc/systemd/system.conf.d/paperboat-env.conf', 'recipe ENV hook'):
            self.assertIn(needle, source['linux'])
        self.assertIn('/etc/paperboat', source['macos'])
        self.assertIn('paperboat-env-hook', source['macos'])
        self.assertIn('/etc/profile.d/paperboat-env.sh', source['container'])


class SmokeWrapping(unittest.TestCase):
    """The smoke checks are run as they are: what is staged, what is given them, how their receipt becomes a verdict."""

    def test_each_wrapped_check_is_staged_with_the_modules_it_imports(self):
        from e2e.fixtures import envsmoke
        for script in ('env_scopes.py', 'env_revoke_rotation.py', 'env_vault_lifecycle.py'):
            staged = envsmoke.imported(script)
            self.assertIn(script, staged)
            self.assertIn('winhost.py', staged)
        self.assertIn('pairing_lifecycle.py', envsmoke.imported('env_revoke_rotation.py'))
        self.assertIn('windows_target.py', envsmoke.imported('env_scopes.py'))

    def test_the_receipt_is_the_last_check_line_and_a_pass_needs_exit_status_and_every_key(self):
        from e2e.fixtures import envsmoke
        done = SimpleNamespace(code=0, stderr='', stdout='noise\n{"check": "c", "status": "PASS", "a": true, "b": true}\n')
        self.assertEqual(envsmoke.problems(done, ('a', 'b')), [])
        self.assertEqual(envsmoke.problems(done, ('a', 'missing')), ['missing is not true',
                                                                    'output tail: ' + done.stdout[-400:].replace('\n', ' | ')])
        failed = SimpleNamespace(code=1, stderr='Traceback', stdout='')
        text = '; '.join(envsmoke.problems(failed, ('a',)))
        self.assertIn('exit 1', text)
        self.assertIn('no receipt line', text)
        refused = SimpleNamespace(code=1, stderr='', stdout='{"check": "c", "status": "FAIL", "detail": "reset left the value"}')
        self.assertIn('detail: reset left the value', envsmoke.problems(refused, ()))

    def test_the_run_gives_the_script_its_arguments_quoted_in_its_own_directory(self):
        from e2e.fixtures import envsmoke
        device = Shell(P.LINUX)
        device.workdir, device.path = '/w', lambda *parts: '/'.join(parts)
        envsmoke.run_staged(device, 'env_scopes.py', ['m 1', '--password-file', '/w/p'])
        self.assertIn('base64 -d | tar -xzf -', device.scripts[0])
        run = device.scripts[1]
        self.assertIn('cd /w/smoke-env_scopes', run)
        self.assertIn("python3 env_scopes.py 'm 1' --password-file /w/p", run)

    def test_the_team_check_gets_one_ssh_pb_per_side_and_the_files_of_each(self):
        from unittest import mock
        from e2e.fixtures import envsmoke
        owner, member = SimpleNamespace(host=SimpleNamespace(alias='h-owner')), SimpleNamespace(host=SimpleNamespace(alias='h-member'))
        with mock.patch('subprocess.run', return_value=SimpleNamespace(returncode=0, stdout='', stderr='')) as run:
            envsmoke.run_team_scopes('t1', owner, member, '/o.pw', '/m.pw', 'account_1', 'a@example.test')
        argv = run.call_args[0][0]
        self.assertTrue(argv[1].endswith('env_team_scopes.py'))
        self.assertTrue(argv[argv.index('--owner-cmd') + 1].endswith('pb_over_ssh h-owner'))
        self.assertTrue(argv[argv.index('--member-cmd') + 1].endswith('pb_over_ssh h-member'))
        for flag, value in (('--owner-password-file', '/o.pw'), ('--member-password-file', '/m.pw'), ('--team', 't1'),
                            ('--member-account', 'account_1')):
            self.assertEqual(argv[argv.index(flag) + 1], value)

    def test_pb_over_ssh_keeps_every_argument_whole(self):
        from e2e.fixtures import pb_over_ssh
        command = pb_over_ssh.remote_command(['env', 'team', 'reset', 't', '--confirm', 'RESET ENV TEAM t'])
        import shlex
        body = shlex.split(command)[2]  # bash -c BODY
        self.assertEqual(shlex.split(body.split('exec ', 1)[1])[1:], ['env', 'team', 'reset', 't', '--confirm', 'RESET ENV TEAM t'])

    def test_the_vault_lifecycle_check_uses_the_account_vault_commands_not_the_named_vault_parent(self):
        from e2e.fixtures import envsmoke
        text = (envsmoke.config.DEVICE_SMOKE / 'env_vault_lifecycle.py').read_text()
        self.assertIn("pb('env', *args, '--json'", text)  # `pb env vault` is the named-vault parent since F26
        self.assertNotIn("'env', 'vault'", text)

    def test_the_scopes_step_wants_what_the_script_proves(self):
        for keys in (g35.SCOPES_KEYS, g35.TEAM_KEYS, g35.LIFECYCLE_KEYS, g35.REVOKE_KEYS):
            self.assertTrue(keys)
        from e2e.fixtures import envsmoke
        text = (envsmoke.config.DEVICE_SMOKE / 'env_scopes.py').read_text() + \
            (envsmoke.config.DEVICE_SMOKE / 'env_team_scopes.py').read_text() + \
            (envsmoke.config.DEVICE_SMOKE / 'env_vault_lifecycle.py').read_text() + \
            (envsmoke.config.DEVICE_SMOKE / 'env_revoke_rotation.py').read_text()
        for key in g35.SCOPES_KEYS + g35.TEAM_KEYS + g35.LIFECYCLE_KEYS + g35.REVOKE_KEYS:
            self.assertIn(f"'{key}'", text)

    def test_the_recovery_file_is_made_by_pb_not_before_it(self):
        """pb creates a recovery file exclusively: one written first makes `pb env recovery` fail on every run."""
        from unittest import mock
        from e2e.fixtures import envsmoke
        written, calls = [], []
        creator = mock.MagicMock(workdir='/w')
        creator.path = lambda *parts: '/'.join(parts)
        creator.write = lambda path, data: written.append(path)
        creator.pb = lambda *args, **kw: calls.append(args) or mock.MagicMock()
        t = mock.MagicMock()
        t.broken.return_value = False
        done = SimpleNamespace(code=0, stdout='{"check":"c","status":"PASS"}', stderr='')
        with mock.patch.object(envsmoke, 'run_staged', return_value=done), \
                mock.patch.object(envsmoke, 'run_team_scopes', return_value=done):
            g35.smoke_checks(t, creator, mock.MagicMock(), mock.MagicMock(), mock.MagicMock(), mock.MagicMock(), mock.MagicMock(), 'pw')
        self.assertNotIn('/w/vault.recovery', written)
        self.assertIn(('env', 'recovery', '--recovery-file', '/w/vault.recovery'), calls)


if __name__ == '__main__':
    unittest.main()
