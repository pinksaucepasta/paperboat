"""G-31 wraps two tools/device-smoke scripts unchanged: recordings_key_rotation.py (`pb recordings key replace|reset|status`)
and team_bucket_lifecycle.py (`pb team bucket get|set|remove`, the archive and `recordings export --archive`).

The bucket check runs on the cell's owner machine, staged the way g39 stages them (smoke_g39.stage / gap_rows.sh); the key
rotation runs on the controller under the row's pb client (it reaches the member by ssh from there) and its console start is
answered by the browser (console_start_bridge.py, the files conversation fixture_checks.py uses, answered here by the
g31_record_start driver). Each prints one JSON receipt {"check", "status", "steps"|"phases"} that becomes the golden step's
verdict. The S3 store is this run's versitygw on the public S3 fixture host (s3_fixture.py); its per-run keys are read from
the controller's 0600 key files, registered as secrets, and written to a 0600 file on the device; nothing prints them. Copied from gap-g39's smoke_g39.py (not merged here), not imported."""
import dataclasses
import json
import shlex
import os
import signal
import subprocess
import sys
import tempfile
import time
from pathlib import Path

from e2e.core import config, verdict as V
from e2e.fixtures import s3_fixture
from e2e.platforms.container import ContainerDevice

STAGE = 'pbts'
STAGE_BOUND = 180
KEY_ROTATION_LIMIT = 900
BUCKET_LIMIT = 1800  # the smoke waits up to 1500 s for the archive


@dataclasses.dataclass
class Run:
    code: int
    output: str

    def receipt(self, check):
        """The last JSON object of `check` the script printed, or None."""
        found = []
        for line in self.output.splitlines():
            line = line.strip()
            if line.startswith('{'):
                try:
                    value = json.loads(line)
                except ValueError:
                    continue
                if isinstance(value, dict) and value.get('check') == check:
                    found.append(value)
        return found[-1] if found else None

    def failed_steps(self, receipt):
        """Names of the receipt's steps that did not pass (key rotation lists them; team bucket fails whole)."""
        return [step.get('step', '?') + ': ' + step.get('error', '') for step in receipt.get('steps', [])
                if step.get('status') != 'PASS']

    def detail(self):
        return self.output.strip()[-700:]


def expect(t, run, what, check):
    """One step's assertion: exit 0 and a receipt `check` with status PASS and no failed step."""
    receipt = run.receipt(check)
    # the tail of a long receipt holds only the skipped steps: name the ones that failed
    failed = '; '.join(f"{step.get('step')}: {step.get('error') or step.get('reason', '')}"
                       for step in (receipt or {}).get('steps', []) if step.get('status') == 'FAIL')
    t.check(run.code == 0, f'{what}: exit {run.code}: {failed[:1500] or run.detail()}')
    t.check(receipt is not None, f'{what}: no receipt {check!r}: {run.detail()}')
    t.check(receipt.get('status') == 'PASS', f'{what}: {"; ".join(run.failed_steps(receipt))[:600] or run.detail()}')
    return receipt


def stage(t, device):
    """tools/device-smoke's python files, unpacked in a private directory of the device (smoke.sh `stage`). -> its path."""
    directory = getattr(device, 'smoke_tools', None)
    if directory:
        return directory
    done = subprocess.run([sys.executable, str(config.DEVICE_SMOKE / 'stage_fixtures.py'), str(config.DEVICE_SMOKE)],
                          capture_output=True, timeout=120, check=False, stdin=subprocess.DEVNULL)
    if done.returncode or not done.stdout:
        raise V.SetupError(f'cannot pack tools/device-smoke: exit {done.returncode}')
    directory = f'{device.workdir}/{STAGE}'
    device.sh(f'umask 077; rm -rf {shlex.quote(directory)} && mkdir -p {shlex.quote(directory)} && '
              f'tar -xzf - -C {shlex.quote(directory)}', timeout=STAGE_BOUND, input=done.stdout).ok()
    t.cleanup(lambda: device.sh(f'rm -rf {shlex.quote(directory)}', timeout=60), f'remove the smoke scripts from {device.label}')
    device.smoke_tools = directory
    return directory


def run(t, device, script, *args, limit):
    """`python3 script args` on the device in the staged directory, PB_SMOKE_ALLOW_REAL_HOME as gap_rows.sh sets it. The
    script gets SIGINT at its limit so it can clean up; the result is what it printed."""
    directory = stage(t, device)
    words = ' '.join(shlex.quote(str(word)) for word in args)
    command = (f'cd {shlex.quote(directory)} && PB_SMOKE_ALLOW_REAL_HOME=1 timeout -s INT -k 60 {int(limit)} '
               f'python3 {shlex.quote(script)} {words}')
    done = device.sh(command, timeout=int(limit) + 150)
    return Run(done.code, t.redact(f'{done.stdout}\n{done.stderr}'))


def ssh_prefix(device):
    """The ssh words that reach `device`, for a member's pb (the smoke takes a command and appends its arguments)."""
    inside = device.exec_words() if isinstance(device, ContainerDevice) else []
    return ' '.join(shlex.quote(word) for word in device.host.argv('')[:-1] + inside)


def secret_file(t, device, name, text):
    """A 0600 file on the device holding `text` (secret, registered first), removed at cleanup. -> its path."""
    t.secret(text)
    path = f'{device.workdir}/{name}'
    t.cleanup(lambda: device.sh(f'rm -f {shlex.quote(path)}', timeout=60), f'remove {name} on {device.label}')
    device.sh(f'umask 077; cat > {shlex.quote(path)}', input=text, timeout=60).ok()
    return path


