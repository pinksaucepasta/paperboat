"""G-34 (recipe machine pulls the account's private GitHub config repository; its credential reads no other): the pure
parts, the repository writer with a fake git, and the machine-side grant script run for real against fake curl, git and pb."""
import io
import json
import os
import stat
import subprocess
import tempfile
import types
import unittest
import urllib.error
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
        self.assertEqual(len(test.asserts), 10)  # the six private-repository asserts, the gone repository, then the three recipe smoke asserts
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


class FakeOpener:
    """urlopen: answers (status, body) by "METHOD path" in order; records the requests."""

    def __init__(self, answers):
        self.answers, self.seen = list(answers), []

    def __call__(self, request, timeout=None):
        self.seen.append((request.get_method(), request.full_url.split('example.test', 1)[1], request.data,
                          request.get_header('Authorization')))
        status, body = self.answers.pop(0)
        data = json.dumps(body).encode()
        if status >= 400:
            raise urllib.error.HTTPError(request.full_url, status, 'x', {}, io.BytesIO(data))
        return types.SimpleNamespace(status=status, read=lambda: data, __enter__=None)


class Opened:
    def __init__(self, answer):
        self.answer = answer

    def __enter__(self):
        return self.answer

    def __exit__(self, *exc):
        return False


def opener(answers):
    fake = FakeOpener(answers)

    def call(request, timeout=None):
        got = fake(request, timeout)
        return Opened(got)

    call.seen = fake.seen
    return call


class ThrowawayRepository(unittest.TestCase):
    def gh_run(self, code=0, out='owner/e2e-p09-x 4242\n', err=''):
        calls = []

        def run(argv):
            calls.append(argv)
            return code, out, err
        run.calls = calls
        return run

    def test_only_a_prefixed_name_can_be_made_or_deleted(self):
        for name in ('paperboat-config', 'e2e-p08-x', '', 'e2e-p09-a b'):
            with self.assertRaises(V.SetupError):
                gh.Throwaway(FakeT(), name, run=self.gh_run(), owner='owner')

    def test_create_makes_a_private_repository_and_returns_its_id(self):
        run = self.gh_run()
        repo = gh.Throwaway(FakeT(), 'e2e-p09-x', run=run, owner='owner')
        self.assertEqual(repo.create(), '4242')
        self.assertIn('private=true', run.calls[0])
        self.assertIn('name=e2e-p09-x', run.calls[0])

    def test_a_repository_made_under_another_owner_is_deleted_and_refused(self):
        run = self.gh_run(out='someone-else/e2e-p09-x 7\n')
        repo = gh.Throwaway(FakeT(), 'e2e-p09-x', run=run, owner='owner')
        with self.assertRaises(V.SetupError):
            repo.create()
        self.assertEqual(run.calls[-1][:3], ['api', '-X', 'DELETE'])

    def test_delete_is_quiet_when_it_is_gone_and_false_when_it_cannot(self):
        repo = gh.Throwaway(FakeT(), 'e2e-p09-x', run=self.gh_run(1, '', 'gh: Not Found (HTTP 404)'), owner='owner')
        self.assertTrue(repo.delete())
        repo = gh.Throwaway(FakeT(), 'e2e-p09-x', run=self.gh_run(1, '', 'gh: Must have admin rights (HTTP 403)'), owner='owner')
        self.assertFalse(repo.delete())
        self.assertEqual(self.gh_run().calls, [])


