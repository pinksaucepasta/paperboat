#!/usr/bin/env python3
"""The browser rows (CHECKLIST F9-10): a new Free account's public tunnel and fresh temporary tunnel, opened by real Chromium and
WebKit through every edge, signed out and signed in as the owner, and what the console says about them. Every other row
fetches with curl or scripts from an account whose links are open to anyone (operator_fixture.py public-links).

usage: browser_links.py ID[,ID...] [--expect-version V]    one JSON line per id: {"check", "status", "seconds", "detail"}

The rows run the browser canary's own code (tools/probe/browser_canary.py --no-record): one run serves every row.
A throwaway account (fresh_account.mjs, deleted at the end) owns a throwaway machine with the build under test on
SMOKE_FIXTURE_HOST (fixture_machine.sh, revoked at the end). The browsers run on that host too, in the Playwright image of
the controller's playwright-core version (never on the controller); the account's session and login go there in a
private directory that is removed at the end.
Settings beyond the fixtures' (README.md "Browser rows"): SMOKE_EDGE_ADDRESSES, every managed edge's IPv4 address, space
separated (required: DNS alone would test whichever edge answered); PW_REAL_MODULE or SMOKE_PW_REAL_MODULE, the
playwright-core index.mjs to stage (default ~/.config/paperboat-dev/pw/node_modules/playwright-core/index.mjs).
Screenshots of failed visits and the whole run are kept in the results directory (mode 600).
"""
import argparse
import io
import json
import os
from pathlib import Path
import shlex
import subprocess
import sys
import tarfile
import time

import ct_env
import fixture_checks as fx
from results_dir import results_dir

PROBE = Path(__file__).resolve().parent.parent / 'probe'
# row id -> (step name prefix, steps per run: one per edge, or the fixed set)
ROWS = {
    'browser-tunnel-signed-out': 'browser_tunnel_out_',
    'browser-tunnel-owner': 'browser_tunnel_owner_',
    'browser-temporary-signed-out': 'browser_temporary_out_',
    'browser-temporary-owner': 'browser_temporary_owner_',
    'browser-console-status': 'browser_status_',
}
STATUS_STEPS = ('browser_status_tunnel', 'browser_status_temporary', 'browser_status_listed')
PORT = 18099


def row_result(row, run, edges):
    """(ok, detail) of one row from the canary run: every step it stands for must be there and pass."""
    prefix = ROWS[row]
    steps = {s['step']: s for s in run.get('steps', [])}
    wanted = list(STATUS_STEPS) if row == 'browser-console-status' else [prefix + edge for edge in edges]
    bad = []
    for name in wanted:
        step = steps.get(name)
        if step is None:
            other = [s for s in run.get('steps', []) if not s.get('ok')]
            bad.append('%s: did not run%s' % (name, ' (%s: %s)' % (other[0]['step'], other[0].get('error', '')[:150]) if other else ''))
        elif not step['ok']:
            ref = next((e.get('reference') for e in step.get('evidence', []) if e.get('reference')), '')
            bad.append('%s: %s%s' % (name, step.get('error', '')[:220], ' ref=' + ref if ref else ''))
    if bad:
        return False, '%d of %d failed: %s' % (len(bad), len(wanted), ' ;; '.join(bad))
    if row == 'browser-console-status':
        return True, 'the console calls no link live while its visitors get a 5xx (tunnel, fresh temporary tunnel, listed temporary tunnels)'
    engines = sorted({s['engine'] for name in wanted for s in steps[name].get('scenarios', [])})
    return True, '%s through %d edges (%s) ended as expected' % (' and '.join(engines), len(edges), ' '.join(edges))


def playwright():
    """(the playwright-core directory on the controller, its version)."""
    module = os.environ.get('PW_REAL_MODULE') or fx.ENV.get('SMOKE_PW_REAL_MODULE') or '~/.config/paperboat-dev/pw/node_modules/playwright-core/index.mjs'
    folder = Path(os.path.expanduser(module)).parent
    return folder, json.loads((folder / 'package.json').read_text())['version']


def pack(base, names):
    data = io.BytesIO()
    with tarfile.open(fileobj=data, mode='w') as archive:
        for name in names:
            archive.add(Path(base) / name, arcname=name, filter=lambda info: None if '__pycache__' in info.name else info)
    return data.getvalue()


def send(host, command, data):
    done = subprocess.run(['ssh', '-o', 'BatchMode=yes', host, command], input=data, capture_output=True, timeout=600)
    if done.returncode:
        raise RuntimeError('staging on %s failed (%d): %s' % (host, done.returncode, done.stderr.decode(errors='replace')[-200:]))


