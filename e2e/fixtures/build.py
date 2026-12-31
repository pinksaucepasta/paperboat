"""The build under test: one per origin/main SHA, cached under ~/e2e-builds/<sha>/ and reused by every cell and later
run. By default (E2E_BUILD_SOURCE unset or `release`) it is the published, signed release of that commit, downloaded
and verified, never compiled (from_release). E2E_BUILD_SOURCE=compile builds it on a pool runner or an own build host
(never on the controller) with tools/device-smoke/build_devices.py. G-25's broken candidates are always compiled, in the
background (start_broken).

E2E_BUILD_HOST (comma list, only the `build_hosts` of the development targets; unset: none) names own hosts to build on, so a build does not wait for a
pool runner. The first one the runner tool lets us take and that has Go and 5 GB free is used, else a pool runner.
These hosts run live pb installs and other work, so they are for building only: BuildHost below is not an
SshHost, is never claimed as golden (platforms/guard.py keeps refusing the name), and only build_on() gets one. All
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
import threading
import time
import urllib.request

from e2e.core import config, platforms as P, verdict as V
from e2e.fixtures import broken_candidate, pool
from e2e.platforms import guard
from e2e.platforms.base import Result
from e2e.platforms.ssh import OPTIONS, control_options

CACHE = Path(os.environ.get('E2E_BUILD_CACHE') or Path.home() / 'e2e-builds')
DSN_FILE = Path(os.environ.get('PB_DEV_SENTRY_DSN_FILE') or '~/.config/paperboat-dev/glitchtip-dsn-go').expanduser()
BINARIES = ('pb-linux-amd64', 'pb-linux-arm64', 'pb-darwin-arm64', 'pb-windows-amd64.exe')
RELEASE_REPO = os.environ.get('E2E_RELEASE_REPO', 'pinksaucepasta/paperboat')
BUILD_SECONDS = 1500
BROKEN_WAIT_SECONDS = 3 * BUILD_SECONDS + 600  # the three candidates, built one after the other
RELEASE_TAG = re.compile(r'20\d\d\.\d\d\.\d\d\.(0|[1-9]\d*)')  # the last component is 0-based: 2026.12.11.0 is a real release
RELEASE_MAX_BYTES = 512 << 20  # as the installer's --max-filesize
BUILD_HOST_MINUTES = 40
BUILD_HOST_FREE_KB = 5 * 1024 * 1024
def allowed_build_hosts():
    """The only names E2E_BUILD_HOST takes."""
    return tuple(config.get_setting('build_hosts', []))


def go_ensure(root):
    """Shell that puts the exact Go of `root`/.go-version first on PATH (tools/go-ensure.sh: downloaded once per host, checked)."""
    return f'gobin=$({root}/tools/go-ensure.sh) || exit; export PATH=$gobin:$PATH GOTOOLCHAIN=local; '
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


def gz_fresh(binary, sha):
    """The cached `<binary>.gz` compresses exactly this binary: it exists and its sidecar
    `<binary>.gz.sha256` names `sha` (the binary's sha256, from the manifest or digest())."""
    binary = Path(binary)
    try:
        return Path(f'{binary}.gz').is_file() and Path(f'{binary}.gz.sha256').read_text().strip() == sha
    except OSError:
        return False


def ensure_gz(binary, sha=None):
    """`<binary>.gz`, compressed once and reused by every staging of this binary (stage_binary.sh and the
    Modal copy check the same sidecar): made under an flock beside the binary and published by os.replace,
    the sidecar last so a reader never matches a fresh .gz against a stale sha, and rebuilt whenever the
    sidecar does not name the binary's current sha256. -> the .gz path."""
    binary = Path(binary)
    sha = sha or digest(binary)
    compressed = Path(f'{binary}.gz')
    if gz_fresh(binary, sha):
        return compressed
    with open(f'{binary}.gz.lock', 'w') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if gz_fresh(binary, sha):
            return compressed
        temporary = Path(f'{binary}.gz.tmp-{os.getpid()}')
        try:
            with open(temporary, 'wb') as out:
                subprocess.run(['gzip', '-c', '-6', str(binary)], stdout=out, check=True, timeout=900,
                               stdin=subprocess.DEVNULL)
            os.replace(temporary, compressed)
        finally:
            temporary.unlink(missing_ok=True)
        sidecar = Path(f'{binary}.gz.sha256')
        temporary = Path(f'{binary}.gz.sha256.tmp-{os.getpid()}')
        try:
            temporary.write_text(sha + '\n')
            os.replace(temporary, sidecar)
        finally:
            temporary.unlink(missing_ok=True)
    return compressed


def ensure_gzs(manifest_path):
    """ensure_gz for every artifact of a manifest, with the sha256 the manifest already carries (no rehash)."""
    path = Path(manifest_path)
    if not path.is_file():
        return
    for name, artifact in (json.loads(path.read_text()).get('artifacts') or {}).items():
        binary = path.parent / name
        if binary.is_file():
            ensure_gz(binary, artifact.get('sha256'))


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


def cached(commit, sabotage='', source='compile'):
    """The manifest of a verified build of `commit` of that source (compile: dev-<sha>/, release: <tag>/)."""
    pattern = '20*/manifest.json' if source == 'release' else 'dev-*/manifest.json'
    for path in sorted(cache_of(commit, sabotage).glob(pattern)):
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
        result = Path(manifest_path).resolve()
        ensure_gzs(result)
        return result
    if set(platforms) <= {P.WEB}:
        marker = run_dir / 'no-build.json'
        marker.write_text(json.dumps({'commit': commit, 'version': '', 'artifacts': {}}))
        return marker
    CACHE.mkdir(parents=True, exist_ok=True)
    with open(CACHE / f'.lock-{commit}', 'w') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)  # parallel runs build once
        result = cached(commit) or build(commit) if build_source() == 'compile' \
            else cached(commit, source='release') or from_release(commit=commit)
    ensure_gzs(result)  # each binary compressed once here, never per host by the staging script
    return result


