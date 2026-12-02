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

    def sh(self, script, timeout=0):
        self.scripts.append(script)
        return SimpleNamespace(stdout=self.stdout)


class Row(unittest.TestCase):
    def test_registered_on_the_three_hosts_and_one_container(self):
        test = meta.load('G-35')
        self.assertEqual(tuple(test.platforms), (P.LINUX, P.MACOS, P.WINDOWS, P.DEBIAN))
        self.assertEqual(len(test.asserts), 5)
        self.assertEqual(set(test.breaks), {'value-not-changed', 'value-left-behind', 'normal-value-kept'})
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
        self.assertIn('systemd-run --user', linux.scripts[0])
        self.assertIn('printenv G35_X', linux.scripts[0])
        mac = Shell(P.MACOS, 'a value\n')
        self.assertEqual(g35.service_value(mac, 'G35_X', 't1'), 'a value')
        self.assertIn('launchctl submit', mac.scripts[0])
        self.assertIn('launchctl remove', mac.scripts[0])
        windows = Shell(P.WINDOWS, 'a value\r\n')
        self.assertEqual(g35.service_value(windows, 'G35_X', 't1'), 'a value')
        self.assertIn('Register-ScheduledTask', windows.scripts[0])
        self.assertIn('Unregister-ScheduledTask', windows.scripts[0])
        self.assertIn('SYSTEM', windows.scripts[0])

    def test_job_names_are_per_cell_so_parallel_copies_cannot_collide(self):
        one, two = Shell(P.LINUX), Shell(P.LINUX)
        g35.service_value(one, 'N', 'tag-1')
        g35.service_value(two, 'N', 'tag-2')
        self.assertNotEqual(one.scripts[0], two.scripts[0])
        self.assertRegex(one.scripts[0], r'--unit=pbe2e-tag-1\b')


class Calls:
    """A creator whose pb() records its arguments and answers from a script of (code, stdout)."""

    def __init__(self, answers):
        self.answers, self.calls = list(answers), []

    def pb(self, *args, input=None, timeout=0, env=None):
        self.calls.append(args)
        code, out = self.answers.pop(0) if self.answers else (0, '')
        return SimpleNamespace(code=code, stdout=out, stderr='')


class Unset(unittest.TestCase):
    def test_unset_asks_for_the_confirmation_code_then_confirms_with_it(self):
        creator = Calls([(2, json.dumps({'ok': False, 'data': {'outcome': 'confirmation_required',
                                                              'confirmation_token': 'ABC234'}})), (0, '{}')])
        g35.unset(creator, 'G35N_X')
        self.assertEqual(creator.calls[0], ('env', 'unset', 'G35N_X', '--json'))
        self.assertEqual(creator.calls[1], ('env', 'unset', 'G35N_X', '--json', '--confirm', 'ABC234'))

    def test_unset_of_a_value_that_is_not_there_stops_after_the_first_call(self):
        creator = Calls([(1, json.dumps({'ok': False, 'error': {'code': 'not_found'}}))])
        g35.unset(creator, 'G35N_X')
        self.assertEqual(len(creator.calls), 1)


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


if __name__ == '__main__':
    unittest.main()