class ConnectCandidate(unittest.TestCase):
    def setUp(self):
        patch = mock.patch.object(config, 'api_url', return_value='https://api.example.test')
        patch.start()
        self.addCleanup(patch.stop)

    def test_the_candidate_with_the_id_is_connected_after_paging(self):
        call = opener([(200, {'data': {'items': [{'external_id': '1', 'provider': 'github'}], 'next_cursor': 'c2'}}),
                       (200, {'data': {'items': [{'external_id': '42', 'provider': 'github'}], 'next_cursor': ''}}),
                       (201, {'data': {'id': 'repo_new'}})])
        self.assertEqual(gh.connect_candidate('TOKEN', '42', 'owner/e2e-p09-x', opener=call), 'repo_new')
        self.assertEqual([seen[:2] for seen in call.seen], [
            ('GET', '/v1/config-repositories/candidates?limit=100'),
            ('GET', '/v1/config-repositories/candidates?limit=100&cursor=c2'),
            ('POST', '/v1/config-repositories')])
        self.assertEqual(json.loads(call.seen[2][2]), {'provider': 'github', 'external_ref': '42', 'display_name': 'owner/e2e-p09-x'})
        self.assertEqual(call.seen[2][3], 'Bearer TOKEN')

    def test_a_repository_the_account_does_not_list_yet_is_none(self):
        call = opener([(200, {'data': {'items': [{'external_id': '1'}], 'next_cursor': None}})])
        self.assertIsNone(gh.connect_candidate('TOKEN', '42', 'o/x', opener=call))

    def test_a_refusal_is_a_setup_failure(self):
        with self.assertRaises(V.SetupError):
            gh.connect_candidate('TOKEN', '42', 'o/x', opener=opener([(403, {'error': {'code': 'insufficient_scope'}})]))

    def test_disconnect_counts_gone_as_done(self):
        self.assertTrue(gh.disconnect_repository('T', 'r', opener=opener([(204, {})])))
        self.assertTrue(gh.disconnect_repository('T', 'r', opener=opener([(404, {})])))
        self.assertFalse(gh.disconnect_repository('T', 'r', opener=opener([(500, {})])))


class UnreachableLog(unittest.TestCase):
    LINE = ('time=2026-12-08T17:10:28.402Z level=INFO msg=http_request method=POST path=%s status=%s '
            'claimed_machine_id=%s credential_hash=[redacted] client=paperboat/x code=%s')

    def test_only_the_machines_409_repository_unreachable_on_repository_access_counts(self):
        log = '\n'.join([self.LINE % ('/v1/config/repository-access', 409, 'm1', 'repository_unreachable')] * 2 + [
            self.LINE % ('/v1/config/repository-access', 409, 'm2', 'repository_unreachable'),
            self.LINE % ('/v1/config/repository-access', 503, 'm1', 'access_uncertain'),
            self.LINE % ('/v1/config/repository-access', 409, 'm1', 'operation_conflict'),
            self.LINE % ('/v1/config/credentials', 409, 'm1', 'repository_unreachable'), 'noise'])
        self.assertEqual(smoke_g34.unreachable_409s(log, ['m1']), 2)
        self.assertEqual(smoke_g34.unreachable_409s(log, ['m1', 'm2']), 3)
        self.assertEqual(smoke_g34.unreachable_409s('', ['m1']), 0)


class World:
    """The machine, the account's repositories and the server's log as the fixture sees them."""

    def __init__(self, fixture='repo_fixture', throw='owner/e2e-p09-x-x'):
        self.fixture, self.throw = fixture, throw
        self.files = {'/m/cfg': '// recipe\n' + json.dumps({'version': 1, 'pull': {'repository': fixture}, 'paths': {}})}
        self.pull, self.deleted, self.applied, self.answers = fixture, False, [], 1
        self.validate_text = g34.GONE_MESSAGE
        self.status_text = 'm1 error\n  ' + g34.GONE_STATUS_LINE + '\n'
        self.error = {'state': 'error', 'error_code': 'repository_unreachable', 'recovery_actions': list(g34.GONE_ACTIONS)}
        self.broken_state = False

    def state(self):
        if self.pull == self.throw and self.deleted and not self.broken_state:
            return {'alias': 'm1', **self.error}
        return {'alias': 'm1', 'state': 'healthy'}


def result(code=0, out='', err=''):
    return types.SimpleNamespace(code=code, stdout=out, stderr=err)


class Target:
    def __init__(self, world):
        self.world = world

    def pb(self, *args, timeout=None, input=None, env=None):
        w = self.world
        if args[:3] == ('config', 'sync', 'path'):
            return result(out=json.dumps({'path': '/m/cfg'}))
        if args[:3] == ('config', 'sync', 'apply'):
            w.pull = json.loads(w.files['/m/cfg'].split('\n', 1)[1])['pull']['repository']
            w.applied.append(w.pull)
            return result(out='{}')
        if args[:3] == ('config', 'sync', 'validate'):
            return result(1, '', w.validate_text)
        raise AssertionError(args)

    def exists(self, path):
        return path in self.world.files

    def read(self, path):
        return self.world.files[path].encode()

    def write(self, path, data):
        self.world.files[path] = '// recipe\n' + data.decode()