def bucket_step(t, team, machine, password_file):
    """team_bucket_lifecycle.py on the owner machine against this run's public S3 fixture (s3_fixture.py): refusals, a
    saved bucket, an archived recording that replays from the bucket, and `remove`. The smoke removes the bucket itself; cleanup removes it again."""
    store = s3_fixture.start(t)
    endpoint, bucket = store.endpoint, store.bucket
    access, secret = (Path(path).read_text().strip() for path in (store.access_key_file, store.secret_key_file))
    keys = secret_file(t, machine, 'g31k-bucket.env', f'AK={access}\nSK={secret}\n')
    t.cleanup(lambda: machine.pb('team', 'bucket', 'remove', team.id, '--json', timeout=120),
              f'disconnect the team bucket of {team.id}')
    result = run(t, machine, 'team_bucket_lifecycle.py', machine.name, '--team', team.id, '--endpoint', endpoint,
                 '--bucket', bucket, '--s3-env', keys, '--vault-password-file', password_file, limit=BUCKET_LIMIT)
    return expect(t, result, 'team_bucket_lifecycle.py', check='team-bucket')


def _bridge(*words, bridge_dir, stdin=None):
    done = subprocess.run([sys.executable, str(config.DEVICE_SMOKE / 'console_start_bridge.py'), *words], capture_output=True,
                          text=True, input=stdin, timeout=60, env=dict(os.environ, BRIDGE_DIR=str(bridge_dir)), check=False)
    return done.stdout


def answer_start(t, session, request, bridge_dir, password):
    """One console-start request: the browser opens the session the smoke attached to and starts the recording. The answer
    (0, or 1 with the reason) goes back through the bridge; a failed start is the smoke's own failed step."""
    try:
        session.run('g31_record_start', args={'session': request['session'], 'vaultPassword': password}, timeout=200)
        code, message = 0, 'recording started'
    except (V.CheckFailed, V.SetupError) as error:
        code, message = 1, t.redact(str(error))
    _bridge('answer', request['id'], str(code), bridge_dir=bridge_dir, stdin=message)
    return code


def run_local(t, client, session, password, script, *args, limit):
    """`script args --console-start-cmd <bridge>` on the controller under the client's HOME, answering the bridge's console
    starts with the browser while it runs. The script gets SIGINT at its limit so it can clean up. -> Run."""
    bridge_dir = client.home / 'bridge'
    start = f'env BRIDGE_DIR={shlex.quote(str(bridge_dir))} {shlex.quote(sys.executable)} ' \
            f'{shlex.quote(str(config.DEVICE_SMOKE / "console_start_bridge.py"))}'
    with tempfile.TemporaryFile('w+') as sink:
        process = subprocess.Popen([sys.executable, str(config.DEVICE_SMOKE / script), *map(str, args), '--console-start-cmd', start],
                                   stdout=sink, stderr=subprocess.STDOUT, env=client.env(), cwd=config.DEVICE_SMOKE,
                                   stdin=subprocess.DEVNULL)
        deadline = time.monotonic() + limit
        try:
            while process.poll() is None:
                if time.monotonic() > deadline:
                    process.send_signal(signal.SIGINT)
                    try:
                        process.wait(60)
                    except subprocess.TimeoutExpired:
                        process.kill()
                    break
                for line in _bridge('claim', bridge_dir=bridge_dir).splitlines():
                    answer_start(t, session, json.loads(line), bridge_dir, password)
                time.sleep(1)
        finally:
            if process.poll() is None:
                process.kill()
            process.wait()
        sink.seek(0)
        return Run(process.returncode, t.redact(sink.read()))


def key_rotation_step(t, client, session, password, team, machine, member, password_file):
    """recordings_key_rotation.py on the controller: replace keeps older recordings readable, reset makes them unreadable,
    and a member replays on the way. The team must have no recording key yet (its first recording makes generation 1)."""
    member_cmd = f'{ssh_prefix(member)} /usr/local/bin/pb'
    result = run_local(t, client, session, password, 'recordings_key_rotation.py', machine.machine_id, '--team', team.id,
                       '--vault-password-file', password_file, '--member-cmd', member_cmd, limit=KEY_ROTATION_LIMIT)
    return expect(t, result, 'recordings_key_rotation.py', check='recording-key-rotation')


def member_vault(t, member, password):
    """The member's ENV vault, created with its own password and unlocked on the member's machine, so it can replay."""
    path = secret_file(t, member, 'g31k-member.pw', password + '\n')
    recovery = f'{member.workdir}/g31k-member.recovery'
    t.cleanup(lambda: member.sh(f'rm -f {shlex.quote(recovery)}', timeout=60), f'remove the member recovery file on {member.label}')
    pb = '/usr/local/bin/pb'  # an init that failed because the vault exists is fine: the unlock below decides
    member.sh(f'{pb} env init --password-file {shlex.quote(path)} --recovery-file {shlex.quote(recovery)} --json >/dev/null 2>&1; '
              f'{pb} env unlock --password-stdin --json < {shlex.quote(path)} >/dev/null', timeout=180).ok()


FIRST_KEY_LIMIT = 300


def first_key(t, client, session, password, team, machine, password_file):
    """G-57 setup: the team's first recording, started in the console, makes recording key generation 1."""
    script = Path(__file__).with_name('first_recording_key.py')
    result = run_local(t, client, session, password, script, machine.machine_id, '--team', team.id,
                       '--vault-password-file', password_file, limit=FIRST_KEY_LIMIT)
    receipt = result.receipt('first-recording-key')
    if result.code or not receipt or receipt.get('status') != 'PASS':
        raise V.SetupError(f'the first console recording did not make the team key: {(receipt or {}).get("error") or result.detail()}')
    return receipt
