"""G-34 (recipe machine pulls the account's private GitHub config repository; its credential reads no other): the pure
parts, the repository writer with a fake git, and the machine-side grant script run for real against fake curl, git and pb."""
import json
import os
import stat
import subprocess
import tempfile
import types
import unittest
from pathlib import Path
from unittest import mock

from e2e.core import config, meta, verdict as V
from e2e.fixtures import github_fixture as gh
from e2e.fixtures import smoke_g34
from e2e.suites.golden import g34_private_config as g34

PASSWORD = 'ghu_SECRETSECRETSECRET1234567890'
OWN = 'https://example.test/owner/own.git'
OTHER = 'https://example.test/owner/other.git'


class FakeT:
    def __init__(self):
        self.cleanups, self.notes = [], {}

    def cleanup(self, action, label):
        self.cleanups.append((action, label))

    def redact(self, text):
        return text.replace(PASSWORD, '***')


class CredentialPolls(unittest.TestCase):
    LINE = ('2026-12-08T17:10:28.403132000Z time=2026-12-08T17:10:28.402Z level=INFO msg=http_request request_id=r1 '
            'method=POST path=/v1/config/credentials status=%s duration_ms=35 request_bytes=2 response_bytes=266 '
            'client_ip=203.0.113.9 claimed_machine_id=%s credential_hash=[redacted] client=paperboat/x code=%s')

    def log(self, *rows):
        return '\n'.join(self.LINE % row for row in rows) + '\nunrelated line\n'

    def test_only_a_401_of_the_cells_machine_counts(self):
        log = self.log((401, 'machine_a', 'credential_invalid'), (401, 'machine_a', 'credential_invalid'),
                       (401, 'machine_b', 'credential_invalid'), (404, 'machine_a', 'config_not_assigned'),
                       (200, 'machine_a', ''))
        self.assertEqual(smoke_g34.credential_401s(log, ['machine_a']), 2)
        self.assertEqual(smoke_g34.credential_401s(log, ['machine_a', 'machine_b']), 3)
        self.assertEqual(smoke_g34.credential_401s(self.log((404, 'machine_a', 'config_not_assigned')), ['machine_a']), 0)
        self.assertEqual(smoke_g34.credential_401s('', ['machine_a']), 0)

    def test_an_unreadable_log_is_no_count(self):
        with mock.patch.object(smoke_g34.serverlogs, 'server_text', return_value=('', 'exit 1: no node')):
            self.assertEqual(smoke_g34.credential_polls(types.SimpleNamespace(started=1.0), ['machine_a']), (None, 'exit 1: no node'))
        with mock.patch.object(smoke_g34.serverlogs, 'server_text', return_value=(self.log((401, 'machine_a', 'x')), None)):
            self.assertEqual(smoke_g34.credential_polls(types.SimpleNamespace(started=1.0), ['machine_a']), (1, None))


class Rows(unittest.TestCase):
    def test_the_row_is_registered(self):
        test = meta.load('G-34')
        self.assertEqual(test.id, 'G-34')
        self.assertEqual(tuple(test.platforms), ('linux',))
        self.assertEqual(len(test.asserts), 9)  # the six private-repository asserts, then the three recipe smoke asserts
        self.assertEqual(set(test.breaks), {'change-not-pushed', 'other-repo-is-own'})
        self.assertIn('G-34', meta.IDS)

    def test_the_recipe_names_the_repository_in_config(self):
        self.assertEqual(json.loads(g34.recipe_source('paperboat-config')), {'config': {'repository': 'paperboat-config'}})

    def test_the_connected_repository_is_found_by_its_short_name(self):
        items = [{'id': 'a', 'provider': 'git', 'state': 'active', 'display_name': 'paperboat-config'},
                 {'id': 'b', 'provider': 'github', 'state': 'disconnected', 'display_name': 'x/paperboat-config'},
                 {'id': 'c', 'provider': 'github', 'state': 'active', 'display_name': 'old-login/paperboat-config'}]
        self.assertEqual(g34.listed_repository(items, 'paperboat-config')['id'], 'c')
        self.assertIsNone(g34.listed_repository(items[:2], 'paperboat-config'))
        self.assertIsNone(g34.listed_repository([], 'paperboat-config'))

    def test_status_of_one_machine_and_the_review_state(self):
        status = {'environments': [{'alias': 'm1', 'state': 'healthy'},
                                   {'alias': 'm2', 'state': 'pending', 'error_code': 'review_required'}]}
        self.assertEqual(g34.machine_state(status, 'm1')['state'], 'healthy')
        self.assertTrue(g34.needs_review(g34.machine_state(status, 'm2')))
        self.assertFalse(g34.needs_review(g34.machine_state(status, 'm1')))
        self.assertEqual(g34.machine_state(status, 'nobody'), {})
        twice = {'environments': [{'alias': 'm1'}, {'alias': 'm1'}]}
        self.assertEqual(g34.machine_state(twice, 'm1'), {})


