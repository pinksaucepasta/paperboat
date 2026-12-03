"""One proof cell that a Modal sandbox is a working device host: pb installed from the build under test, paired to a
throwaway account, `pb exec` and `pb scp` against a claimed linuxpool host, both ways.

    E2E_MODAL=1 python3 -m e2e.tools.modal_proof [--run-dir DIR] [--build MANIFEST]

It runs the harness's own cell (core/cell.py) with a row made here, so the claim, the sign-up, the install, the pairing
and every cleanup are the ones a golden cell uses. Ends with the sweep of our Modal app: nothing may be left (not with --row: rows may run at once, each ends its own)."""
import argparse
import os
from pathlib import Path
import sys
import time

from e2e.core import cell, meta, platforms as P
from e2e.fixtures import build, modal_host
from e2e.suites.golden import common, sshsetup

ID = 'G-12'  # only the id the cell is filed under; the body is the one below


def body(t):
    account = t.account()
    peer = t.machine(account, 'peer', platform=P.LINUX)  # a claimed linuxpool host
    box = t.machine(account, 'box', platform=P.DEBIAN)   # a Modal sandbox (E2E_MODAL=1)
    with t.setup('pb login on both'):
        common.sign_in(t, peer, account)
        common.sign_in(t, box, account)
    with t.step('the sandbox runs under gVisor and has the build under test'):
        t.note('modal_kernel', box.sh('uname -srv; dmesg 2>/dev/null | head -1').ok().stdout.strip())
        t.note('modal_pb_version', box.pb('--version').stdout.strip())
    for client, target in ((box, peer), (peer, box)):
        label = f'{client.label} -> {target.label}'
        with t.step(f'pb exec ({label})', independent=True):
            done = client.pb('exec', target.name, '--timeout', '60s', '--', 'sh', '-c', 'echo hi; exit 7', timeout=120)
            t.equal(done.code, 7, f'exit code ({done.stderr[-500:]})')
            t.equal(done.stdout.strip(), 'hi', 'stdout')
    sshsetup.ensure_sshd(t, peer)
    sshsetup.ensure_client_tools(t, box)
    for client, target in ((box, peer), (peer, box)):
        label = f'{client.label} -> {target.label}'
        with t.step(f'pb scp up and back ({label})', independent=True):
            remote = t.unique('files')
            local = client.path(client.workdir, remote)
            digest = common.random_file(client, local, 1 << 20)
            t.wait_until(lambda: client.pb('ssh', target.name, '--', f'mkdir {remote}', timeout=90).code == 0, 180,
                         f'pb ssh {target.name}', interval=5)
            t.cleanup(lambda client=client, target=target, remote=remote:
                      client.pb('ssh', target.name, '--', f'rm -rf {remote}', timeout=60).ok(), f'remote directory {remote}')
            t.equal(client.pb('scp', local, f'{target.name}:{remote}/file', timeout=240).code, 0, 'pb scp up')
            back = local + '.back'
            t.equal(client.pb('scp', f'{target.name}:{remote}/file', back, timeout=240).code, 0, 'pb scp down')
            t.equal(client.sha256(back), digest, 'sha256 after the round trip')


def playground(t):
    """One paired sandbox kept for E2E_PLAYGROUND_SECONDS (default 2400): ssh into it with -F <modal-ssh dir>/<label>.conf and
    experiment. Not a row."""
    account = t.account()
    box = t.machine(account, 'box', platform=P.DEBIAN)
    with t.setup('pb login'):
        common.sign_in(t, box, account)
    t.note('playground', f'{box.host.alias}')
    print(f'PLAYGROUND {box.host.alias} {box.name} {box.container}', flush=True)
    time.sleep(int(os.environ.get('E2E_PLAYGROUND_SECONDS') or 2400))


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('--run-dir', type=Path, default=Path.home() / 'e2e-runs' / time.strftime('modal-proof-%Y%m%dT%H%M%SZ', time.gmtime()))
    parser.add_argument('--build', default='')
    parser.add_argument('--playground', action='store_true', help='pair one sandbox and keep it for experiments')
    parser.add_argument('--row', default='', help='run this golden row (e.g. G-03) as it is, on --platform, instead of the proof body')
    parser.add_argument('--platform', default=P.DEBIAN)
    options = parser.parse_args(argv)
    if not modal_host.enabled():
        sys.exit('set E2E_MODAL=1')
    options.run_dir.mkdir(parents=True, exist_ok=True)
    os.environ['E2E_BUILD'] = str(build.ensure(options.run_dir, [options.platform if options.row else P.LINUX, P.DEBIAN], options.build or None))
    if options.playground:
        test = meta.Test(ID, 'playground', (P.LINUX,), ('x',), 3000, ('account', 'devices:1'), {'x': 'x'}, False, __name__, playground)
        meta.load = lambda test_id, name=None: test
        return cell.run_cell(ID, P.LINUX, 1, options.run_dir.name, options.run_dir / 'cell')
    if options.row:
        code = cell.run_cell(options.row, options.platform, 1, options.run_dir.name, options.run_dir / 'cell')
    else:
        test = meta.Test(ID, 'a Modal sandbox as a device host', (P.LINUX,), ('pb exec and pb scp both ways',), 1500,
                         ('account', 'devices:1'), {'x': 'x'}, False, __name__, body)
        meta.load = lambda test_id, name=None: test
        code = cell.run_cell(ID, P.LINUX, 1, options.run_dir.name, options.run_dir / 'cell')
    if options.row:  # several rows may run at once: a sweep would end the others' sandboxes; each cell ended its own
        return code
    left = modal_host.sweep()
    print(f'sweep: ended {left["terminated"]}, left {left["left"]}')
    return code or int(bool(left['left']))


if __name__ == '__main__':
    sys.exit(main())
