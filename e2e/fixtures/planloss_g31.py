"""G-31's last step: the team loses its plan the way a user does, its Stripe subscription cancelled at once, and
tools/device-smoke/recordings_planloss.py proves the recordings follow (F25-03).

The smoke starts a recording and prints {"armed": true}; the subscription is then cancelled through the Stripe API (DELETE,
no proration) by stripe_sandbox.py `cancel-team`, run on the host that holds the sandbox key (the billing rows' mechanism:
SMOKE_STRIPE_SANDBOX_HOST reads SMOKE_STRIPE_SANDBOX_KEY_FILE there; only the path crosses, never the key). The webhook ends
the plan; the smoke waits for team_plan_required (bounded) and requires a new start to be refused. A cancelled plan does not
come back, so the smoke runs with --plan-stays-lost and the recording kept and ended at the loss is read from the database
with the read-only SQL tool. Cleanup is unchanged: deleting the owner deletes the team (a cancelled subscription is skipped)."""
import json
import queue
import re
import shlex
import subprocess
import sys
import threading
import time
from pathlib import Path

from e2e.core import config, verdict as V
from e2e.platforms.ssh import control_options

SQL_TOOL = Path.home() / 'bin' / 'pb-rehearsal-ro'
WAIT_MINUTES = 5  # the webhook lands in seconds; the sabotage (no cancel) fails after this
ARM_LIMIT = 300
SMOKE_LIMIT = WAIT_MINUTES * 60 + 600
END_LIMIT = 120  # the host reports the stopped recording's end
REC_ID = re.compile(r'rec_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}')
ROW_QUERY = """select jsonb_build_object('state', state, 'segments', segments, 'end_reason', end_reason,
 'ended_at', extract(epoch from ended_at))::text from paperboat.session_recordings where id = '{id}' and team_id = '{team}'"""


def json_lines(text):
    for line in text.splitlines():
        line = line.strip()
        if line.startswith('{'):
            try:
                value = json.loads(line)
            except ValueError:
                continue
            if isinstance(value, dict):
                yield value


def command(team, target, vault_file):
    return [sys.executable, str(config.DEVICE_SMOKE / 'recordings_planloss.py'), target, '--team', team,
            '--vault-password-file', str(vault_file), '--wait-minutes', str(WAIT_MINUTES), '--plan-stays-lost']


def cancel(owner_email, team):
    """stripe_sandbox.py cancel-team on the key host. -> its JSON answer; raises CheckFailed on any refusal."""
    host = config.setting('E2E_STRIPE_SANDBOX_HOST', 'SMOKE_STRIPE_SANDBOX_HOST')
    key_file = config.setting('E2E_STRIPE_SANDBOX_KEY_FILE', 'SMOKE_STRIPE_SANDBOX_KEY_FILE')
    if not host or not key_file:
        raise V.SetupError('set SMOKE_STRIPE_SANDBOX_HOST and SMOKE_STRIPE_SANDBOX_KEY_FILE (the billing rows\' sandbox key)')
    remote = ' '.join(map(shlex.quote, ('python3', '-I', '-', key_file, 'cancel-team', owner_email, team)))
    done = subprocess.run(['ssh', '-o', 'BatchMode=yes', *control_options(host), '--', host, remote], capture_output=True, text=True, timeout=180,
                          input=(config.DEVICE_SMOKE / 'stripe_sandbox.py').read_text(), check=False)
    out = next(iter(reversed(list(json_lines(done.stdout)))), {})
    if done.returncode or 'error' in out or out.get('status') != 'canceled':
        raise V.CheckFailed(f'the Stripe cancel failed: {out.get("error") or out or done.stderr.strip()[-200:]}')
    return out


def judge(code, output):
    """The smoke's verdict: exit 0, a PASS receipt that refused a new start and names the recording. -> the receipt."""
    receipts = [r for r in json_lines(output) if r.get('check') == 'recordings-plan-loss']
    if code != 0 or not receipts:
        raise V.CheckFailed(f'recordings_planloss exited {code}: {output[-800:]}')
    receipt = receipts[-1]
    if receipt.get('status') != 'PASS' or 'new_start_refused' not in receipt.get('phases', []):
        raise V.CheckFailed(f'recordings_planloss receipt: {receipt}')
    if not REC_ID.fullmatch(str(receipt.get('recording', ''))):
        raise V.CheckFailed('recordings_planloss named no recording')
    return receipt


def ended_at_loss(row, receipt):
    """None when the row is the recording kept and ended by the loss, else what is wrong."""
    if row is None:
        return 'the recording made before the plan was lost is gone'
    if row.get('state') != 'ended':
        return f'the recording is {row.get("state")!r}, not ended'
    if (row.get('segments') or 0) < 1:
        return 'the recording kept no segments'
    if not receipt['armed_at'] - 5 <= float(row.get('ended_at') or 0) <= receipt['lost_at'] + 30:
        return 'the recording did not end when the team lost its plan'
    return None


def recording_row(recording, team):
    done = subprocess.run([str(SQL_TOOL), 'sql', '-c', ROW_QUERY.format(id=recording, team=team)], capture_output=True,
                          text=True, timeout=60, check=False, stdin=subprocess.DEVNULL)
    if done.returncode:
        raise V.SetupError(f'the read-only SQL tool exited {done.returncode}')
    rows = list(json_lines(done.stdout))
    return rows[0] if rows else None


def step(t, client, team, owner, target, vault_file, sabotage=False):
    """The whole plan-loss step. sabotage: the cancel is not sent, so the plan stays and the step must fail."""
    if not team.id or not re.fullmatch(r'[a-z0-9][a-z0-9-]{1,62}', team.id):
        raise V.SetupError(f'not a team id: {team.id!r}')
    process = subprocess.Popen(command(team.id, target, vault_file), stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                               text=True, env=client.env(), cwd=config.DEVICE_SMOKE, stdin=subprocess.DEVNULL)
    lines, output = queue.Queue(), []
    threading.Thread(target=lambda: [lines.put(line) for line in process.stdout] + [lines.put(None)], daemon=True).start()
    try:
        deadline, armed = time.monotonic() + ARM_LIMIT, False
        while not armed:
            try:
                line = lines.get(timeout=max(0.1, deadline - time.monotonic()))
            except queue.Empty:
                raise V.CheckFailed(f'recordings_planloss did not arm in {ARM_LIMIT} s: {"".join(output)[-800:]}') from None
            if line is None:
                break
            output.append(line)
            armed = any(r.get('armed') for r in json_lines(line))
        t.check(armed, f'recordings_planloss ended before it armed: {"".join(output)[-800:]}')
        if sabotage:
            t.note('cancel', 'not sent (sabotage)')
        else:
            t.note('cancel', cancel(owner.email, team.id).get('status'))  # the subscription id stays out of the result
        code = process.wait(timeout=SMOKE_LIMIT)
    except subprocess.TimeoutExpired:
        raise V.CheckFailed(f'recordings_planloss did not finish in {SMOKE_LIMIT} s') from None
    finally:
        if process.poll() is None:
            process.kill()
            process.wait(timeout=30)
    while (line := lines.get(timeout=30)) is not None:
        output.append(line)
    text = ''.join(output)
    t.log(f'recordings_planloss exit={code}\n{t.redact(text)[-2500:]}')
    receipt = judge(code, text)
    def kept():
        problem = ended_at_loss(recording_row(receipt['recording'], team.id), receipt)
        assert problem is None, problem
        return True

    t.wait_until(kept, END_LIMIT, 'the recording is kept, ended at the loss', interval=10)
    return receipt