class Configured(unittest.TestCase):
    def test_the_short_name_and_the_other_repository_come_from_the_configuration(self):
        with mock.patch.dict(os.environ, {'E2E_GITHUB_CONFIG_REPO': 'someone/paperboat-config',
                                          'E2E_GITHUB_OTHER_REPO': 'someone/elsewhere'}):
            self.assertEqual(config.github_config_repo(), 'paperboat-config')
            self.assertEqual(config.github_other_repo(), 'someone/elsewhere')
            self.assertEqual(gh.repo_slug(), 'someone/paperboat-config')
        with mock.patch.dict(os.environ, {'E2E_GITHUB_OTHER_REPO': 'no-owner'}):
            with self.assertRaises(V.SetupError):
                config.github_other_repo()
        with mock.patch.dict(os.environ, {'E2E_GITHUB_OTHER_REPO': 'a/b', 'E2E_GITHUB_CONFIG_SLUG': 'bad slug'}):
            with self.assertRaises(V.SetupError):
                gh.repo_slug()

    def test_git_never_prompts_and_uses_the_gh_credential_helper(self):
        self.assertEqual(gh.GIT_ENV['GIT_TERMINAL_PROMPT'], '0')
        self.assertIn('credential.helper=!gh auth git-credential', gh.GIT)


class FakeGit:
    """Answers the git commands the writer runs; `lose` pushes are refused first."""

    def __init__(self, lose=0, tree=()):
        self.calls, self.lose, self.files = [], lose, set(tree)

    def __call__(self, argv, cwd=None):
        args = argv[len(gh.GIT):]
        self.calls.append(args)
        if args[0] == 'clone':
            return 0, '', ''
        if args[0] == 'symbolic-ref':
            return 0, 'origin/main\n', ''
        if args[0] == 'rev-parse':
            return 0, 'abc123\n', ''
        if args[0] == 'push':
            if self.lose:
                self.lose -= 1
                return 1, '', 'rejected: fetch first'
            return 0, '', ''
        if args[0] == 'reset':
            return 0, '', ''
        if args[0] == 'rm':
            self.files.discard(args[-1])
        return 0, '', ''


class Writer(unittest.TestCase):
    def repository(self, fake):
        t = FakeT()
        return gh.Repository(t, slug='owner/own', run=fake), t

    def test_put_commits_and_pushes_and_asks_again_after_a_lost_race(self):
        fake = FakeGit(lose=2)
        repository, t = self.repository(fake)
        self.assertEqual(repository.put('g34/x.txt', 'hello\n', 'msg'), 'abc123')
        pushes = [call for call in fake.calls if call[0] == 'push']
        self.assertEqual(len(pushes), 3)
        self.assertEqual(pushes[0][-1], 'HEAD:main')
        self.assertEqual(len([call for call in fake.calls if call[0] == 'commit']), 3)
        self.assertEqual(open(os.path.join(repository.directory, 'g34/x.txt')).read(), 'hello\n')
        repository.forget()

    def test_put_gives_up_after_five_lost_races_as_setup(self):
        repository, _ = self.repository(FakeGit(lose=99))
        with self.assertRaises(V.SetupError):
            repository.put('g34/x.txt', 'hello\n', 'msg')
        repository.forget()

    def test_remove_deletes_the_file_and_is_quiet_when_it_is_gone(self):
        fake = FakeGit()
        repository, _ = self.repository(fake)
        repository.clone()
        path = os.path.join(repository.directory, 'g34/x.txt')
        os.makedirs(os.path.dirname(path))
        Path(path).write_text('x')
        self.assertTrue(repository.remove('g34/x.txt', 'cleanup'))
        self.assertTrue(any(call[0] == 'rm' for call in fake.calls))
        os.remove(path)
        self.assertFalse(repository.remove('g34/x.txt', 'cleanup'))
        repository.forget()

    def test_the_clone_is_registered_for_cleanup_and_private(self):
        repository, t = self.repository(FakeGit())
        self.assertEqual(stat.S_IMODE(os.stat(repository.directory).st_mode), 0o700)
        self.assertEqual(len(t.cleanups), 1)
        t.cleanups[0][0]()
        self.assertFalse(os.path.exists(repository.directory))


