"""The build under test: one per origin/main SHA, built on a pool runner or an own build host (never on the
controller) with tools/device-smoke/build_devices.py, cached under ~/e2e-builds/<sha>/ and reused by every cell and
later run.

E2E_BUILD_HOST (comma list of pbvm2, hermes; unset: none) names own hosts to build on, so a build does not wait for a
pool runner. The first one the runner tool lets us take and that has Go and 5 GB free is used, else a pool runner.
These hosts run live pb installs and other lanes' work, so they are for building only: BuildHost below is not an
SshHost, is never claimed as golden (platforms/guard.py keeps refusing both names), and only build_on() gets one. All
it creates and removes there is its own ~/e2e-build-<sha>[-sabotage]-<pid> directory; its Go cache,
~/.cache/e2e-go-build, stays for the next build."""
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import tempfile
import time

from e2e.core import config, platforms as P, verdict as V
from e2e.fixtures import broken_candidate, pool
from e2e.platforms import guard
from e2e.platforms.base import Result
from e2e.platforms.ssh import OPTIONS

CACHE = Path(os.environ.get('E2E_BUILD_CACHE') or Path.home() / 'e2e-builds')
DSN_FILE = Path(os.environ.get('PB_DEV_SENTRY_DSN_FILE') or '~/.config/paperboat-dev/glitchtip-dsn-go').expanduser()
BINARIES = ('pb-linux-amd64', 'pb-linux-arm64', 'pb-darwin-arm64', 'pb-windows-amd64.exe')
RELEASE_REPO = os.environ.get('E2E_RELEASE_REPO', 'pinksaucepasta/paperboat')
BUILD_SECONDS = 1500
BUILD_HOSTS = ('pbvm2', 'hermes')  # the only names E2E_BUILD_HOST takes
BUILD_HOST_MINUTES = 40
BUILD_HOST_FREE_KB = 5 * 1024 * 1024
GO_PATH = ('for d in "$HOME"/hostedtoolcache/go/1.27.*/*/bin /opt/hostedtoolcache/go/1.27.*/*/bin '
           '"$HOME"/.local/go1.27*/bin; do [ -d "$d" ] && PATH=$d:$PATH; done; export PATH GOTOOLCHAIN=local; ')
# On a build host: a Go cache of our own, kept between builds. The shared one there can hold other users' entries.
OWN_GO_CACHE = 'export GOCACHE="$HOME/.cache/e2e-go-build"; '


def git(*arguments, check=True, timeout=300):
    done = subprocess.run(['git', '-C', str(config.REPO), *arguments], capture_output=True, text=True, timeout=timeout,
                          check=False, stdin=subprocess.DEVNULL)
    if check and done.returncode:
        raise V.SetupError(f'git {" ".join(arguments)} failed: {done.stderr[-600:]}')
    return done


def origin_main():
    git('fetch', '--quiet', 'origin', 'main')
    return git('rev-parse', 'refs/remotes/origin/main').stdout.strip()


def candidate_branch():
    """E2E_BUILD_REF as a plain branch name, or '' when unset. It goes into a git command line and a refspec, so only
    letters, digits, . _ - and / are taken, starting with a letter or digit: never an option, a second ref, a pattern or
    a revision expression."""
    branch = os.environ.get('E2E_BUILD_REF', '')
    if branch and not (len(branch) <= 200 and re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)*', branch)
                       and '..' not in branch and not any(part.endswith(('.', '.lock')) for part in branch.split('/'))
                       and not branch.startswith('refs/')):
        raise V.SetupError(f'E2E_BUILD_REF {branch[:60]!r} is not a plain branch name of origin')
    return branch


def target_commit():
    """The commit under test: origin/main, or E2E_BUILD_SHA to pin a frozen commit, which must be on origin/main.
    E2E_BUILD_REF names one origin branch (a release candidate that main will fast-forward to) it may be on instead."""
    latest = origin_main()
    pinned = os.environ.get('E2E_BUILD_SHA', '').strip()
    if not pinned:
        return latest
    branch = candidate_branch()

    def resolved():
        return git('rev-parse', '--verify', '--quiet', f'{pinned}^{{commit}}', check=False).stdout.strip()

    def on(commit, tip):
        return commit and not git('merge-base', '--is-ancestor', commit, tip, check=False).returncode
    commit = resolved()
    if on(commit, latest):
        return commit
    if branch:
        # fetched first: a controller that has not seen the candidate yet does not know the commit either
        tracking = f'refs/remotes/origin/{branch}'
        git('fetch', '--quiet', 'origin', f'+refs/heads/{branch}:{tracking}')
        commit = resolved()
        if on(commit, tracking):
            return commit
    raise V.SetupError(f'E2E_BUILD_SHA {pinned[:40]!r} is not a commit on origin/main'
                       + (f' or on origin/{branch}' if branch else ''))


