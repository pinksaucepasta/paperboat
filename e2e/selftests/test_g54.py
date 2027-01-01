"""G-54 (CLI help matches the reference; refusals name the step and the fix): the comparison and the judgement of a refusal,
with real failing cases, and the row's registration."""
import json
import subprocess
import tempfile
import unittest
from pathlib import Path

from e2e.core import meta, platforms as P, verdict as V
from e2e.fixtures import smoke_g54 as g
from e2e.platforms.base import Result
from e2e.suites.golden import g54_cli_help_errors as row

PAGE = ('.SH NAME\n{title}\n\n\n.SH SYNOPSIS\n\\fB{title} <machine> [flags]\\fP\n\n\n.SH DESCRIPTION\nShort\n\n.PP\n'
        'Global options (--config) apply to this command too; see pb(1).\n\n\n.SH OPTIONS\n\\fB-h\\fP, \\fB--help\\fP\n\thelp\n{flags}\n\n.SH EXAMPLE\n')


def help_json(*flags):
    return json.dumps({'ok': True, 'data': {'command': 'pb x', 'flags': [{'name': f} for f in flags]}})


def refusal(code, stdout='', stderr=''):
    return Result(code, stdout, stderr, 0.1, 'pb')


def envelope(code, message):
    return json.dumps({'schema_version': '1.0', 'ok': False, 'error': {'code': code, 'message': message}}) + '\n'


GOOD_TEXT = 'pb: No machine has that name or ID. Run `pb machine list` to see your machines.'
GOOD_JSON = envelope('machine_not_found', 'No machine has that name or ID. Run `pb machine list` to see your machines.')


class Registration(unittest.TestCase):
    def test_the_row_is_registered_on_linux_with_two_machines_and_two_breaks(self):
        test = meta.load('G-54')
        self.assertEqual(tuple(test.platforms), (P.LINUX,))
        self.assertEqual(set(test.breaks), {'stale-docs', 'server-unreachable'})
        self.assertIn('devices:2', test.needs)
        self.assertIn('G-54', meta.IDS)

    def test_every_refusal_has_a_text_and_json_run_and_the_offline_one_names_the_target(self):
        rows = row.refusals('box-1')
        self.assertEqual(len({label for label, *_ in rows}), len(rows))
        self.assertIn(['exec', 'box-1', '--', 'true'], [args for label, args, *_ in rows if label.startswith('offline')])
        self.assertEqual([label for label, _, _, signed_out in rows if signed_out], ['signed out: machine list', 'signed out: exec'])
        # pb accepts and sanitizes any machine name: renaming the shared target here would lose it for the rows after
        self.assertNotIn(['machine', 'rename', 'box-1'], [args[:3] for _, args, *_ in rows])