class GrantResult(unittest.TestCase):
    def test_the_result_line_is_parsed(self):
        got = gh.read_grant_result('noise\nRESULT capability=repository_contents_read own=0 other=128 '
                                   'other_err=remote: Repository not found. own_err=')
        self.assertEqual((got['own'], got['other'], got['capability']), ('0', '128', 'repository_contents_read'))
        self.assertEqual(got['other_err'], 'remote: Repository not found.')
        self.assertEqual(gh.read_grant_result('RESULT grant_http=403'), {'grant_http': '403'})
        with self.assertRaises(ValueError):
            gh.read_grant_result('nothing here')


FAKE_PB = '''#!/bin/sh
case "$*" in
  "config show --json") printf '{"path":"p","server_url":"https://api.example.test"}' ;;
  *) echo '{}' ;;
esac
'''
# prints the HTTP code to stdout and the grant to the -o file, as curl -sS -o F -w %{http_code} does
FAKE_CURL = '''#!/bin/sh
out=""; url=""; auth=""
while [ $# -gt 0 ]; do
  case "$1" in -o) out="$2"; shift;; -H) case "$2" in Authorization*) auth="$2";; esac; shift;; http*) url="$1";; esac
  shift
done
echo "$url" > "$FAKE_LOG.url"; echo "$auth" > "$FAKE_LOG.auth"
if [ "${FAKE_GRANT_HTTP:-200}" != 200 ]; then printf '{}' > "$out"; printf %s "$FAKE_GRANT_HTTP"; exit 0; fi
printf '{"data":{"repository_id":"r","username":"x-access-token","password":"%s","capability":"repository_contents_read"}}' "$FAKE_PASSWORD" > "$out"
printf 200
'''
# ls-remote: the credential comes only through GIT_ASKPASS; the "other" repository is refused when FAKE_SCOPED is 1
FAKE_GIT = '''#!/bin/sh
for last in "$@"; do :; done; url=""
for a in "$@"; do case "$a" in http*) url="$a";; esac; done
user=$("$GIT_ASKPASS" "Username for 'x'"); pass=$("$GIT_ASKPASS" "Password for 'x'")
[ "$user" = "x-access-token" ] && [ "$pass" = "$FAKE_PASSWORD" ] || { echo "fatal: bad credentials" >&2; exit 128; }
case "$url" in *other*) [ "${FAKE_SCOPED:-1}" = 1 ] && { echo "remote: Repository not found." >&2; exit 128; } ;; esac
echo "0123456789abcdef	HEAD"
'''


class GrantScript(unittest.TestCase):
    def run_script(self, scoped='1', http='200'):
        with tempfile.TemporaryDirectory() as home:
            bin_dir = Path(home) / 'bin'
            bin_dir.mkdir()
            for name, body in (('curl', FAKE_CURL), ('git', FAKE_GIT), ('pb', FAKE_PB)):
                (bin_dir / name).write_text(body)
                (bin_dir / name).chmod(0o755)
            credentials = Path(home) / '.config' / 'paperboat' / 'credentials'
            (credentials / 'profiles').mkdir(parents=True)
            (credentials / 'secrets').mkdir()
            (credentials / 'profiles' / 'abcd.json').write_text(json.dumps({'access_secret_ref': 'ref1'}))
            (credentials / 'secrets' / 'ref1.secret').write_text('SESSIONTOKEN')
            env = {**os.environ, 'HOME': home, 'PATH': f'{bin_dir}:/usr/bin:/bin', 'FAKE_PASSWORD': PASSWORD,
                   'FAKE_SCOPED': scoped, 'FAKE_GRANT_HTTP': http, 'FAKE_LOG': f'{home}/log'}
            done = subprocess.run(['bash', '-s', '--', 'repo-id-1', OWN, OTHER], input=gh.GRANT_SCRIPT, text=True,
                                  capture_output=True, env=env, timeout=60)
            logged = {name: Path(f'{home}/log.{name}').read_text() if Path(f'{home}/log.{name}').exists() else ''
                      for name in ('url', 'auth')}
        return done, logged

    def test_a_scoped_credential_reads_its_repository_and_not_the_other(self):
        done, logged = self.run_script(scoped='1')
        self.assertEqual(done.returncode, 0, done.stderr)
        got = gh.read_grant_result(done.stdout)
        self.assertEqual((got['own'], got['capability']), ('0', 'repository_contents_read'))
        self.assertEqual(got['other'], '128')
        self.assertIn('Repository not found', got['other_err'])
        self.assertEqual(logged['url'].strip(), 'https://api.example.test/v1/config-repositories/repo-id-1/read-access')
        self.assertEqual(logged['auth'].strip(), 'Authorization: Bearer SESSIONTOKEN')

    def test_an_unscoped_credential_reads_the_other_repository_too(self):
        done, _ = self.run_script(scoped='0')
        got = gh.read_grant_result(done.stdout)
        self.assertEqual((got['own'], got['other']), ('0', '0'))

    def test_the_password_and_session_token_are_never_printed(self):
        for scoped in ('1', '0'):
            done, _ = self.run_script(scoped=scoped)
            self.assertNotIn(PASSWORD, done.stdout + done.stderr)
            self.assertNotIn('SESSIONTOKEN', done.stdout + done.stderr)

    def test_a_refused_grant_is_reported_not_guessed(self):
        done, _ = self.run_script(http='403')
        self.assertEqual(gh.read_grant_result(done.stdout), {'grant_http': '403'})

    def test_the_script_never_echoes_the_secrets_or_traces(self):
        text = gh.GRANT_SCRIPT
        self.assertNotIn('set -x', text)
        for variable in ('$pass', '${pass}', '$(cat "$secret")'):
            for line in text.splitlines():
                if variable in line:
                    self.assertFalse(line.lstrip().startswith(('echo', 'printf')), line)
        self.assertEqual(subprocess.run(['bash', '-n'], input=text, text=True, capture_output=True).returncode, 0)