def digest(path):
    value = hashlib.sha256()
    with open(path, 'rb') as source:
        while block := source.read(1 << 20):
            value.update(block)
    return value.hexdigest()


def verify(path, commit, sabotage=''):
    """The manifest at `path` if it is the complete, intact build of `commit`; SetupError otherwise. A sabotaged build
    (broken_candidate.py) only passes when asked for by name, so it can never be taken for the build under test."""
    path = Path(path)
    try:
        data = json.loads(path.read_text())
        artifacts = data['artifacts']
    except (OSError, ValueError, KeyError) as problem:
        raise V.SetupError(f'not a build manifest: {path}: {problem}') from None
    if data.get('commit') != commit:
        raise V.SetupError(f'{path} is the build of {str(data.get("commit"))[:12]}, not of the commit under test {commit[:12]}')
    if data.get('sabotage', '') != sabotage:
        raise V.SetupError(f'{path} is {data.get("sabotage") or "not"} sabotaged; wanted {sabotage or "the build under test"}')
    for name in BINARIES:
        binary = path.parent / name
        if name not in artifacts or not binary.is_file() or digest(binary) != artifacts[name]['sha256']:
            raise V.SetupError(f'{path}: {name} is missing or does not match the manifest')
    return data


def cache_of(commit, sabotage=''):
    return CACHE / commit / f'sabotage-{sabotage}' if sabotage else CACHE / commit


def cached(commit, sabotage=''):
    for path in sorted(cache_of(commit, sabotage).glob('dev-*/manifest.json')):
        try:
            verify(path, commit, sabotage)
            return path
        except V.SetupError:
            continue
    return None


def ensure(run_dir, platforms, manifest_path=None):
    """The manifest of the build under test. `platforms` are the cells' platforms: a web-only run needs no pb."""
    run_dir = Path(run_dir)
    commit = target_commit()
    if manifest_path:
        verify(manifest_path, commit)
        return Path(manifest_path).resolve()
    if set(platforms) <= {P.WEB}:
        marker = run_dir / 'no-build.json'
        marker.write_text(json.dumps({'commit': commit, 'version': '', 'artifacts': {}}))
        return marker
    CACHE.mkdir(parents=True, exist_ok=True)
    with open(CACHE / f'.lock-{commit}', 'w') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)  # parallel runs build once
        return cached(commit) or build(commit)


def broken_name():
    """The broken candidate this run uses: E2E_G25_VARIANT, else hostd-exits."""
    name = os.environ.get('E2E_G25_VARIANT', '').strip() or broken_candidate.NAME
    if name not in broken_candidate.VARIANTS:
        raise V.SetupError(f'E2E_G25_VARIANT={name[:60]!r}: the candidates are {", ".join(broken_candidate.VARIANTS)}')
    return name


def rollback_variants():
    """The broken candidates a G-25 cell runs, in order, on every platform: all of them, or E2E_G25_VARIANT alone."""
    return (broken_name(),) if os.environ.get('E2E_G25_VARIANT', '').strip() else broken_candidate.VARIANTS


def ensure_broken(manifest_path, name=None):
    """The manifest of one of G-25's broken update candidates, built from the same commit as the build under test."""
    commit = json.loads(Path(manifest_path).read_text())['commit']
    name = name or broken_name()
    CACHE.mkdir(parents=True, exist_ok=True)
    with open(CACHE / f'.lock-{commit}-{name}', 'w') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        return cached(commit, name) or build(commit, name)


def say(text):
    print(f'{time.strftime("%H:%M:%S", time.gmtime())}Z build: {text}', flush=True)


class BuildHost:
    """ssh to an own build host, for build_on() alone. It has no place for a golden claim (no claimed_as), so every
    device and every destructive step refuses it."""
    __slots__ = ('alias',)

    def __init__(self, name):
        if name not in BUILD_HOSTS:
            raise V.SetupError(f'{str(name)[:40]!r} is not a build host')
        self.alias = name

    def run(self, command, timeout=60, input=None):
        started = time.monotonic()
        data = input.encode() if isinstance(input, str) else input
        try:
            done = subprocess.run(['ssh', *OPTIONS, self.alias, command], input=data, capture_output=True,
                                  timeout=timeout, check=False,
                                  **({} if data is not None else {'stdin': subprocess.DEVNULL}))
            code, out, err = done.returncode, done.stdout, done.stderr
        except subprocess.TimeoutExpired as error:
            code, out, err = 124, error.stdout or b'', (error.stderr or b'') + f'\ntimed out after {timeout}s'.encode()
        return Result(code, out.decode(errors='replace'), err.decode(errors='replace'),
                      time.monotonic() - started, command)