def build_source():
    """E2E_BUILD_SOURCE: `release` (unset: the published release of the commit under test) or `compile`."""
    source = os.environ.get('E2E_BUILD_SOURCE', '').strip() or 'release'
    if source not in ('release', 'compile'):
        raise V.SetupError(f'E2E_BUILD_SOURCE={source[:40]!r}: it is release (the default) or compile')
    return source


def broken_name():
    """The broken candidate this run uses: E2E_G25_VARIANT, else host-exits."""
    name = os.environ.get('E2E_G25_VARIANT', '').strip() or broken_candidate.NAME
    if name not in broken_candidate.VARIANTS:
        raise V.SetupError(f'E2E_G25_VARIANT={name[:60]!r}: the candidates are {", ".join(broken_candidate.VARIANTS)}')
    return name


def rollback_variants():
    """The broken candidates a G-25 cell runs, in order, on every platform: all of them, or E2E_G25_VARIANT alone."""
    return (broken_name(),) if os.environ.get('E2E_G25_VARIANT', '').strip() else broken_candidate.VARIANTS


def ensure_broken(manifest_path, name=None):
    """The manifest of one of G-25's broken update candidates, built from the same commit as the build under test."""
    under_test = json.loads(Path(manifest_path).read_text())
    commit = under_test['commit']
    name = name or broken_name()
    CACHE.mkdir(parents=True, exist_ok=True)
    with open(CACHE / f'.lock-{commit}-{name}', 'w') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        return cached(commit, name) or build(commit, name)


_broken = {}  # the background build of the broken candidates: thread, paths, error


def start_broken(manifest_path):
    """Build G-25's broken candidates (always compiled, from the commit under test) in the background, so every cell
    that does not need them starts at once. A bad E2E_G25_VARIANT stops the run here."""
    names = rollback_variants()

    def work():
        try:
            _broken['paths'] = os.pathsep.join(str(ensure_broken(manifest_path, name)) for name in names)
        except BaseException as problem:  # the cell that waits for them must hear of it
            _broken['error'] = f'{type(problem).__name__}: {problem}'
    _broken.clear()
    _broken['thread'] = threading.Thread(target=work, name='broken-candidates', daemon=True)
    _broken['thread'].start()


def broken_paths():
    """The broken candidates' manifests (an os.pathsep list): once this run's background build has finished, else
    what the runner exported to this cell (E2E_BUILD_BROKEN)."""
    thread = _broken.get('thread')
    if thread is None:
        return os.environ.get('E2E_BUILD_BROKEN', '')
    thread.join(BROKEN_WAIT_SECONDS)
    if thread.is_alive():
        raise V.SetupError(f'the broken update candidates are not built after {BROKEN_WAIT_SECONDS} s')
    if 'error' in _broken:
        raise V.SetupError(f'building the broken update candidates failed: {_broken["error"]}')
    return _broken['paths']


