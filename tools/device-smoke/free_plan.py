#!/usr/bin/env python3
"""F13-01 on a Free account: the paired machine works with no subscription, on the allowance model.

Reads the plan with a one-day API token of the signed-in account, made by pb for this run and revoked at its end
(never printed; the CLI's own token file moved with the state directory layout, and on Windows it is DPAPI-protected).
Usage: free_plan.py TARGET
"""
import argparse
import contextlib
import glob
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import time
import urllib.request

import winhost

HOME = Path.home()
PB = winhost.pb_path()
GATES = ('machine_plan_inactive', 'subscription_required', '"http_status":"402"')


def api(path, token, server):
    request = urllib.request.Request(server + path, headers={'Authorization': 'Bearer ' + token,
                                                             'X-Paperboat-Workspace': 'personal'})
    with urllib.request.urlopen(request, timeout=30) as response:
        return json.loads(response.read())['data']


def run(*args):
    result = winhost.pb_text(PB, args, timeout=60, stdin=subprocess.DEVNULL)
    return result.returncode, result.stdout + result.stderr


@contextlib.contextmanager
def credential():
    """(access token, server URL) of the signed-in account."""
    device = winhost.device()
    name = 'free-plan-' + secrets.token_hex(4)
    created = winhost.pb_text(PB, ['api-token', 'create', name, '--workspace', 'personal', '--expires', '1d', '--json'], timeout=60)
    if created.returncode:
        raise RuntimeError('pb api-token create failed: ' + (created.stdout + created.stderr)[-200:])
    try:
        value = json.loads(created.stdout)
        if device:
            server = json.loads((device.runtime_dir() / 'machine-registration.json').read_text())['server_url']
        else:
            import cli_credential
            server = cli_credential.server_url()
        yield value.get('data', value)['secret'], server
    finally:
        run('api-token', 'revoke', name, '--workspace', 'personal', '--yes')


def gate_events():
    """How many local diagnostics events mention a plan gate."""
    device = winhost.device()
    if device:
        directory = winhost.RemotePath(device, device.env('LOCALAPPDATA')) / 'Paperboat' / 'state' / 'diagnostics'
        return sum(device.count_in_files(directory, '*.ndjson', text) for text in GATES + ('"http_status": "402"',))
    import cli_credential
    gate = 0
    state = HOME / ('Library/Application Support/Paperboat/state' if cli_credential.DARWIN else '.local/state/paperboat')
    for path in glob.glob(str(state / 'diagnostics/*.ndjson')):
        for line in open(path, errors='replace'):
            lowered = line.lower()
            if 'machine_plan_inactive' in lowered or 'subscription_required' in lowered or '"http_status":"402"' in lowered.replace(' ', ''):
                gate += 1
    return gate


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('target')
    args = parser.parse_args()
    with credential() as (token, server):
        plan = api('/v1/billing/workspaces/personal', token, server)
    if plan['state'] != 'free' or plan['seats_bought'] != 0:
        raise RuntimeError('account is not a plain Free account: state=%s seats=%s' % (plan['state'], plan['seats_bought']))
    if plan['allowance_bytes'] <= 0 or plan['usage_bytes'] >= plan['allowance_bytes'] or not plan['allowance_period_end']:
        raise RuntimeError('Free allowance is missing or already exhausted')
    code, listing = run('machine', 'list', '--all', '--json')
    if code:
        raise RuntimeError('machine list failed: ' + listing[-160:])
    machines = json.loads(listing)['machines']
    # A taken name gets a suffix ("box-2"): match the name or name-<digits>, never a bare prefix ("box" is not "boxer").
    matches = [m for m in machines if re.fullmatch(re.escape(args.target) + r'(-\d+)?', m['alias'])]
    if len(matches) > 1:
        matches = [m for m in matches if m['online']]
    if len(matches) != 1:
        raise RuntimeError('paired machine is not online with terminal and exec on the Free plan: %d machines match %s (need exactly one online)' % (len(matches), args.target))
    me = matches[0]
    if not me['online'] or 'terminal' not in me['permissions'] or 'exec' not in me['permissions']:
        raise RuntimeError('paired machine is not online with terminal and exec on the Free plan')
    for attempt in range(6):  # native path can need a moment after a daemon restart
        code, out = run('exec', me['alias'], '--', *winhost.true_argv())
        if code == 0:
            break
        time.sleep(15)
    if code:
        raise RuntimeError('exec failed on the Free plan: ' + out[-160:])
    # No subscription or payment gate anywhere in what the CLI recorded locally.
    gate = gate_events()
    if gate:
        raise RuntimeError('%d local diagnostics events mention a plan gate (402/machine_plan_inactive/subscription_required)' % gate)
    print(json.dumps({'check': 'free-plan', 'target': args.target, 'status': 'PASS', 'state': plan['state'],
                      'allowance_bytes': plan['allowance_bytes'], 'usage_bytes': plan['usage_bytes'],
                      'period_end': plan['allowance_period_end'][:10], 'online_with_terminal_exec': True,
                      'no_plan_gate_events': True}), flush=True)


if __name__ == '__main__':
    main()