def build_hosts():
    """The names of E2E_BUILD_HOST, in order. Any other name is refused before anything is taken."""
    names = [name.strip() for name in os.environ.get('E2E_BUILD_HOST', '').split(',') if name.strip()]
    for name in names:
        if name not in BUILD_HOSTS:
            raise V.SetupError(f'E2E_BUILD_HOST names {name[:40]!r}: only {" and ".join(BUILD_HOSTS)} may build')
    return list(dict.fromkeys(names))


def unusable(host):
    """Why `host` cannot build, or None."""
    check = host.run(GO_PATH + 'go version; df -Pk "$HOME" | tail -n 1', timeout=90)
    lines = check.stdout.strip().splitlines()
    if check.code or not lines:
        return f'it did not answer the check (exit {check.code}): {check.stderr[-300:]}'
    if not re.search(r'go version go1\.27\b', check.stdout):
        return 'no Go 1.27 toolchain'
    fields = lines[-1].split()
    if len(fields) < 4 or not fields[3].isdigit():
        return 'its free disk space cannot be read'
    if int(fields[3]) < BUILD_HOST_FREE_KB:
        return f'only {int(fields[3]) // 1024} MB free in $HOME, a build needs 5 GB'
    return None


def take_build_host(commit):
    """(claim, BuildHost) of the first free and usable build host, or None."""
    purpose = f'e2e golden build {commit[:12]}'
    for name in build_hosts():
        try:
            done = pool.run_tool('take', name, str(BUILD_HOST_MINUTES), purpose)
        except (OSError, subprocess.TimeoutExpired) as problem:
            say(f'build host {name}: runner take did not run: {type(problem).__name__}')
            continue
        if done.returncode or done.stdout.split()[:1] != [name]:
            say(f'build host {name} is not free (runner take exit {done.returncode})')
            continue
        claim = pool.Claim(name, purpose, say)
        try:
            host = BuildHost(name)
            why = unusable(host)
        except Exception as problem:
            why = f'{type(problem).__name__}: {problem}'
        except BaseException:
            pool.free_quietly(claim, say)
            raise
        if why is None:
            return claim, host
        say(f'build host {name} is not usable: {why}')
        pool.free_quietly(claim, say)
    return None


def build(commit, sabotage=''):
    api = config.api_url()
    if not DSN_FILE.is_file():
        raise V.SetupError(f'test builds must report to the error tracker: {DSN_FILE} is missing')
    label = f'{commit[:12]}{" " + sabotage if sabotage else ""}'
    own = take_build_host(commit)
    if own:
        claim, host = own
        try:
            say(f'{label} on the build host {claim.name}')
            return build_on(host, commit, api, sabotage)
        finally:
            pool.free_quietly(claim, say)

    def prepare(name):
        host = pool.golden_host(name)
        guard.require_wipeable(host)
        pool.require_lease(host, name, BUILD_SECONDS + 600, say)
        check = host.run('ls -d "$HOME"/hostedtoolcache/go/1.27.*/*/bin /opt/hostedtoolcache/go/1.27.*/*/bin '
                         '"$HOME"/.local/go1.27*/bin 2>/dev/null; command -v go && go version', timeout=90)
        if 'go' not in check.stdout:
            raise V.SetupError(f'no Go toolchain: {check.output[-300:]}')
        return host

    claim, host = pool.claim_prepared('linuxpool', BUILD_SECONDS + 600, f'golden build {commit[:12]}', prepare,
                                      log=say)
    try:
        say(f'{label} on {claim.name}')
        return build_on(host, commit, api, sabotage)
    finally:
        pool.free_quietly(claim, say)  # a build that is ready stays ready, and a failed one says why it failed


def build_on(host, commit, api, sabotage=''):
    """Build `commit` on `host`, in a directory of this controller process alone, removed on every way out."""
    # unique per process: another controller building the same commit on this host keeps its directory
    remote = f'e2e-build-{commit[:12]}' + (f'-{sabotage}' if sabotage else '') + f'-{os.getpid()}'
    try:
        return build_in(host, remote, commit, api, sabotage)
    finally:
        host.run(f'rm -rf {remote}', timeout=120)


