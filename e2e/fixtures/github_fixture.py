"""G-34: the GitHub-connected fixture account and its private config repository.

A throwaway account has no GitHub connection (connecting needs a person's GitHub sign-in), so G-34 uses the operator account,
which has one. Its console session never leaves the controller except as a copy on the cell's own browser runner, from which
a 1-day API token is minted; the creator machine signs in with that token. The repository is written through git over HTTPS
with the controller's own `gh` credential helper (never printed, no REST quota); the files it carries are plaintext (config
sync's format is `paperboat-config-plaintext-v1`)."""
import json
import os
import re
import shlex
import subprocess
import tempfile
import urllib.error
import urllib.parse
import urllib.request

from e2e.core import config, verdict as V

GIT_ENV = {'GIT_TERMINAL_PROMPT': '0', 'GH_PROMPT_DISABLED': '1', 'GIT_CONFIG_NOSYSTEM': '1'}
GIT = ['git', '-c', 'credential.helper=', '-c', 'credential.helper=!gh auth git-credential',
       '-c', 'user.email=golden@invalid.example', '-c', 'user.name=golden', '-c', 'commit.gpgsign=false']
SLUG = re.compile(r'[A-Za-z0-9._-]{1,100}/[A-Za-z0-9._-]{1,100}')
PUSH_ATTEMPTS = 5


def repo_slug():
    """owner/name of the fixture's config repository on GitHub. The owner is the GitHub login that owns the other private
    repository: the connected one is named in Paperboat by a login that may since have been renamed."""
    explicit = os.environ.get('E2E_GITHUB_CONFIG_SLUG')
    slug = explicit or f'{config.github_other_repo().split("/")[0]}/{config.github_config_repo()}'
    if not SLUG.fullmatch(slug):
        raise V.SetupError('E2E_GITHUB_CONFIG_SLUG is owner/name')
    return slug


def https_url(slug):
    return f'https://github.com/{slug}.git'


def stage_state(host):
    """A private copy of the fixture's console session on the cell's browser runner; its path there."""
    source = config.github_fixture_state()
    try:
        data = source.read_bytes()
    except OSError as problem:
        raise V.SetupError(f'the GitHub fixture session is not readable: {type(problem).__name__}') from None
    path = f'{host.root}/accounts/github-fixture-state.json'
    host.must(f'umask 077; cat > {shlex.quote(path)}', 'stage the fixture session', input=data)
    return path


def mint_token(t, host, name):
    """A 1-day personal-workspace API token of the fixture account, registered as a secret first."""
    state = stage_state(host)
    answer = host.node('github_fixture_token', args={'name': name}, state=state, timeout=180)
    return t.secret(answer['secret'])


class Repository:
    """The fixture's config repository, edited through a throwaway clone on the controller."""

    def __init__(self, t, slug=None, run=None):
        self.t, self.slug = t, slug or repo_slug()
        self._run = run or self._subprocess
        self.directory = tempfile.mkdtemp(prefix='pbe2e-g34-')
        os.chmod(self.directory, 0o700)
        self.cloned = False
        t.cleanup(self.forget, 'the clone of the config repository on the controller')

    def _subprocess(self, argv, cwd=None):
        done = subprocess.run(argv, cwd=cwd, capture_output=True, text=True, timeout=180, stdin=subprocess.DEVNULL,
                              env={**os.environ, **GIT_ENV}, check=False)
        return done.returncode, done.stdout, done.stderr

    def git(self, *args, check=True):
        code, out, err = self._run([*GIT, *args], self.directory)
        if check and code:
            raise V.SetupError(f'git {args[0]} on the config repository failed (exit {code}): '
                               f'{self.t.redact((err or out).strip()[-300:])}')
        return code, out

    def clone(self):
        if not self.cloned:
            code, _, err = self._run([*GIT, 'clone', '--quiet', '--depth', '1', https_url(self.slug), self.directory])
            if code:
                raise V.SetupError(f'cannot clone the fixture config repository (exit {code}): '
                                   f'{self.t.redact(err.strip()[-300:])}')
            self.cloned = True

    def head(self):
        self.git('fetch', '--quiet', 'origin')
        return self.git('rev-parse', 'origin/HEAD')[1].strip()

    def put(self, path, content, message):
        """Commit `path` with `content` on the default branch and push, asking again after a lost race (the three copies
        of the cell write the same repository). Returns the new commit."""
        self.clone()
        for attempt in range(PUSH_ATTEMPTS):
            self.git('fetch', '--quiet', 'origin')
            self.git('reset', '--quiet', '--hard', 'origin/HEAD')
            target = os.path.join(self.directory, path)
            os.makedirs(os.path.dirname(target), exist_ok=True)
            with open(target, 'w', encoding='utf-8') as handle:
                handle.write(content)
            self.git('add', '--', path)
            self.git('commit', '--quiet', '--allow-empty', '-m', message)
            code, _ = self.git('push', '--quiet', 'origin', 'HEAD:' + self.branch(), check=False)
            if code == 0:
                return self.git('rev-parse', 'HEAD')[1].strip()
        raise V.SetupError(f'the push to the config repository lost the race {PUSH_ATTEMPTS} times')

    def branch(self):
        out = self.git('symbolic-ref', '--short', 'refs/remotes/origin/HEAD')[1].strip()
        return out.split('/', 1)[1]

    def remove(self, path, message):
        """Delete `path` and push; False when it was not there. Used by cleanup, so it never raises."""
        try:
            self.clone()
            for attempt in range(PUSH_ATTEMPTS):
                self.git('fetch', '--quiet', 'origin')
                self.git('reset', '--quiet', '--hard', 'origin/HEAD')
                if not os.path.exists(os.path.join(self.directory, path)):
                    return False
                self.git('rm', '--quiet', '--', path)
                self.git('commit', '--quiet', '-m', message)
                if self.git('push', '--quiet', 'origin', 'HEAD:' + self.branch(), check=False)[0] == 0:
                    return True
        except V.SetupError:
            return False
        return False

    def forget(self):
        subprocess.run(['rm', '-rf', self.directory], check=False, timeout=60)