class RecipeSmokeWrapper(unittest.TestCase):
    """The recipe checks the row wraps: receipt mapping, the build they are given, the order and the timeout."""

    def test_receipts_keep_the_last_json_line_of_each_check(self):
        output = ('noise\n{"check": "recipe-lifecycle", "status": "FAIL"}\n'
                  '{"check": "recipe-lifecycle", "status": "PASS"}\nnot json {\n{"status": "PASS"}\n')
        self.assertEqual(smoke_g34.receipts(output), {'recipe-lifecycle': {'check': 'recipe-lifecycle', 'status': 'PASS'}})

    def test_outcome_passes_only_a_PASS_receipt(self):
        found = {'recipe-lifecycle': {'check': 'recipe-lifecycle', 'status': 'PASS'},
                 'recipe-install:linux': {'check': 'recipe-install:linux', 'status': 'FAIL', 'detail': 'no machine'}}
        self.assertEqual(smoke_g34.outcome(found, 'recipe-lifecycle')['status'], 'PASS')
        with self.assertRaisesRegex(V.CheckFailed, 'recipe-install:linux FAIL: no machine'):
            smoke_g34.outcome(found, 'recipe-install:linux')
        with self.assertRaisesRegex(V.CheckFailed, 'printed no receipt'):
            smoke_g34.outcome(found, 'recipe-apply:container')

    def test_the_build_under_test_is_the_smoke_pb(self):
        with tempfile.TemporaryDirectory() as directory:
            (Path(directory) / 'pb-linux-amd64').write_bytes(b'pb')
            with mock.patch.object(smoke_g34.build, 'manifest', return_value=Path(directory) / 'manifest.json'):
                self.assertEqual(smoke_g34.environment()['SMOKE_FIXTURE_PB'], str(Path(directory) / 'pb-linux-amd64'))
            with tempfile.TemporaryDirectory() as empty, \
                    mock.patch.object(smoke_g34.build, 'manifest', return_value=Path(empty) / 'manifest.json'):
                with self.assertRaisesRegex(V.SetupError, 'no linux/amd64 pb'):
                    smoke_g34.environment()

    def test_run_maps_the_smoke_output_and_redacts_it(self):
        done = types.SimpleNamespace(returncode=1, stdout='{"check": "recipe-lifecycle", "status": "PASS"}\n',
                                     stderr=f'leaked {PASSWORD}')
        with mock.patch.object(smoke_g34.subprocess, 'run', return_value=done) as run, \
                mock.patch.object(smoke_g34, 'environment', return_value={}):
            code, found, tail = smoke_g34.run(FakeT())
        self.assertEqual((code, sorted(found)), (1, ['recipe-lifecycle']))
        self.assertNotIn(PASSWORD, tail)
        self.assertEqual(run.call_args.args[0][-1], ','.join(smoke_g34.RECIPE_CHECKS))

    def test_a_smoke_run_over_its_bound_is_a_setup_failure(self):
        with mock.patch.object(smoke_g34.subprocess, 'run', side_effect=subprocess.TimeoutExpired('recipe_checks.py', 1)), \
                mock.patch.object(smoke_g34, 'environment', return_value={}):
            with self.assertRaisesRegex(V.SetupError, 'ran over'):
                smoke_g34.run(FakeT())

    def test_destructive_checks_run_last(self):
        self.assertEqual(smoke_g34.RECIPE_CHECKS[-1], 'recipe-install:container')
        self.assertEqual(smoke_g34.RECIPE_CHECKS[0], 'recipe-lifecycle')
        self.assertLess(smoke_g34.SECONDS, meta.load('G-34').timeout)


if __name__ == '__main__':
    unittest.main()