def broken_env():
    """The environment a cell that needs the broken candidates is started with, after they are built."""
    return {'E2E_BUILD_BROKEN': broken_paths()}


_dev = {}  # the background build of the dev build G-64 runs as its custom machine: thread, path, error


def start_dev(manifest_path):
    """G-64's custom machine must run a dev build of the commit under test (an official-format build is refused there);
    a run of the published release (the default) compiles one in the background, as for G-25's candidates. A run that
    compiles uses its own build."""
    _dev.clear()
    if Path(manifest_path).parent.name.startswith('dev-'):
        _dev['path'] = str(manifest_path)
        return

    def work():
        try:
            commit = json.loads(Path(manifest_path).read_text())['commit']
            CACHE.mkdir(parents=True, exist_ok=True)
            with open(CACHE / f'.lock-{commit}', 'w') as lock:
                fcntl.flock(lock, fcntl.LOCK_EX)  # parallel runs build once
                path = cached(commit) or build(commit)
            ensure_gzs(path)
            _dev['path'] = str(path)
        except BaseException as problem:  # the cell that waits for it must hear of it
            _dev['error'] = f'{type(problem).__name__}: {problem}'
    _dev['thread'] = threading.Thread(target=work, name='dev-build', daemon=True)
    _dev['thread'].start()


def dev_env():
    """The environment a cell that needs a dev build is started with (E2E_BUILD: its manifest), once it is built."""
    thread = _dev.get('thread')
    if thread is not None:
        thread.join(BUILD_SECONDS + 600)
        if thread.is_alive():
            raise V.SetupError(f'the dev build is not built after {BUILD_SECONDS + 600} s')
    if 'error' in _dev:
        raise V.SetupError(f'building the dev build failed: {_dev["error"]}')
    if 'path' not in _dev:
        raise V.SetupError('harness bug: no dev build was started for a cell that needs one (build.start_dev)')
    return {'E2E_BUILD': _dev['path']}


def say(text):
    print(f'{time.strftime("%H:%M:%S", time.gmtime())}Z build: {text}', flush=True)


class BuildHost:
    """ssh to an own build host, for build_on() alone. It has no place for a golden claim (no claimed_as), so every
    device and every destructive step refuses it."""
    __slots__ = ('alias',)

    def __init__(self, name):
        if name not in allowed_build_hosts():
            raise V.SetupError(f'{str(name)[:40]!r} is not a build host')
        self.alias = name

    def run(self, command, timeout=60, input=None):
        started = time.monotonic()
        data = input.encode() if isinstance(input, str) else input
        from e2e.platforms import ssh  # here: the platforms import this module's neighbours
        code, out, err = ssh.run_argv(['ssh', *OPTIONS, *control_options(self.alias), self.alias, command], data, timeout)
        return Result(code, out.decode(errors='replace'), err.decode(errors='replace'),
                      time.monotonic() - started, command)


def build_hosts():
    """The names of E2E_BUILD_HOST, in order. Any other name is refused before anything is taken."""
    names = [name.strip() for name in os.environ.get('E2E_BUILD_HOST', '').split(',') if name.strip()]
    for name in names:
        if name not in allowed_build_hosts():
            allowed = ' and '.join(allowed_build_hosts()) or 'the build_hosts of the development targets'
            raise V.SetupError(f'E2E_BUILD_HOST names {name[:40]!r}: only {allowed} may build')
    return list(dict.fromkeys(names))


def wanted_go():
    """The one Go version (.go-version at the repo root, the only place it is chosen)."""
    try:
        return (config.REPO / '.go-version').read_text().strip()
    except OSError as problem:
        raise V.SetupError(f'cannot read .go-version: {problem}') from None


def unusable(host):
    """Why `host` cannot build, or None. Go is not checked here: the build script gets the exact Go itself (go-ensure)."""
    check = host.run('df -Pk "$HOME" | tail -n 1', timeout=90)
    lines = check.stdout.strip().splitlines()
    if check.code or not lines:
        return f'it did not answer the check (exit {check.code}): {check.stderr[-300:]}'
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


def claim_builder(commit, purpose):
    """(claim, host) of a machine that builds: a free build host (E2E_BUILD_HOST), else a prepared linuxpool runner. The caller frees the claim."""
    own = take_build_host(commit)
    if own:
        return own

    def prepare(name):
        host = pool.golden_host(name)
        guard.require_wipeable(host)
        pool.require_lease(host, name, BUILD_SECONDS + 600, say)
        return host

    return pool.claim_prepared(P.LINUX_POOL, BUILD_SECONDS + 600, purpose, prepare, log=say)