THROWAWAY_PREFIX = 'e2e-p09-'  # the only repositories this harness may delete


class Throwaway:
    """P-09: a private repository `<owner>/e2e-p09-<run>` of the fixture's GitHub account, made and deleted with gh (the
    controller's own login, never printed). Deleting refuses any name without the prefix: no real repository is touched."""

    def __init__(self, t, name, run=None, owner=None):
        if not (name.startswith(THROWAWAY_PREFIX) and SLUG.fullmatch(f'o/{name}')):
            raise V.SetupError(f'{name!r} is not a throwaway repository name ({THROWAWAY_PREFIX}<run>)')
        self.t, self.name, self._run = t, name, run or self._gh
        self.slug = f'{owner or repo_slug().split("/")[0]}/{name}'

    @staticmethod
    def _gh(argv):
        done = subprocess.run(['gh', *argv], capture_output=True, text=True, timeout=120, stdin=subprocess.DEVNULL,
                              env={**os.environ, **GIT_ENV}, check=False)
        return done.returncode, done.stdout, done.stderr

    def create(self):
        """Makes the repository (with a first commit: the config sync needs a branch) -> its numeric GitHub id."""
        code, out, err = self._run(['api', '-X', 'POST', 'user/repos', '-f', f'name={self.name}', '-F', 'private=true',
                                    '-F', 'auto_init=true', '--jq', '.full_name + " " + (.id|tostring)'])
        found = out.split()
        if code or len(found) != 2 or found[0] != self.slug:
            self.delete()
            raise V.SetupError(f'cannot create the throwaway repository {self.slug} (exit {code}): '
                               f'{self.t.redact((err or out).strip()[-300:])}')
        return found[1]

    def delete(self):
        """Cleanup; True when it is gone (also when it already was). Never raises."""
        try:
            code, out, err = self._run(['api', '-X', 'DELETE', f'repos/{self.slug}'])
        except (OSError, subprocess.TimeoutExpired):
            return False
        return code == 0 or 'Not Found' in out + err or '404' in err


def api(token, method, path, body=None, opener=urllib.request.urlopen):
    """One Paperboat API call with an API token from the controller -> (HTTP status, the response's data or its error)."""
    request = urllib.request.Request(config.api_url() + path, method=method, headers={
        'Authorization': f'Bearer {token}', 'Content-Type': 'application/json', 'User-Agent': 'paperboat-e2e'},
        data=None if body is None else json.dumps(body).encode())
    try:
        with opener(request, timeout=60) as response:
            status, raw = response.status, response.read()
    except urllib.error.HTTPError as problem:
        status, raw = problem.code, problem.read()
    try:
        value = json.loads(raw or b'{}')
    except ValueError:
        value = {}
    return status, value.get('data', value.get('error', value)) if isinstance(value, dict) else value


