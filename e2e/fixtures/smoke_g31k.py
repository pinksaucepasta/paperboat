"""G-31 wraps two tools/device-smoke scripts unchanged: recordings_key_rotation.py (`pb recordings key replace|reset|status`)
and team_bucket_lifecycle.py (`pb team bucket get|set|remove`, the archive and `recordings export --archive`).

The bucket check runs on the cell's owner machine, staged the way g39 stages them (smoke_g39.stage / gap_rows.sh); the key
rotation runs on the controller under the row's pb client (it reaches the member by ssh from there) and its console start is
answered by the browser (console_start_bridge.py, the files conversation fixture_checks.py uses, answered here by the
g31_record_start driver). Each prints one JSON receipt {"check", "status", "steps"|"phases"} that becomes the golden step's
verdict. The S3 store is versitygw in a container on the owner machine. Its keys are read from the controller's key files by path, registered as secrets, and
written to 0600 files on the device; nothing prints them. Copied from gap-g39's smoke_g39.py (not merged here), not imported."""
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

STAGE = 'pbts'
STAGE_BOUND = 180
S3_PORT = 7070
DOCKER = 'sudo -n docker'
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
    t.check(run.code == 0, f'{what}: exit {run.code}: {run.detail()}')
    receipt = run.receipt(check)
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
    return ' '.join(shlex.quote(word) for word in device.host.argv('')[:-1])


def home(device):
    return device.sh('printf %s "$HOME"', timeout=60).ok().stdout.strip()


def secret_file(t, device, name, text):
    """A 0600 file on the device holding `text` (secret, registered first), removed at cleanup. -> its path."""
    t.secret(text)
    path = f'{device.workdir}/{name}'
    t.cleanup(lambda: device.sh(f'rm -f {shlex.quote(path)}', timeout=60), f'remove {name} on {device.label}')
    device.sh(f'umask 077; cat > {shlex.quote(path)}', input=text, timeout=60).ok()
    return path


def key_file(setting_env, setting_smoke):
    """A key read from the path the operator configured (never printed here)."""
    path = Path(config.setting(setting_env, setting_smoke)).expanduser()
    return path.read_text().strip()


def bucket_settings():
    """The team bucket's endpoint (https, reaching the versitygw on the owner machine through the operator's TLS
    front) and bucket name. Unset, the row cannot run the bucket step: SETUP-FAIL naming them, never a skip."""
    return (config.setting('E2E_G31_S3_ENDPOINT', 'SMOKE_G31_S3_ENDPOINT'),
            config.setting('E2E_G31_S3_BUCKET', 'SMOKE_G31_S3_BUCKET', default='team-archive'))


def start_store(t, device, name, bucket, access, secret):
    """versitygw on the device's loopback (posix, the bucket directory created), its root keys from a 0600 env file that is
    removed as soon as the container has read it. Stopped and its data removed at cleanup."""
    root = f'{device.workdir}/vgw'
    env_file = f'{device.workdir}/{name}.env'
    image = config.setting('E2E_G31_S3_IMAGE', 'SMOKE_G31_S3_IMAGE', default='ghcr.io/versity/versitygw:latest')
    start = f'mkdir -p {root}/{bucket} && exec versitygw --port 127.0.0.1:{S3_PORT} posix --nometa {root}'
    t.cleanup(lambda: device.sh(f'{DOCKER} rm -f {shlex.quote(name)} >/dev/null 2>&1; rm -f {shlex.quote(env_file)}; '
                                f'sudo -n rm -rf {shlex.quote(root)}', timeout=120), f'the S3 store {name} on {device.label}')
    device.sh(f'umask 077; cat > {shlex.quote(env_file)}', input=(
        f'ROOT_ACCESS_KEY_ID={access}\nROOT_SECRET_ACCESS_KEY={secret}\nVGW_REGION=us-east-1\n'), timeout=60).ok()
    device.sh(f'{DOCKER} pull -q {shlex.quote(image)} >/dev/null && {DOCKER} run -d --name {shlex.quote(name)} '
              f'--network host --env-file {shlex.quote(env_file)} --entrypoint sh {shlex.quote(image)} -c {shlex.quote(start)} '
              f'>/dev/null; rc=$?; rm -f {shlex.quote(env_file)}; exit $rc', timeout=420).ok()
    ready = device.sh(f'for i in $(seq 30); do curl -s -o /dev/null http://127.0.0.1:{S3_PORT}/ && exit 0; sleep 1; done; '
                      f'{DOCKER} logs --tail 5 {shlex.quote(name)} 2>&1; exit 1', timeout=90)
    if ready.code:
        raise V.SetupError(f'the S3 store did not start on {device.label}: {t.redact(ready.stdout)[-300:]}')


def bucket_step(t, team, machine, password_file):
    """team_bucket_lifecycle.py on the owner machine against a versitygw store there: refusals, a saved bucket, an archived
    recording that replays from the bucket, and `remove`. The smoke removes the bucket itself; cleanup removes it again."""
    endpoint, bucket = bucket_settings()
    access = key_file('E2E_G31_S3_ACCESS_KEY_FILE', 'SMOKE_G31_S3_ACCESS_KEY_FILE')
    secret = key_file('E2E_G31_S3_SECRET_KEY_FILE', 'SMOKE_G31_S3_SECRET_KEY_FILE')
    t.secret(access), t.secret(secret)  # each key alone, so the output redaction covers both
    start_store(t, machine, t.unique('g31k-s3'), bucket, access, secret)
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
    member_cmd = f'{ssh_prefix(member)} {shlex.quote(home(member) + "/.local/bin/pb")}'
    result = run_local(t, client, session, password, 'recordings_key_rotation.py', machine.machine_id, '--team', team.id,
                       '--vault-password-file', password_file, '--member-cmd', member_cmd, limit=KEY_ROTATION_LIMIT)
    return expect(t, result, 'recordings_key_rotation.py', check='recording-key-rotation')


def member_vault(t, member, password):
    """The member's ENV vault, created with its own password and unlocked on the member's machine, so it can replay."""
    path = secret_file(t, member, 'g31k-member.pw', password + '\n')
    recovery = f'{member.workdir}/g31k-member.recovery'
    t.cleanup(lambda: member.sh(f'rm -f {shlex.quote(recovery)}', timeout=60), f'remove the member recovery file on {member.label}')
    pb = '"$HOME/.local/bin/pb"'  # an init that failed because the vault exists is fine: the unlock below decides
    member.sh(f'{pb} env init --password-file {shlex.quote(path)} --recovery-file {shlex.quote(recovery)} --json >/dev/null 2>&1; '
              f'{pb} env unlock --password-stdin --json < {shlex.quote(path)} >/dev/null', timeout=180).ok()