class Creator:
    def __init__(self, world):
        self.world = world

    def pb(self, *args, timeout=None, input=None, env=None):
        w = self.world
        if args[:2] == ('machine', 'list'):
            return result(out=json.dumps({'machines': [{'alias': 'm1', 'id': 'machine_1'}]}))
        if args[:2] == ('config', 'status') and '--json' in args:
            return result(out=json.dumps({'environments': [w.state()]}))
        if args[:2] == ('config', 'status'):
            return result(out=w.status_text)
        raise AssertionError(args)


class RowT(FakeT):
    """The cell's context: LIFO cleanups, wait_until that retries a few times without sleeping, recorded pauses."""

    def __init__(self, world, quiet_answers=(1, 1)):
        super().__init__()
        self.world, self.pauses, self.logged, self.started = world, [], [], 1.0
        self.counts = list(quiet_answers)

    def log(self, text):
        self.logged.append(text)

    def note(self, key, value):
        self.notes[key] = value

    def unique(self, prefix):
        return f'{prefix}-x'

    def pause(self, seconds, why):
        self.pauses.append(seconds)

    def check(self, condition, message):
        if not condition:
            raise V.CheckFailed(message)

    def equal(self, got, want, what):
        self.check(got == want, f'{what}: got {got!r}, want {want!r}')

    def wait_until(self, probe, timeout, what, interval=1.0, error=V.CheckFailed):
        last = ''
        for _ in range(3):
            try:
                value = probe()
                if value:
                    return value
            except AssertionError as problem:
                last = str(problem)
        raise error(f'not within {timeout}s: {what}; last: {last}')

    def run_cleanups(self):
        errors = []
        while self.cleanups:
            action, label = self.cleanups.pop()
            try:
                action()
            except Exception as problem:  # as the cell's runner: one failing cleanup does not stop the others
                errors.append((label, problem))
        return errors