def build(commit, sabotage=''):
    api = config.api_url()
    if not DSN_FILE.is_file():
        raise V.SetupError(f'test builds must report to the error tracker: {DSN_FILE} is missing')
    label = f'{commit[:12]}{" " + sabotage if sabotage else ""}'
    claim, host = claim_builder(commit, f'golden build {commit[:12]}')
    try:
        say(f'{label} on {"the build host " if isinstance(host, BuildHost) else ""}{claim.name}')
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
        synced = subprocess.run(['rsync', '-a', '-e', 'ssh -o BatchMode=yes ' + ' '.join(control_options(host.alias)), f'{bare}/', f'{host.alias}:{remote}/src.git/'],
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
              + go_ensure('src') + cache + 'go version; ' + patch +
              f'python3 src/tools/device-smoke/build_devices.py --revision {revision} --server-url {shlex.quote(api)} '
              '--output "$PWD/out" --sentry-dsn-file "$PWD/dsn"; '
              'cd out/dev-*; for f in pb-linux-amd64 pb-linux-arm64 pb-darwin-arm64 pb-windows-amd64.exe; do gzip -c -6 "$f" > "$f.gz"; done')
    done = host.run(script, timeout=BUILD_SECONDS)
    if done.code:
        raise V.SetupError(f'build failed on {host.alias} (exit {done.code}): {done.stdout[-1500:]}\n{done.stderr[-2500:]}')
    say(done.stdout.strip().replace('\n', '; ')[-600:])
    named = host.run(f'basename "$(echo {remote}/out/dev-*)"', timeout=60)
    version = named.stdout.strip()
    if named.code or not version.startswith('dev-'):
        raise V.SetupError(f'no build directory on {host.alias} (exit {named.code}): {version!r} {named.stderr[-300:]}')
    patched = sabotage_commit(host, remote) if sabotage else ''
    destination = cache_of(commit, sabotage) / version
    shutil.rmtree(destination, ignore_errors=True)
    destination.mkdir(parents=True)
    fetched = subprocess.run(['rsync', '-a', '-e', 'ssh -o BatchMode=yes ' + ' '.join(control_options(host.alias)), '--include=*.gz', '--include=manifest.json',
                              '--exclude=*', f'{host.alias}:{remote}/out/{version}/', f'{destination}/'],
                             capture_output=True, text=True, timeout=1500, check=False)
    if fetched.returncode:
        raise V.SetupError(f'could not fetch the build: {fetched.stderr[-500:]}')
    manifest = destination / 'manifest.json'
    if sabotage:
        mark_sabotaged(manifest, commit, patched, sabotage)
    manifest.rename(destination / 'manifest.pending')
    artifacts = json.loads((destination / 'manifest.pending').read_text()).get('artifacts') or {}
    for name in BINARIES:
        subprocess.run(['gzip', '-d', '-k', '-f', str(destination / f'{name}.gz')], check=True, timeout=600)
        (destination / name).chmod(0o755)
        os.utime(destination / f'{name}.gz')  # newer than the binary
        # the binary was gunzipped from this .gz, so the manifest's sha256 is the .gz's sidecar
        if artifacts.get(name, {}).get('sha256'):
            (destination / f'{name}.gz.sha256').write_text(artifacts[name]['sha256'] + '\n')
    (destination / 'manifest.pending').rename(manifest)
    verify(manifest, commit, sabotage)
    say(f'ready: {manifest}')
    return manifest


def sabotage_commit(host, remote):
    """The sabotage commit the builder's clone is at. One ssh round trip that comes back empty (as in the G-25 run whose
    build was fine) is retried; a probe that never answers says why."""
    for delay in (0, 2, 5, 10):
        time.sleep(delay)
        probe = host.run(f'git -C {remote}/src rev-parse HEAD', timeout=60)
        if probe.code == 0 and probe.stdout.strip():
            return probe.stdout.strip()
    raise V.SetupError(f'could not read the sabotage commit on {host.alias} (exit {probe.code}): {probe.stderr[-500:]}')


def mark_sabotaged(path, commit, patched, sabotage):
    """The builder's manifest names the local sabotage commit; keep it, filed under the commit it was built on top of."""
    data = json.loads(path.read_text())
    if not patched or patched == commit or data.get('commit') != patched:
        raise V.SetupError(f'the broken candidate was not built from the sabotage commit ({str(data.get("commit"))[:12]})')
    path.write_text(json.dumps(dict(data, commit=commit, patched_commit=patched, sabotage=sabotage)))