def connect_candidate(token, external_id, slug, opener=urllib.request.urlopen):
    """Connects the GitHub repository with this numeric id to the account -> the Paperboat repository id, or None while
    GitHub does not list it among the candidates yet (the account's repository inventory lags a new repository)."""
    cursor = ''
    for _ in range(20):
        status, data = api(token, 'GET', '/v1/config-repositories/candidates?limit=100' + (f'&cursor={urllib.parse.quote(cursor)}' if cursor else ''), opener=opener)
        if status != 200:
            raise V.SetupError(f'listing the config repository candidates: HTTP {status} {data}')
        for item in data.get('items') or []:
            if str(item.get('external_id')) == str(external_id):
                status, made = api(token, 'POST', '/v1/config-repositories', opener=opener, body={
                    'provider': item.get('provider') or 'github', 'external_ref': str(external_id), 'display_name': slug})
                if status != 201:
                    raise V.SetupError(f'connecting {slug}: HTTP {status} {made}')
                return made['id']
        cursor = data.get('next_cursor') or ''
        if not cursor:
            return None
    return None


def disconnect_repository(token, repository_id, opener=urllib.request.urlopen):
    """Cleanup: removes the repository from the account (already gone counts); True when it is gone."""
    status, _ = api(token, 'DELETE', f'/v1/config-repositories/{repository_id}', opener=opener)
    return status in (204, 404)


# The recipe machine asks the server for the repository read grant with its own session (the same call `pb config sync
# validate` makes), then reads two repositories with it through git: the one its recipe names, and another private one of the
# same GitHub account. The password lives only in shell variables and a 0600 file; the script prints exit codes, one scrubbed
# line of git's own refusal, and the grant's capability. $1 repository id, $2 URL of the recipe's repository, $3 URL of the
# other repository.
GRANT_SCRIPT = r'''
set -u
umask 077
command -v curl >/dev/null 2>&1 || { echo "RESULT missing=curl"; exit 0; }
command -v git >/dev/null 2>&1 || { echo "RESULT missing=git"; exit 0; }
pb=pb; command -v pb >/dev/null 2>&1 || pb=/usr/local/bin/pb
"$pb" config sync validate --json >/dev/null 2>&1
server=$("$pb" config show --json 2>/dev/null | sed -n 's/.*"server_url" *: *"\([^"]*\)".*/\1/p' | head -n 1)
profile=$(ls -t "$HOME/.config/paperboat/credentials/profiles/"*.json 2>/dev/null | head -n 1)
ref=$(sed -n 's/.*"access_secret_ref" *: *"\([^"]*\)".*/\1/p' "$profile" 2>/dev/null | head -n 1)
secret="$HOME/.config/paperboat/credentials/secrets/$ref.secret"
[ -n "$server" ] && [ -n "$ref" ] && [ -r "$secret" ] || { echo "RESULT no_session server=${server:+set} ref=${ref:+set}"; exit 0; }
work=$(mktemp -d); trap 'rm -rf "$work"' EXIT
code=$(curl -sS -o "$work/grant" -w '%{http_code}' -X POST "$server/v1/config-repositories/$1/read-access" \
  -H "Authorization: Bearer $(cat "$secret")" -H 'Content-Type: application/json' -d '{"url":""}' 2>"$work/curl.err")
if [ "$code" != 200 ]; then echo "RESULT grant_http=$code"; exit 0; fi
user=$(sed -n 's/.*"username" *: *"\([^"]*\)".*/\1/p' "$work/grant" | head -n 1)
pass=$(sed -n 's/.*"password" *: *"\([^"]*\)".*/\1/p' "$work/grant" | head -n 1)
capability=$(sed -n 's/.*"capability" *: *"\([^"]*\)".*/\1/p' "$work/grant" | head -n 1)
[ -n "$user" ] && [ -n "$pass" ] || { echo "RESULT grant_empty"; exit 0; }
printf '#!/bin/sh\ncase "$1" in Username*) printf %%s "$PBE2E_USER";; *) printf %%s "$PBE2E_PASS";; esac\n' > "$work/askpass"
chmod 700 "$work/askpass"
read_repo() {
  PBE2E_USER="$user" PBE2E_PASS="$pass" GIT_ASKPASS="$work/askpass" GIT_TERMINAL_PROMPT=0 \
    git -c credential.helper= ls-remote --exit-code "$1" HEAD >"$work/out" 2>"$work/err"
  echo $?
}
own=$(read_repo "$2"); own_err=$(head -n 1 "$work/err" | cut -c1-160)
other=$(read_repo "$3"); other_err=$(head -n 1 "$work/err" | cut -c1-160)
echo "RESULT capability=$capability own=$own other=$other other_err=$other_err own_err=$own_err"
'''
RESULT = re.compile(r'RESULT (.*)')


def read_grant_result(output):
    """{key: value} of the script's RESULT line; ValueError when it printed none."""
    found = RESULT.findall(output)
    if not found:
        raise ValueError('the grant script printed no RESULT line')
    line = found[-1]
    values = {}
    for key, rest in re.findall(r'(\w+)=((?:(?! \w+=).)*)', line):
        values[key] = rest
    return values
