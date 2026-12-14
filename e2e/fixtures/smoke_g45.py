"""Run tools/device-smoke checks on a Linux machine of the cell, one golden step each (G-45 wraps network_drop, net_blip and
udp_blocked). The checks keep their logic: they are copied with what they import to the client machine and run there with its
python3, against its own pb. A check passes when it exits 0 and prints its own receipt line {"check": ..., "status": "PASS"};
anything else fails the step with the end of its output and the check's own failure files (paperboat-f1-error-*, kept in a
scratch TMPDIR inside the cell's workdir, removed with it)."""
import ast
import base64
import io
import json
import os
import pathlib
import shlex
import subprocess
import tarfile
from types import SimpleNamespace

from e2e.core import config, verdict as V
from e2e.fixtures import build, bundlecache, pool, smokerun
from e2e.platforms.ssh import control_options

DIAGNOSTIC = 'paperboat-f1-error-'  # the smoke's owner-only failure files (pairing_lifecycle.command_diagnostic)


def closure(*scripts):
    """The device-smoke files `scripts` import, transitively, by file name (no extension)."""
    present = {path.stem for path in config.DEVICE_SMOKE.glob('*.py')}
    seen, todo = set(), list(scripts)
    while todo:
        name = todo.pop()
        if name in seen:
            continue
        if name not in present:
            raise V.SetupError(f'no tools/device-smoke/{name}.py')
        seen.add(name)
        tree = ast.parse((config.DEVICE_SMOKE / f'{name}.py').read_text())
        for node in ast.walk(tree):
            if isinstance(node, ast.Import):
                todo += [alias.name.split('.')[0] for alias in node.names if alias.name.split('.')[0] in present]
            elif isinstance(node, ast.ImportFrom) and not node.level and node.module and node.module.split('.')[0] in present:
                todo.append(node.module.split('.')[0])
    return sorted(seen)


HELPER = 'net-blip-refusal'
CUT_SCRIPT = ('host_cut.sh', config.DEVICE_SMOKE / 'host_cut.sh')  # network_drop.py runs it next to itself: not python, so not in closure()
PLATFORM_BUILDS = {('Linux', 'x86_64'): ('linux', 'amd64'), ('Linux', 'aarch64'): ('linux', 'arm64'),
                   ('Darwin', 'arm64'): ('darwin', 'arm64'), ('Darwin', 'x86_64'): ('darwin', 'amd64')}
WINDOWS_ARCH = {'AMD64': 'amd64', 'ARM64': 'arm64'}


def target_build(device):
    """-> (GOOS, GOARCH) of the helper `device` runs."""
    if device.is_windows:
        said = device.sh('$env:PROCESSOR_ARCHITECTURE', timeout=60).ok().stdout.strip()
        if said not in WINDOWS_ARCH:
            raise V.SetupError(f'no net-blip-refusal build for Windows {said!r}')
        return 'windows', WINDOWS_ARCH[said]
    said = device.sh('uname -sm', timeout=60).ok().stdout.strip()
    if tuple(said.split()) not in PLATFORM_BUILDS:
        raise V.SetupError(f'no net-blip-refusal build for {said!r}')
    return PLATFORM_BUILDS[tuple(said.split())]


def build_helper(device):
    """cli/tools/net-blip-refusal of the controller's HEAD built static for `device` (net_blip.py's forced relay refusal) on a build
    machine that builds (build.claim_builder, as the golden build: the controller does not build), cached by commit and platform.
    -> the file's path on the controller."""
    goos, goarch = target_build(device)
    commit = build.git('rev-parse', 'HEAD').stdout.strip()
    out = build.CACHE / f'{HELPER}-{commit[:12]}-{goos}-{goarch}'
    if out.exists():
        return out
    claim, host = build.claim_builder(commit, f'e2e {HELPER} build {commit[:12]}')
    remote = f'e2e-{HELPER}-{os.getpid()}'
    try:
        source = subprocess.run(['git', '-C', str(config.REPO), 'archive', commit, 'cli', 'shared', 'relay', '.go-version',
                                 'tools/go-ensure.sh'], capture_output=True, timeout=300)
        if source.returncode:
            raise V.SetupError(f'cannot export {commit[:12]}: {source.stderr[-300:]}')
        host.run(f'rm -rf {remote} && mkdir -p {remote}', timeout=90)
        script = (f'set -e; cd {remote}; tar -x; ' + build.go_ensure('.') + build.OWN_GO_CACHE + 'cd cli; '
                  f'GOWORK=off CGO_ENABLED=0 GOOS={goos} GOARCH={goarch} go build -trimpath -o ../{HELPER} ./tools/{HELPER}')
        done = host.run(script, input=source.stdout, timeout=build.BUILD_SECONDS)
        if done.code:
            raise V.SetupError(f'cannot build {HELPER} on {host.alias} (exit {done.code}): {done.stderr[-800:]}')
        partial = out.with_suffix('.part')
        build.CACHE.mkdir(parents=True, exist_ok=True)
        fetched = subprocess.run(['scp', '-q', '-o', 'BatchMode=yes', *control_options(host.alias), f'{host.alias}:{remote}/{HELPER}', str(partial)],
                                 capture_output=True, text=True, timeout=300)
        if fetched.returncode:
            raise V.SetupError(f'cannot fetch {HELPER} from {host.alias}: {fetched.stderr[-300:]}')
        partial.chmod(0o755)
        partial.replace(out)
        return out
    finally:
        host.run(f'rm -rf {remote}', timeout=120)
        pool.free_quietly(claim, build.say)