def build_in(host, remote, commit, api, sabotage):
    with tempfile.TemporaryDirectory(prefix='e2e-src-') as temporary:
        bare = Path(temporary) / 'src.git'
        subprocess.run(['git', 'init', '--quiet', '--bare', str(bare)], check=True, timeout=60)
        # depth 1: only this commit's tree travels, under its real SHA. It is exported through a ref of its own:
        # origin/main may move (a push, another run's fetch) between choosing the commit and exporting it.
        pin = f'refs/e2e-build/{commit}-{os.getpid()}'
        git('update-ref', pin, commit)
        try:
            done = subprocess.run(['git', '-C', str(bare), 'fetch', '--quiet', '--depth', '1', '--no-tags',
                                   f'file://{config.REPO}', f'{pin}:refs/heads/build'],
                                  capture_output=True, text=True, timeout=600, check=False)
        finally:
            git('update-ref', '-d', pin, check=False)
        got = subprocess.run(['git', '-C', str(bare), 'rev-parse', 'refs/heads/build'], capture_output=True, text=True,
                             timeout=60, check=False).stdout.strip()
        if done.returncode or got != commit:
            raise V.SetupError(f'could not export {commit[:12]} (got {got[:12]}): {done.stderr[-500:]}')
        host.run(f'rm -rf {remote} && mkdir -p {remote}', timeout=90)
        synced = subprocess.run(['rsync', '-a', '-e', 'ssh -o BatchMode=yes', f'{bare}/', f'{host.alias}:{remote}/src.git/'],
                                capture_output=True, text=True, timeout=900, check=False)
        if synced.returncode:
            raise V.SetupError(f'rsync of the source to {host.alias} failed: {synced.stderr[-500:]}')
    # the DSN goes over stdin into a 0600 file; it is never printed or put in argv
    wrote = host.run(f'umask 077; cat > {remote}/dsn', input=DSN_FILE.read_bytes(), timeout=90)
    if wrote.code:
        raise V.SetupError('could not place the error tracker DSN file on the build host')
    patch, revision = '', commit
    if sabotage:
        if host.run(f'cat > {remote}/sabotage.py', input=Path(broken_candidate.__file__).read_bytes(),
                    timeout=90).code:
            raise V.SetupError('could not place the sabotage script on the build host')
        patch = f'python3 -I "$PWD/sabotage.py" "$PWD/src" {commit} {shlex.quote(sabotage)}; '
        revision = '"$(git -C src rev-parse HEAD)"'
    cache = OWN_GO_CACHE if isinstance(host, BuildHost) else ''  # a pool runner keeps its warm one
    script = (f'set -e; cd {remote}; git clone --quiet -b build src.git src; '
              + GO_PATH + cache + 'go version; ' + patch +
              f'python3 src/tools/device-smoke/build_devices.py --revision {revision} --server-url {shlex.quote(api)} '
              '--output "$PWD/out" --sentry-dsn-file "$PWD/dsn"; '
              'cd out/dev-*; for f in pb-linux-amd64 pb-linux-arm64 pb-darwin-arm64 pb-windows-amd64.exe; do gzip -c -6 "$f" > "$f.gz"; done')
    done = host.run(script, timeout=BUILD_SECONDS)
    if done.code:
        raise V.SetupError(f'build failed on {host.alias} (exit {done.code}): {done.stdout[-1500:]}\n{done.stderr[-2500:]}')
    say(done.stdout.strip().replace('\n', '; ')[-600:])
    version = host.run(f'basename "$(echo {remote}/out/dev-*)"', timeout=60).stdout.strip()
    if not version.startswith('dev-'):
        raise V.SetupError(f'no build directory on {host.alias}: {version!r}')
    patched = host.run(f'git -C {remote}/src rev-parse HEAD', timeout=60).stdout.strip() if sabotage else ''
    destination = cache_of(commit, sabotage) / version
    shutil.rmtree(destination, ignore_errors=True)
    destination.mkdir(parents=True)
    fetched = subprocess.run(['rsync', '-a', '-e', 'ssh -o BatchMode=yes', '--include=*.gz', '--include=manifest.json',
                              '--exclude=*', f'{host.alias}:{remote}/out/{version}/', f'{destination}/'],
                             capture_output=True, text=True, timeout=1500, check=False)
    if fetched.returncode:
        raise V.SetupError(f'could not fetch the build: {fetched.stderr[-500:]}')
    manifest = destination / 'manifest.json'
    if sabotage:
        mark_sabotaged(manifest, commit, patched, sabotage)
    manifest.rename(destination / 'manifest.pending')
    for name in BINARIES:
        subprocess.run(['gzip', '-d', '-k', '-f', str(destination / f'{name}.gz')], check=True, timeout=600)
        (destination / name).chmod(0o755)
        os.utime(destination / f'{name}.gz')  # newer than the binary: staging streams it as it is
    (destination / 'manifest.pending').rename(manifest)
    verify(manifest, commit, sabotage)
    say(f'ready: {manifest}')
    return manifest