class RepositoryGone(unittest.TestCase):
    def setUp(self):
        self.build(World())
        patches = [mock.patch.object(gh, 'connect_candidate', side_effect=lambda *args: self.world.throw),
                   mock.patch.object(gh, 'disconnect_repository', side_effect=lambda token, rid: self.disconnected.append(rid) or True),
                   mock.patch.object(smoke_g34, 'unreachable_answers', side_effect=self.answers)]
        for patch in patches:
            patch.start()
            self.addCleanup(patch.stop)

    def build(self, world):
        self.world, self.t = world, RowT(world)
        self.target, self.creator = Target(world), Creator(world)
        self.gh_calls, self.disconnected = [], []

        def gh_run(argv):
            self.gh_calls.append(argv)
            if argv[:3] == ['api', '-X', 'POST']:
                return 0, 'owner/e2e-p09-x-x 4242\n', ''
            self.world.deleted = True
            return 0, '', ''

        self.throwaway = gh.Throwaway(self.t, 'e2e-p09-x-x', run=gh_run, owner='owner')

    def answers(self, t, ids):
        self.assertEqual(ids, ['machine_1'])
        return self.t.counts.pop(0), None

    def run_row(self):
        gone = g34.gone_fixture(self.t, self.creator, self.target, 'TOKEN', self.world.fixture, self.throwaway)
        g34.repository_gone(self.t, self.creator, self.target, 'm1', 'TOKEN', self.world.fixture, gone,
                            lambda: g34.machine_state(json.loads(self.creator.pb('config', 'status', '--json').stdout), 'm1'))
        return gone

    def test_a_deleted_repository_is_final_named_and_recovered(self):
        self.run_row()
        self.assertEqual(self.world.applied, [self.world.throw, self.world.fixture])
        self.assertEqual(self.t.pauses, [g34.SETTLE_SECONDS, g34.QUIET_SECONDS])
        self.assertEqual(self.t.notes['p09_409s'], '1 then 1')
        self.assertEqual(self.t.run_cleanups(), [])
        self.assertEqual(self.disconnected, [self.world.throw])  # disconnected, then deleted; no second apply
        self.assertEqual(self.world.applied, [self.world.throw, self.world.fixture])
        self.assertEqual([call[:3] for call in self.gh_calls], [['api', '-X', 'POST'], ['api', '-X', 'DELETE'],
                                                                 ['api', '-X', 'DELETE']])

    def test_the_exact_texts_are_the_consoles(self):
        self.assertEqual(g34.GONE_MESSAGE, 'The config repository is gone, or GitHub no longer gives Paperboat access to it. '
                         'Reconnect GitHub in the console, or choose another repository with '
                         '`pb config sync apply --repository <repository>`.')
        self.assertEqual(g34.GONE_STATUS_LINE, 'Reconnect GitHub in the console, or choose another repository with '
                         'pb config sync apply --repository.')
        self.assertEqual(g34.GONE_ACTIONS, ['reconnect_github', 'choose_repository'])
        for what, attribute in (('validate', 'validate_text'), ('status', 'status_text')):
            with self.subTest(what):
                world = World()
                setattr(world, attribute, 'Something else went wrong.')
                self.build(world)
                with self.assertRaisesRegex(V.CheckFailed, 'does not name the way out'):
                    self.run_row()
                self.assertEqual(self.t.run_cleanups(), [])

    def test_a_retry_loop_fails_the_quiet_minute(self):
        self.t.counts = [1, 2]
        with self.assertRaisesRegex(V.CheckFailed, 'retry loop'):
            self.run_row()

    def test_a_state_that_changes_in_the_quiet_minute_fails(self):
        status = g34.machine_state
        calls = []

        def changing(payload, alias):
            value = status(payload, alias)
            calls.append(value)
            if len(calls) > 1:  # the first read sees the unreachable state; the one after the quiet minute does not
                return {**value, 'error_code': 'repository_unavailable', 'state': 'offline'}
            return value

        with mock.patch.object(g34, 'machine_state', side_effect=changing):
            with self.assertRaisesRegex(V.CheckFailed, 'a minute later'):
                self.run_row()

    def test_the_server_never_answering_409_fails_when_its_log_is_readable(self):
        self.t.counts = [0, 0]
        with self.assertRaisesRegex(V.CheckFailed, 'never answered'):
            self.run_row()

    def test_an_unreadable_log_is_noted_not_failed(self):
        with mock.patch.object(smoke_g34, 'unreachable_answers', return_value=(None, 'exit 1: no node')):
            self.run_row()
        self.assertIn('p09_409s_not_checked', self.t.notes)

    def test_cleanup_runs_after_a_failure_and_puts_the_machine_back(self):
        self.world.broken_state = True  # the machine never reports the unreachable state
        with self.assertRaisesRegex(V.CheckFailed, 'repository_unreachable'):
            self.run_row()
        self.assertEqual(self.world.pull, self.world.throw)
        self.assertEqual(self.t.run_cleanups(), [])
        self.assertEqual(self.world.pull, self.world.fixture)  # restored first
        self.assertEqual(self.disconnected, [self.world.throw])
        self.assertEqual(self.gh_calls[-1][:3], ['api', '-X', 'DELETE'])

    def test_cleanup_still_deletes_when_restoring_the_machine_fails(self):
        self.world.broken_state = True
        with self.assertRaises(V.CheckFailed):
            self.run_row()
        with mock.patch.object(g34, 'point_machine_at', side_effect=V.CheckFailed('apply failed')):
            problems = self.t.run_cleanups()
        self.assertEqual([label for label, _ in problems], ['the machine pulling the fixture repository again'])
        self.assertEqual(self.disconnected, [self.world.throw])
        self.assertEqual(self.gh_calls[-1][:3], ['api', '-X', 'DELETE'])

    def test_a_setup_that_cannot_connect_still_deletes_the_repository(self):
        with mock.patch.object(gh, 'connect_candidate', return_value=None), \
                mock.patch.object(g34, 'CANDIDATE_BOUND', 1):
            with self.assertRaises(V.SetupError):
                g34.gone_fixture(self.t, self.creator, self.target, 'TOKEN', self.world.fixture, self.throwaway)
        self.assertEqual(self.t.run_cleanups(), [])
        self.assertEqual(self.gh_calls[-1][:3], ['api', '-X', 'DELETE'])
        self.assertEqual(self.disconnected, [])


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