class Docs(unittest.TestCase):
    def pages(self, **commands):
        with tempfile.TemporaryDirectory() as directory:
            for title, flags in commands.items():
                text = ''.join(f'\n.PP\n\\fB--{flag}\\fP=""\n\tx\n' for flag in flags)
                (Path(directory) / (title.replace('_', '-') + '.1')).write_text(PAGE.format(title=title.replace('_', ' '), flags=text))
            return g.docs_pages(Path(directory))

    def test_pages_hold_options_and_inherited_flags_without_help(self):
        pages = self.pages(**{'pb_exec': ['cwd', 'timeout']})
        self.assertEqual(pages, {'pb exec': {'cwd', 'timeout', 'config'}})

    @unittest.skipUnless(subprocess.run(['git', '-C', str(g.config.REPO), 'rev-parse', '--git-dir'], capture_output=True).returncode == 0,
                         'the tree is not a git checkout (a copied tree needs `git init && git add -A` first)')
    def test_the_real_reference_parses_and_lists_exec(self):
        # the index tree, not HEAD: the selftest host holds an archive of the commit, indexed but never committed
        tree = subprocess.run(['git', '-C', str(g.config.REPO), 'write-tree'], capture_output=True, text=True, check=True).stdout.strip()
        pages = g.reference_pages(tree)
        self.assertGreater(len(pages), 100)
        self.assertTrue({'cwd', 'env', 'timeout', 'json'} <= pages['pb exec'])
        self.assertNotIn('help', pages['pb exec'])

    def test_the_pages_are_those_of_the_build_commit_not_of_the_checkout(self):
        with tempfile.TemporaryDirectory() as directory:
            def git(*words):
                return subprocess.run(['git', '-C', directory, '-c', 'user.name=t', '-c', 'user.email=t@example.test', *words],
                                      capture_output=True, text=True, check=True).stdout.strip()
            docs = Path(directory) / 'cli' / 'docs' / 'man' / 'man1'
            docs.mkdir(parents=True)
            git('init', '-q')
            (docs / 'pb-exec.1').write_text(PAGE.format(title='pb exec', flags='\\fB--cwd\\fP=""\n'))
            git('add', '.'), git('commit', '-q', '-m', 'build')
            build_commit = git('rev-parse', 'HEAD')
            (docs / 'pb-trust.1').write_text(PAGE.format(title='pb trust', flags=''))  # a later page the build lacks
            (docs / 'pb-exec.1').write_text(PAGE.format(title='pb exec', flags='\\fB--later\\fP=""\n'))
            git('add', '.'), git('commit', '-q', '-m', 'later')
            self.assertEqual(g.reference_pages(build_commit, directory), {'pb exec': {'cwd', 'config'}})
            self.assertEqual(set(g.reference_pages('HEAD', directory)), {'pb exec', 'pb trust'})
            with self.assertRaises(V.SetupError):
                g.reference_pages('0' * 40, directory)

    def test_a_matching_reference_has_no_mismatch(self):
        pages = {'pb': {'json'}, 'pb exec': {'cwd', 'json'}}
        helps = {'pb': help_json('json'), 'pb exec': help_json('cwd', 'json', 'help')}
        self.assertEqual(g.compare(pages, ['pb', 'pb exec'], helps), [])

    def test_every_mismatch_is_listed_not_only_the_first(self):
        pages = {'pb': set(), 'pb exec': {'cwd', 'old'}, 'pb gone': set()}
        helps = {'pb': help_json(), 'pb exec': help_json('cwd', 'new'), 'pb new': help_json()}
        problems = g.compare(pages, ['pb', 'pb exec', 'pb new'], helps)
        text = '\n'.join(problems)
        self.assertEqual(len(problems), 4, text)
        self.assertIn('`pb new` is in the CLI but has no reference page', text)
        self.assertIn('`pb gone` has a reference page but the CLI has no such command', text)
        self.assertIn("documented but not in the CLI: ['--old']", text)
        self.assertIn("in the CLI but not documented: ['--new']", text)

    def test_a_group_page_is_not_a_missing_command(self):
        pages = {'pb': set(), 'pb team': set(), 'pb team list': set()}
        helps = {'pb': help_json(), 'pb team list': help_json()}
        self.assertEqual(g.compare(pages, ['pb', 'pb team list'], helps), [])

    def test_help_that_is_not_json_is_a_mismatch_and_noise_around_json_is_not(self):
        problems = g.compare({'pb': set()}, ['pb'], {'pb': 'pb: Local diagnostics could not be saved.'})
        self.assertEqual(len(problems), 1)
        noisy = 'pb: a note. ' + help_json('json') + ' trailing'
        self.assertEqual(g.compare({'pb': {'json'}}, ['pb'], {'pb': noisy}), [])

    def test_the_catalog_skips_cobras_help_command(self):
        document = {'ok': True, 'data': {'commands': [{'command': 'pb exec'}, {'command': 'pb help'}]}}
        self.assertEqual(g.catalog(document), ['pb', 'pb exec'])

    def test_the_dump_is_split_by_command_and_the_script_refuses_odd_names(self):
        self.assertEqual(g.parse_help_dump('@@pb a\n{"x":1}\n@@pb b\n{}\n'), {'pb a': '{"x":1}', 'pb b': '{}'})
        self.assertIn("echo '@@pb exec'; pb exec --help --json", g.help_script(['pb exec']))
        with self.assertRaises(ValueError):
            g.help_script(['pb exec; rm -rf x'])


