"""tools/device-smoke/recordings_lifecycle.py, run as it is on the controller against the row's own client (controller_pb.Client).
One smoke phase per call, so each phase is its own golden step. The smoke's receipt is its last JSON line:
{"check": "recordings", "status": "PASS", "phases": [...]}; a crash, a non-zero exit, no receipt, a status other than PASS or a
phase missing from the receipt fails the step."""
import json
import subprocess
import sys

from e2e.core import config, verdict as V

# --only value -> the receipt phases that prove the phase ran (recordings_lifecycle.main)
PHASES = {
    'manual': ('manual_start_stop', 'rec_in_connect', 'cli_list', 'cli_export', 'cli_play'),
    'exec': ('exec_record', 'exec_list', 'exec_command', 'exec_export', 'exec_play'),
    'second': ('rec_on_attach',),
    'rule': ('rule_start', 'rule_exec_recorded', 'rule_removed_stops_new_recordings'),
    'long': ('cli_export_long',),
}
SECONDS = 1500  # the long phase alone takes about 10 minutes on a slow host


def receipt_of(output):
    """The smoke's receipt: its last line that is a JSON object with a status. None when it printed none."""
    for line in reversed(output.splitlines()):
        line = line.strip()
        if not line.startswith('{'):
            continue
        try:
            value = json.loads(line)
        except ValueError:
            continue
        if isinstance(value, dict) and 'status' in value:
            return value
    return None


def judge(phase, code, output):
    """The step's verdict for one phase. Returns the receipt when the phase passed; raises CheckFailed otherwise."""
    if code != 0:
        raise V.CheckFailed(f'recordings_lifecycle --only {phase} exited {code}: {output[-800:]}')
    receipt = receipt_of(output)
    if receipt is None:
        raise V.CheckFailed(f'recordings_lifecycle --only {phase} printed no receipt: {output[-800:]}')
    if receipt.get('status') != 'PASS':
        raise V.CheckFailed(f'recordings_lifecycle --only {phase} receipt status {receipt.get("status")!r}')
    missing = [name for name in PHASES[phase] if name not in receipt.get('phases', [])]
    if missing:
        raise V.CheckFailed(f'recordings_lifecycle --only {phase} did not report {", ".join(missing)}')
    return receipt


def command(phase, team, target, vault_file=None):
    """The smoke's argv: its own script, the team, the machine (id or alias) and, for replay, the vault password file."""
    argv = [sys.executable, str(config.DEVICE_SMOKE / 'recordings_lifecycle.py'), target, '--team', team, '--only', phase]
    if vault_file is not None:
        argv += ['--vault-password-file', str(vault_file)]
    return argv


def run_phase(t, client, phase, team, target, vault_file):
    """One phase of the smoke on the controller, under the client's own HOME. -> the receipt."""
    try:
        done = subprocess.run(command(phase, team, target, vault_file), capture_output=True, text=True, timeout=SECONDS,
                              env=client.env(), cwd=config.DEVICE_SMOKE, stdin=subprocess.DEVNULL, check=False)
    except subprocess.TimeoutExpired as error:
        raise V.CheckFailed(f'recordings_lifecycle --only {phase} did not finish in {SECONDS} s') from error
    output = done.stdout + done.stderr
    t.log(f'recordings_lifecycle --only {phase} exit={done.returncode}\n{output[-2500:]}')
    return judge(phase, done.returncode, output)