def broken(name=None):
    """The manifest of the broken update candidate `name`, checked to be intact and built on top of the very commit
    under test. In the runner's process this waits for the background build; in a cell the runner exports the built
    ones in E2E_BUILD_BROKEN (an os.pathsep list of sabotage-<name> manifests). With no E2E_BUILD_BROKEN at all (a
    cell run on its own, or a runner whose background build failed) the harness builds/finds the candidate itself
    from the commit in E2E_BUILD: ensure_broken is cached once per commit under ~/e2e-builds, locked, and only
    builds on a cache miss, so no operator-set variable and no per-cell compile is ever needed."""
    name = name or broken_name()
    under_test = manifest()
    commit = json.loads(under_test.read_text())['commit']
    for path in filter(None, broken_paths().split(os.pathsep)):
        if Path(path).is_file() and json.loads(Path(path).read_text()).get('sabotage') == name:
            verify(path, commit, name)
            return Path(path)
    if not os.environ.get('E2E_BUILD_BROKEN') and 'thread' not in _broken:
        path = ensure_broken(under_test, name)
        verify(path, commit, name)
        return Path(path)
    raise V.SetupError(f'E2E_BUILD_BROKEN does not name the broken update candidate {name} '
                       f'(want an {os.pathsep!r}-joined list of sabotage-{name} manifests of commit {commit[:12]}; '
                       f'produce them with one run: python3 -m e2e run --tests G-25 --copies 1, which builds them '
                       f'cached under ~/e2e-builds; a cell with E2E_BUILD set and no E2E_BUILD_BROKEN builds it itself)')


def manifest():
    """The manifest path the runner exported to every cell (E2E_BUILD)."""
    path = os.environ.get('E2E_BUILD')
    if not path or not Path(path).is_file():
        raise V.SetupError('E2E_BUILD does not name the manifest of the build under test (python3 -m e2e run sets it)')
    return Path(path)


def info():
    return json.loads(manifest().read_text())


TRACKER_DSN = re.compile(rb'https://[0-9a-f]{16,64}@([a-z0-9.-]{1,200}(?::[0-9]{1,5})?)/([0-9]{1,20})')


_tracked = {}  # tracker(manifest) -> its answer, by the binary's and manifest's stat: the binary is read once