def canary_run(m, expect_version):
    edges = (os.environ.get('SMOKE_EDGE_ADDRESSES') or fx.ENV.get('SMOKE_EDGE_ADDRESSES', '')).split()
    if not edges:
        raise RuntimeError('SMOKE_EDGE_ADDRESSES is not set: name every managed edge address')
    module, version = playwright()
    _, state = m.account('links')
    login = json.loads(Path(state).with_name('account.json').read_text())
    name, _, prefix = m.machine('links', state=state)
    fx.ready(prefix, name)
    if expect_version:
        got = json.loads(m.at(prefix, '%s --version --json' % fx.PB).stdout)
        got = (got.get('data') or got)['version']
        if got != expect_version:
            raise RuntimeError('the fixture machine runs %s, not the build under test %s' % (got, expect_version))
    marker = 'canary-%d' % time.time()
    m.at(prefix, 'mkdir -p canary-www && echo %s > canary-www/index.html && sudo -n systemd-run --uid="$(id -u)" --quiet --collect --unit=links-origin '
                 'python3 -m http.server %d --bind 127.0.0.1 --directory %s/canary-www' % (marker, PORT, ct_env.CT_HOME))
    made = json.loads(m.at(prefix, '%s tunnel create links --port %d --wait --json' % (fx.PB, PORT), timeout=300).stdout)
    tunnel = (made.get('data') or made)['tunnel']['stable_endpoint']

    work = fx.remote('umask 077; mktemp -d /tmp/pb-browser-links.XXXXXX').stdout.strip()
    m.callback(fx.remote, 'rm -rf %s' % shlex.quote(work), check=False)
    q = shlex.quote(work)
    send(fx.HOST, 'cd %s && mkdir -p probe pw/node_modules secrets state' % q, b'')
    send(fx.HOST, 'tar -C %s/probe -xf -' % q, pack(PROBE, ['browser_canary.py', 'browser_canary.mjs', 'canary.py']))
    send(fx.HOST, 'tar -C %s/pw/node_modules -xf -' % q, pack(module.parent, [module.name]))
    # Secrets go by stdin into mode-0600 files, never into a command line or the environment.
    for target, value in (('secrets/email', login['email']), ('secrets/password', login['password']),
                          ('state/console-state.json', Path(state).read_text())):
        send(fx.HOST, 'umask 077; cat > %s/%s' % (q, target), value.encode())
    machine_run = '%s exec -i %s -w %s %s' % (ct_env.CT_DOCKER, ct_env.CT_EXEC, ct_env.CT_HOME, name)
    image = 'mcr.microsoft.com/playwright:v%s-noble' % version
    settings = {
        'CANARY_TUNNEL_URL': tunnel, 'CANARY_EDGES': ' '.join(edges), 'CANARY_STATE': work + '/state',
        'BROWSER_CANARY_CONSOLE': fx.ENV['SMOKE_CONSOLE_ORIGIN'], 'BROWSER_CANARY_SECRETS': work + '/secrets',
        'BROWSER_CANARY_RUN': machine_run, 'BROWSER_CANARY_PW': work + '/pw', 'BROWSER_CANARY_IMAGE': image,
        'BROWSER_CANARY_DOCKER': ct_env.CT_DOCKER, 'BROWSER_CANARY_MACHINES': name,
        # a new account is on the Free plan: its public links ask a signed-out visitor to sign in
        'BROWSER_CANARY_SIGNED_OUT': 'signin', 'PB': fx.PB, 'PYTHONDONTWRITEBYTECODE': '1',
    }
    fx.remote('%s pull -q %s' % (ct_env.CT_DOCKER, image), timeout=900)
    env = ' '.join('%s=%s' % (k, shlex.quote(v)) for k, v in settings.items())
    done = fx.remote('cd %s && env %s timeout 900 python3 probe/browser_canary.py --no-record' % (q, env), check=False, timeout=960)
    run = fx.last_json(done.stdout)
    log = fx.keep('browser-links', done.stdout + done.stderr)
    keep_shots(fx.HOST, q)
    if not run.get('steps'):
        raise RuntimeError('the browser run printed no result (exit %d): %s log %s' % (done.returncode, done.stderr.strip()[-200:], log))
    return run, edges, log


def keep_shots(host, work):
    """Screenshots of the visits that failed, beside the run's log."""
    packed = subprocess.run(['ssh', '-o', 'BatchMode=yes', host, 'cd %s/state/shots 2>/dev/null && tar -cf - .' % work], capture_output=True, timeout=300)
    if packed.returncode or not packed.stdout:
        return
    folder = results_dir(__file__) / 'fixture-checks' / ('browser-links-shots-%s' % time.strftime('%Y%m%dT%H%M%SZ', time.gmtime()))
    folder.mkdir(parents=True, exist_ok=True, mode=0o700)
    with tarfile.open(fileobj=io.BytesIO(packed.stdout)) as archive:
        for member in archive.getmembers():  # plain .png files only, by base name: the host is not trusted with paths
            if member.isfile() and member.name.endswith('.png'):
                target = folder / Path(member.name).name
                target.write_bytes(archive.extractfile(member).read())
                target.chmod(0o600)


def main(argv):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('ids')
    parser.add_argument('--expect-version', default='')
    args = parser.parse_args(argv)
    ids = args.ids.split(',')
    if not ids or any(i not in ROWS for i in ids):
        parser.error('unknown row; the rows are %s' % ', '.join(ROWS))
    began = time.monotonic()
    run = edges = None
    log = failure = ''
    machines = None
    try:
        with fx.Machines() as machines:
            try:
                run, edges, log = canary_run(machines, args.expect_version)
            except Exception as error:  # noqa: BLE001 the fixture failed: every row FAILs with the reason, never a silent skip
                failure = '%s: %s' % (type(error).__name__, error)
    except Exception as error:  # noqa: BLE001 a cleanup step raised
        failure = failure or 'cleanup: %s: %s' % (type(error).__name__, error)
    leftovers = '; '.join(machines.leftovers) if machines else ''
    seconds = round(time.monotonic() - began)
    code = 0
    for row in ids:
        ok, detail = (False, failure) if failure or run is None else row_result(row, run, edges)
        if leftovers:  # a record that stays behind is a harness failure, whatever the browsers saw
            ok, detail = False, '%s; LEFT BEHIND: %s' % (detail[:200], leftovers)
        if not ok:
            code = 1
            detail = detail[:600] + (' log ' + log if log else '')
        print(json.dumps({'check': row, 'status': 'PASS' if ok else 'FAIL', 'seconds': seconds, 'detail': detail}), flush=True)
    return code


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