class Json(unittest.TestCase):
    def test_json_goes_before_the_double_dash_or_pb_ignores_it(self):
        self.assertEqual(g.with_json(['exec', 'm', '--', 'true'], True), ['exec', 'm', '--json', '--', 'true'])
        self.assertEqual(g.with_json(['machine', 'list'], True), ['machine', 'list', '--json'])
        self.assertEqual(g.with_json(['exec', 'm', '--', 'true'], False), ['exec', 'm', '--', 'true'])

    def test_every_exec_refusal_puts_json_before_the_command(self):
        for label, args, *_ in row.refusals('box-1'):
            words = g.with_json(args, True)
            self.assertLess(words.index('--json'), words.index('--') if '--' in words else len(words), label)


class Refusals(unittest.TestCase):
    def test_the_bad_flag_and_bad_subcommand_must_name_what_failed(self):
        wants = {label: words for label, _, words, _ in row.refusals('box-1')}
        generic = 'pb: The command arguments are invalid. Run `pb COMMAND --help` and retry.\nUsage:\n  pb exec <machine> [flags]\nFlags:'
        for label in ('bad flag', 'bad subcommand'):
            self.assertTrue(g.refusal_problems(label, refusal(2, '', generic), False, wants[label]), label)
        named = '--pbg54-no-such-flag is not a flag of pb exec. Run `pb exec --help` to list them.'
        self.assertEqual(g.refusal_problems('bad flag', refusal(2, '', 'pb: ' + named), False, wants['bad flag']), [])


    def problems(self, result, json_mode, wants=('no machine',)):
        return g.refusal_problems('x', result, json_mode, wants)

    def test_good_refusals_pass_in_text_and_json(self):
        self.assertEqual(self.problems(refusal(1, '', GOOD_TEXT), False), [])
        self.assertEqual(self.problems(refusal(1, GOOD_JSON), True), [])

    def test_the_exec_event_shape_passes_with_its_error_code(self):
        event = json.dumps({'error_code': 'machine_offline', 'detail': 'the machine is offline; run `pb doctor`, then retry'})
        self.assertEqual(self.problems(refusal(1, event + '\n'), True, ('offline',)), [])
        self.assertTrue(self.problems(refusal(1, event.replace('machine_offline', 'Machine Offline') + '\n'), True, ('offline',)))

    def test_raw_go_errors_fail(self):
        for raw in ('dial tcp 127.0.0.1:9: connect: connection refused', 'context deadline exceeded', 'unexpected EOF',
                    'bad verb %!d(string=x)', 'panic: runtime error', 'goroutine 1 [running]'):
            self.assertTrue(self.problems(refusal(1, '', f'{GOOD_TEXT} {raw}'), False), raw)
            self.assertTrue(self.problems(refusal(1, envelope('machine_not_found', f'{GOOD_TEXT} {raw}')), True), raw)

    def test_a_bare_server_error_fails(self):
        for bare in ('pb: Internal Server Error', 'pb: request failed: HTTP 500', f'{GOOD_TEXT} status 502'):
            self.assertTrue(self.problems(refusal(1, '', bare), False), bare)

    def test_a_number_in_the_usage_text_is_not_a_server_error(self):
        usage = GOOD_TEXT + '\n  --timeout duration   stop after this long (maximum 24h)\n  --lines int  default 500 lines'
        self.assertEqual(self.problems(refusal(1, '', usage), False), [])

    def test_a_message_that_names_nothing_or_no_next_step_fails(self):
        self.assertTrue(self.problems(refusal(1, '', 'pb: it failed. Run `pb machine list`.'), False))
        self.assertTrue(self.problems(refusal(1, '', 'pb: No machine has that name.'), False))

    def test_an_accepted_command_and_missing_or_bad_json_fail(self):
        self.assertTrue(self.problems(refusal(0, '', GOOD_TEXT), False))
        self.assertTrue(self.problems(refusal(1, GOOD_TEXT), True))
        self.assertTrue(self.problems(refusal(1, json.dumps({'ok': True, 'data': {}})), True))
        self.assertTrue(self.problems(refusal(1, envelope('', GOOD_TEXT[4:])), True))
        self.assertTrue(self.problems(refusal(1, envelope('Bad Code', GOOD_TEXT[4:])), True))


if __name__ == '__main__':
    unittest.main()