def tracker(manifest_path=None):
    """(ingest host, project id, release) of the error tracker the build under test reports to: host and project from
    its linux binary (a release reports to the tracker its workflow sets, a test build to the dev one), release from its
    manifest; None when either is missing. The DSN's key never leaves this function."""
    path = Path(manifest_path) if manifest_path else manifest()
    binary = path.parent / 'pb-linux-amd64'
    if not binary.is_file():
        return None
    stamp = binary.stat()
    key = (str(binary.resolve()), stamp.st_size, stamp.st_mtime_ns,
           path.stat().st_mtime_ns if path.is_file() else 0)
    if key not in _tracked:
        dsn, version = TRACKER_DSN.search(binary.read_bytes()), json.loads(path.read_text()).get('version', '')
        _tracked[key] = (dsn.group(1).decode(), dsn.group(2).decode(), 'paperboat:' + version) \
            if dsn and version else None  # the release tag every build sets
    return _tracked[key]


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
    # REST: `gh release list` pages through GraphQL, which every gh user on the machine shares (5,000 points an hour)
    done = subprocess.run(['gh', 'api', f'repos/{RELEASE_REPO}/releases?per_page=30', '--jq',
                           '.[] | select(.draft | not) | select(.prerelease | not) | .tag_name'],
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


# ---- the published release as the build under test

def fetch(url, path, limit):
    """`url` (https only) saved at `path`: at most `limit` bytes, and 10 minutes."""
    if not url.startswith('https://'):
        raise V.SetupError(f'refusing to download {url[:80]}: not https')
    deadline, size = time.monotonic() + 600, 0
    try:
        with urllib.request.urlopen(url, timeout=60) as reply, open(path, 'wb') as out:
            while block := reply.read(1 << 20):
                size += len(block)
                if size > limit or time.monotonic() > deadline:
                    raise V.SetupError(f'{url} is over {limit} bytes or took over 10 minutes')
                out.write(block)
    except OSError as problem:
        raise V.SetupError(f'could not download {url}: {problem}') from None


def release_sums(directory, tag, commit):
    """{asset: sha256} of the release's four binaries from its SHA256SUMS in `directory`, once the signature (by the key
    embedded in the installer of `commit`, as install.sh checks it) and the release named on its first line are right."""
    directory = Path(directory)
    text = git('show', f'{commit}:cli/tools/install.sh').stdout
    signer = re.search(r'paperboat-release namespaces="paperboat-release" ssh-ed25519 [A-Za-z0-9+/=]+', text)
    if not signer:
        raise V.SetupError(f'cli/tools/install.sh of {commit[:12]} embeds no release key')
    (directory / 'allowed_signers').write_text(signer.group(0) + '\n')
    with open(directory / 'SHA256SUMS', 'rb') as sums:
        done = subprocess.run(['ssh-keygen', '-Y', 'verify', '-f', str(directory / 'allowed_signers'), '-I',
                               'paperboat-release', '-n', 'paperboat-release', '-s', str(directory / 'SHA256SUMS.sig')],
                              stdin=sums, capture_output=True, timeout=60, check=False)
    if done.returncode:
        raise V.SetupError(f'the signature on SHA256SUMS of release {tag} is not valid: {done.stderr[-300:]!r}')
    say(f'release {tag}: {done.stdout.decode(errors="replace").strip()[:200]}')  # ssh-keygen: Good "paperboat-release" signature
    lines = (directory / 'SHA256SUMS').read_text().splitlines()
    if not lines or lines[0] != f'# paperboat-release {tag}':
        raise V.SetupError(f'SHA256SUMS is signed for a different release than {tag}')
    listed = [line.split() for line in lines[1:]]
    found = {}
    for name in BINARIES:
        values = [fields[0] for fields in listed if len(fields) == 2 and fields[1] == name]
        if len(values) != 1 or not re.fullmatch(r'[0-9a-f]{64}', values[0]):
            raise V.SetupError(f'SHA256SUMS of release {tag} does not list {name} exactly once with a sha256')
        found[name] = values[0]
    return found


def from_release(tag=None, commit=None):
    """The manifest of the published release `tag` (default Latest) as the build under test: its four binaries
    downloaded from the product's release URL, checked against the signed SHA256SUMS, cached as
    <cache>/<commit>/<tag>/. The release must be of `commit`: no file under cli/ or shared/ differs (SETUP-FAIL names them)."""
    commit = commit or target_commit()
    tag = tag or latest_release()
    if not RELEASE_TAG.fullmatch(tag):
        raise V.SetupError(f'{tag[:40]!r} is not a release version like 2026.12.02.2')
    changed = release_differs(tag, commit)
    if changed:
        raise V.SetupError(f'the published release {tag} is not the commit under test {commit[:12]}: {len(changed)} files '
                           f'under cli/ and shared/ differ ({", ".join(changed[:8])}). Wait for a release of it, pin '
                           'E2E_BUILD_SHA to the released commit, or build it with E2E_BUILD_SOURCE=compile')
    base = f'{config.release_origin()}/{RELEASE_REPO}/releases/download/{tag}'
    destination = cache_of(commit) / tag
    work = cache_of(commit) / f'.{tag}.part-{os.getpid()}'
    shutil.rmtree(work, ignore_errors=True)
    work.mkdir(parents=True)
    try:
        for name in ('SHA256SUMS', 'SHA256SUMS.sig'):
            fetch(f'{base}/{name}', work / name, 1 << 20)
        signed, artifacts = release_sums(work, tag, commit), {}
        for name in BINARIES:
            fetch(f'{base}/{name}', work / name, RELEASE_MAX_BYTES)
            actual = digest(work / name)
            if actual != signed[name]:
                raise V.SetupError(f'{name} of release {tag} does not match its signed checksum')
            (work / name).chmod(0o755)
            artifacts[name] = {'sha256': actual, 'bytes': (work / name).stat().st_size}
        (work / 'manifest.json').write_text(json.dumps(dict(commit=commit, version=tag, artifacts=artifacts,
                                                            source='release', tag=tag)))
        for name in BINARIES:  # compressed once, with the sha256 already checked above: staging never gzips
            ensure_gz(work / name, artifacts[name]['sha256'])
        shutil.rmtree(destination, ignore_errors=True)
        work.rename(destination)  # the directory appears whole, manifest included
    finally:
        shutil.rmtree(work, ignore_errors=True)
    verify(destination / 'manifest.json', commit)
    say(f'ready: release {tag}: {destination / "manifest.json"}')
    return destination / 'manifest.json'