def helper_path(device, directory):
    """Where stage() put the refusal helper on `device`."""
    return device.path(directory, HELPER + '.exe') if device.is_windows else f'{directory}/{HELPER}'


def stage(device, *scripts, files=()):
    """Copy the checks and what they import to `device`, and `files` ((name, controller path) pairs, executable); returns the
    directory they run in. A Windows device runs the checks from the controller (smokerun.run): only the files are copied, as .exe."""
    if device.is_windows:
        for name, path in files:
            device.write(device.path(device.workdir, name + '.exe'), pathlib.Path(path).read_bytes())
        return device.workdir
    packed_files = [(f'{name}.py', config.DEVICE_SMOKE / f'{name}.py') for name in closure(*scripts)]
    entries = packed_files + [(name, pathlib.Path(path)) for name, path in files]

    def make():
        packed = io.BytesIO()
        with tarfile.open(fileobj=packed, mode='w:gz') as archive:
            for arcname, path in packed_files:
                archive.add(path, arcname=arcname)
            for name, path in files:
                info = archive.gettarinfo(str(path), arcname=name)
                info.mode = 0o755
                with open(path, 'rb') as handle:
                    archive.addfile(info, handle)
        return packed.getvalue()
    directory = f'{device.workdir}/smoke'  # an f-string: this runs in setup, which must survive fake devices
    device.sh(f'mkdir -p {shlex.quote(directory)} && base64 -d | tar -xzf - -C {shlex.quote(directory)}',
              input=base64.b64encode(bundlecache.cached('smoke-g45', entries, make)), timeout=180).ok()
    device.sh('python3 -c "import sys; assert sys.version_info >= (3, 8)" || { echo "no usable python3 for the smoke checks" >&2; exit 1; }',
              timeout=60).ok()
    return directory


def receipt(output, check):
    """The check's own receipt: the last output line that is JSON naming `check`. None when there is none."""
    for line in reversed(output.splitlines()):
        line = line.strip()
        if line.startswith('{') and line.endswith('}'):
            try:
                found = json.loads(line)
            except ValueError:
                continue
            if isinstance(found, dict) and found.get('check') == check:
                return found
    return None


def judge(code, output, check):
    """-> the receipt of a passing check; CheckFailed otherwise."""
    found = receipt(output, check)
    if code != 0 or not found or found.get('status') != 'PASS':
        raise V.CheckFailed(f'{check} did not pass (exit {code}, '
                            f'receipt {json.dumps(found) if found else "none"}): {output[-1500:]}')
    return found


def command(directory, script, args):
    """The check, with its own TMPDIR inside the cell's workdir; its private diagnostics are printed after it."""
    run = f'python3 {shlex.quote(script + ".py")}' + ''.join(' ' + shlex.quote(str(arg)) for arg in args)
    return (f'cd {shlex.quote(directory)} && mkdir -p tmp && TMPDIR="$PWD/tmp"; export TMPDIR; {run}; code=$?; '
            f'for f in tmp/{DIAGNOSTIC}*; do [ -f "$f" ] && {{ echo "--- $f"; head -c 3000 "$f"; echo; }}; done; exit $code')


def run(device, directory, script, args, check, seconds, t=None):
    """One smoke check on `device` (staged into `directory`). -> its receipt; CheckFailed when it did not pass. A Windows device's
    check runs on the controller (smokerun.run, which needs `t` for its log)."""
    if device.is_windows:
        return smokerun.run(t or SimpleNamespace(log=lambda text: None), device, directory, script, args, check, seconds)
    result = device.sh(command(directory, script, args), timeout=seconds)
    return judge(result.code, result.output, check)
