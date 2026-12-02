"""Run tools/device-smoke checks on a Linux machine of the cell, one golden step each (G-45 wraps network_drop, net_blip and
udp_blocked). The checks keep their logic: they are copied with what they import to the client machine and run there with its
python3, against its own pb. A check passes when it exits 0 and prints its own receipt line {"check": ..., "status": "PASS"};
anything else fails the step with the end of its output and the check's own failure files (paperboat-f1-error-*, kept in a
scratch TMPDIR inside the cell's workdir, removed with it)."""
import ast
import base64
import io
import json
import shlex
import tarfile

from e2e.core import config, verdict as V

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


def stage(device, *scripts):
    """Copy the checks and what they import to `device`; returns the directory they run in."""
    packed = io.BytesIO()
    with tarfile.open(fileobj=packed, mode='w:gz') as archive:
        for name in closure(*scripts):
            archive.add(config.DEVICE_SMOKE / f'{name}.py', arcname=f'{name}.py')
    directory = f'{device.workdir}/smoke'  # an f-string: this runs in setup, which must survive fake devices
    device.sh(f'mkdir -p {shlex.quote(directory)} && base64 -d | tar -xzf - -C {shlex.quote(directory)}',
              input=base64.b64encode(packed.getvalue()), timeout=180).ok()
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


def run(device, directory, script, args, check, seconds):
    """One smoke check on `device` (staged into `directory`). -> its receipt; CheckFailed when it did not pass."""
    result = device.sh(command(directory, script, args), timeout=seconds)
    return judge(result.code, result.output, check)