def mark_sabotaged(path, commit, patched, sabotage):
    """The builder's manifest names the local sabotage commit; keep it, filed under the commit it was built on top of."""
    data = json.loads(path.read_text())
    if not patched or patched == commit or data.get('commit') != patched:
        raise V.SetupError(f'the broken candidate was not built from the sabotage commit ({str(data.get("commit"))[:12]})')
    path.write_text(json.dumps(dict(data, commit=commit, patched_commit=patched, sabotage=sabotage)))


def broken(name=None):
    """The manifest of the broken update candidate `name` among those the runner exported (E2E_BUILD_BROKEN, a path
    list), checked to be intact and built on top of the very commit under test."""
    name = name or broken_name()
    for path in filter(None, os.environ.get('E2E_BUILD_BROKEN', '').split(os.pathsep)):
        if Path(path).is_file() and json.loads(Path(path).read_text()).get('sabotage') == name:
            verify(path, json.loads(manifest().read_text())['commit'], name)
            return Path(path)
    raise V.SetupError(f'E2E_BUILD_BROKEN does not name the broken update candidate {name} (python3 -m e2e run builds '
                       'them for rows that need broken-candidate)')


def manifest():
    """The manifest path the runner exported to every cell (E2E_BUILD)."""
    path = os.environ.get('E2E_BUILD')
    if not path or not Path(path).is_file():
        raise V.SetupError('E2E_BUILD does not name the manifest of the build under test (python3 -m e2e run sets it)')
    return Path(path)


def info():
    return json.loads(manifest().read_text())


# ---- the published installer

def latest_release():
    """The tag GitHub marks Latest, which is what the published one-liner installs."""
    done = subprocess.run(['gh', 'release', 'view', '--repo', RELEASE_REPO, '--json', 'tagName', '-q', '.tagName'],
                          capture_output=True, text=True, timeout=90, check=False, stdin=subprocess.DEVNULL)
    tag = done.stdout.strip()
    if done.returncode or not tag:
        raise V.SetupError(f'cannot read the latest published release: {done.stderr[-400:]}')
    return tag


def release_before(latest):
    """The published release a user would be updating from: the newest one older than `latest`."""
    done = subprocess.run(['gh', 'release', 'list', '--repo', RELEASE_REPO, '--limit', '30', '--exclude-drafts',
                           '--exclude-pre-releases', '--json', 'tagName', '-q', '.[].tagName'],
                          capture_output=True, text=True, timeout=90, check=False, stdin=subprocess.DEVNULL)
    tags = done.stdout.split()
    key = lambda tag: tuple(int(part) for part in tag.split('.') if part.isdigit())
    older = sorted((tag for tag in tags if key(tag) < key(latest)), key=key)
    if done.returncode or not older:
        raise V.SetupError(f'no published release older than {latest}: {done.stderr[-300:]}')
    return older[-1]


def release_differs(tag, commit):
    """Files under cli/ and shared/ that differ between the release and `commit`."""
    git('fetch', '--quiet', '--no-tags', 'origin', f'refs/tags/{tag}:refs/tags/{tag}', check=False)
    done = git('diff', '--name-only', f'refs/tags/{tag}', commit, '--', 'cli', 'shared')
    return [line for line in done.stdout.splitlines() if line]


def check_published(t):
    """The latest release's tag, when it is a release of the build under test. A published check of an older release
    is SETUP-FAIL; E2E_ALLOW_STALE_RELEASE=1 dry-runs it and stamps the result."""
    tag = latest_release()
    changed = release_differs(tag, info()['commit'])
    t.note('published_release', tag)
    if changed:
        if os.environ.get('E2E_ALLOW_STALE_RELEASE') != '1':
            raise V.SetupError(f'the published release {tag} is not origin/main: {len(changed)} files under cli/ and '
                               'shared/ differ (E2E_ALLOW_STALE_RELEASE=1 dry-runs it)')
        t.note('stale_release', tag)
    return tag
