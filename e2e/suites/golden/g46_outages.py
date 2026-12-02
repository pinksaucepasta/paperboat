"""G-46: the control plane is unreachable (cut on the cell's own hosts only), and later a pb install over an install.

Wraps tools/device-smoke/control_outage.py (Linux), control_outage_mac.py / control_outage_windows.py (macOS, Windows)
and update_outage.py as they are; one step per smoke check. The cut is the smoke's own: a blackhole route (Linux), a
pf rule (Mac) or a firewall block (Windows) on the cell's machines and containers, for the API addresses only. The real
server, edges and relays are never stopped, paused, redeployed or drained.

Not run, and recorded in the result: ssh_control_outage.sh (it enrols its containers from a signed-in operator CLI and
cleans up as the operator, which a throwaway account cannot do) and a server redeploy (would restart the real server).
"""
import os
import re
import shlex
import subprocess
from types import SimpleNamespace
from urllib.parse import urlsplit

from e2e.core import config, platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.fixtures import build, smoke_g46 as S

OUTAGE_SECONDS = int(os.environ.get('E2E_G46_OUTAGE_SECONDS') or 660)  # PL-05: ten minutes and a little more
RECOVERY_BOUND = 180   # seconds from the end of the cut to a healthy pb status (the smoke's own bound)
CUT_TTL = 900          # the cut machine lifts its own rule after this, whatever happens to the cell
PEER = 'rel-sco-a'     # control_outage.py names its containers rel-sco-a, -b, -r
LINUX_NAMES = ('rel-sco-a', 'rel-sco-b', 'rel-sco-r')
SKIPPED = {
    'skip_ssh_control_outage_sh': 'ssh_control_outage.sh enrols its containers from a signed-in operator CLI and revokes '
                                  'them as the operator; the cell has a throwaway account. control_outage.py checks '
                                  'new pb ssh during the cut.',
    'skip_pl09_server_redeploy': 'a server redeploy restarts the real rehearsal server; recovery after the control '
                                 'plane returns is asserted by the drill instead.',
}


def api_addresses(host, name):
    """The IPv4 addresses the docker host resolves for the API name (the smoke cuts exactly these)."""
    done = host.sh(f"getent ahostsv4 {shlex.quote(name)} | awk '{{print $1}}' | sort -u", timeout=60)
    ips = [line for line in done.stdout.split() if re.fullmatch(r'\d{1,3}(?:\.\d{1,3}){3}', line)]
    if done.code or not ips:
        raise V.SetupError(f'{name} does not resolve on the docker host: {done.output[-300:]}')
    return ips


def pair_container(t, host, container, binary, token_command):
    """tools/probe/canary-setup.sh: a systemd container on the cell's host, paired as `container`."""
    env = dict(os.environ, TOKEN_CMD=token_command)
    done = subprocess.run(['sh', str(config.REPO / 'tools' / 'probe' / 'canary-setup.sh'), host.host.alias, container,
                           container, binary], env=env, capture_output=True, text=True, timeout=900,
                          stdin=subprocess.DEVNULL, check=False)
    t.log(f'canary-setup {container} exit={done.returncode}\n{(done.stdout + done.stderr)[-3000:]}')
    if done.returncode:
        raise V.SetupError(f'could not pair the container {container}: {(done.stderr or done.stdout)[-400:]}')


def exec_works(subject, target, marker):
    def probe():
        done = subject.pb('exec', target, '--', 'echo', marker, timeout=90)
        assert done.code == 0 and marker in done.stdout, f'exit {done.code}: {(done.stdout + done.stderr)[-300:]}'
        return True
    return probe


def healthy(subject):
    def probe():
        done = subject.pb('status', timeout=60)
        text = done.stdout + done.stderr
        assert done.code == 0 and 'Control plane is unavailable' not in text and 'Daemon: ready' in text, text[-300:]
        return True
    return probe


def cut_subject(t, subject, ips, port, late, broken):
    """Linux only: the machine under test loses its route to the control plane (iptables on its own host), and what
    a user can still do, and what fails, is judged from it."""
    def root(script):
        return subject.sh('sudo -n sh -c ' + shlex.quote(script), timeout=60)
    cut = ips if not broken else ['192.0.2.1']
    t.cleanup(lambda: root(S.cut_script(cut, port, 0, lift_only=True)).ok(), f'lift the control-plane cut on {subject.label}')
    with t.step('the subject loses its route to the control plane (its own iptables, lifted by its own timer)'):
        done = root(S.cut_script(cut, port, CUT_TTL))
        t.check(done.code == 0 and 'CUT' in done.stdout, f'iptables on {subject.label}: {done.output[-300:]}')
    with t.step('during the cut pb status says the control plane is unavailable', independent=True):
        def says():
            text = (lambda done: done.stdout + done.stderr)(subject.pb('status', timeout=60))
            assert 'Control plane is unavailable' in text, text[-300:]
            return True
        t.wait_until(says, 120, 'pb status to name the unavailable control plane', interval=10)
    with t.step('during the cut a new pb exec to a paired machine still runs', independent=True):
        t.wait_until(exec_works(subject, PEER, 'g46-cut'), 120, 'a new exec from the host\'s own rules', interval=10)
    with t.step('during the cut a control-plane action fails in words, not as a Go error', independent=True):
        done = subject.pb('machine', 'add', '--name', t.unique('g46x'), '--json', timeout=90)
        ok, why = S.clear_failure(done.code, done.stdout + done.stderr)
        t.check(ok, why)
    if not late:
        root(S.cut_script(cut, port, 0, lift_only=True)).ok()
    with t.step(f'within {RECOVERY_BOUND} s of the cut ending pb status is healthy and a new exec runs', independent=True):
        t.wait_until(healthy(subject), RECOVERY_BOUND, 'pb status healthy again', interval=5)
        t.wait_until(exec_works(subject, PEER, 'g46-back'), RECOVERY_BOUND, 'a new exec after the cut', interval=5)


def linux_flow(t, account, host, subject, shared, broken):
    state = shared.work / 'state.json'
    env = {'CONTROL_OUTAGE_STATE': str(state)}
    alias = host.host.alias

    def remove():
        if state.exists():
            S.run(t, 'control_outage.py', ['cleanup', '--host', alias], shared.work / 'cleanup', env, 900)
            state.unlink(missing_ok=True)
        else:  # a setup that stopped before it wrote its state still created containers
            host.sh('sudo -n docker rm -f ' + ' '.join(LINUX_NAMES), timeout=120).ok()
    t.cleanup(remove, 'revoke the three containers\' machines and remove the containers')
    with t.step('three containers on the host are paired to the account (control_outage.py setup)'):
        with S.TokenServer(account.enrollment_token, LINUX_NAMES) as server:
            code, _, tail = S.run(t, 'control_outage.py', ['setup', '--host', alias, '--binary', shared.binary,
                                                            '--token-cmd', server.command()], shared.work / 'setup', env, 2400)
        if code or not state.exists():
            raise V.SetupError(f'control_outage.py setup exit {code}: {tail}')
    with t.step('before the cut the subject reaches the paired container'):
        t.wait_until(exec_works(subject, PEER, 'g46-before'), 180, 'a first exec', interval=10)
    drill = ['drill', '--host', alias, '--api-ip', S.sandbox_ips(shared.ips, broken['plane-not-cut']),
             '--outage-seconds', str(OUTAGE_SECONDS), '--redact', shared.api_host]
    code, checks, tail = S.run(t, 'control_outage.py', drill, shared.work / 'drill', env, OUTAGE_SECONDS + 2400)
    S.assert_checks(t, 'control_outage.py drill', code, checks, tail)
    t.note('skip_revoke_phase', 'control_outage.py revoke needs a freshly paired, unrevoked r; the drill revokes r, and a '
                                'second pairing would be a second setup in the cell')
    cut_subject(t, subject, shared.ips, shared.port, broken['restore-late'], broken['plane-not-cut'])
    # last: an install over the install interrupts exec for a moment (and nothing after this needs the containers)
    code, checks, tail = S.run(t, 'update_outage.py', ['--host', alias], shared.work / 'update', env, 900)
    S.assert_checks(t, 'update_outage.py', code, checks, tail)


def device_flow(t, account, host, subject, shared, broken):
    """macOS and Windows: the subject is the machine behind the cut; two containers on the Linux host are its peers."""
    alias, windows = host.host.alias, subject.platform == P.WINDOWS
    left, right = t.unique('g46l'), t.unique('g46r')
    t.cleanup(lambda: host.sh(f'sudo -n docker rm -f {left} {right}').ok(), 'remove the two peer containers')
    with t.step('two containers on the Linux host are paired to the account (tools/probe/canary-setup.sh)'):
        with S.TokenServer(account.enrollment_token, (left, right)) as server:
            for container in (left, right):
                pair_container(t, host, container, shared.binary, server.command())
    env = {'OUTAGE_L': left, 'OUTAGE_R': right}
    server_url = 'http://localhost' if broken['plane-not-cut'] else config.api_url()
    if windows:
        script = 'control_outage_windows.py'
        env.update(SMOKE_WINDOWS_SSH=subject.host.alias, SMOKE_WINDOWS_PASSWORD='', OUTAGE_WINDOWS_NAME=subject.name,
                   PB_SMOKE_WINDOWS_PB=subject.exe())
        target = []
    else:
        script = 'control_outage_mac.py'
        target = ['--mac', subject.host.alias, '--name', subject.name]
    common = ['--host', alias, '--server', server_url, *target, '--redact', shared.api_host]
    for phase, extra, seconds in (('drill', ['--outage-seconds', str(OUTAGE_SECONDS)], OUTAGE_SECONDS + 2400),
                                  ('revoke', [], 1500), ('revoked', [], 1200)):
        code, checks, tail = S.run(t, script, [phase, *common, *extra], shared.work / phase, env, seconds)
        S.assert_checks(t, f'{script} {phase}', code, checks, tail)
    t.note('skip_clear_message', f'the "fails in words" check cuts the subject itself and is made on the Linux cell; '
                                 f'{subject.platform} runs the smoke\'s checks')
    with t.step('pb install over the install keeps exec dark for one short window (update_outage.py)', independent=True):
        if windows:
            staged = subject.stage_build(build.manifest())
            t.cleanup(lambda: subject.sh(f"Remove-Item -Force -ErrorAction SilentlyContinue '{staged}'"), 'remove the staged build')
            more = ['--target-ssh', subject.host.alias, '--target-windows', staged]
        else:
            subject.stage_build(build.manifest(), '/tmp/pb-new')
            subject.sh('cp /tmp/pb-new "$HOME/pb-new" && chmod 755 "$HOME/pb-new"').ok()
            t.cleanup(lambda: subject.sh('rm -f /tmp/pb-new "$HOME/pb-new"'), 'remove the staged build')
            more = ['--target-ssh', subject.host.alias]
        code, checks, tail = S.run(t, 'update_outage.py', ['--host', alias, '--target-name', subject.name,
                                                           '--probe-ct', left, *more], shared.work / 'update', env, 900)
        S.assert_checks(t, 'update_outage.py', code, checks, tail)


@golden('G-46', title='Control plane unreachable on the cell\'s own hosts: sessions keep working, new actions fail in words, '
                      'recovery in bound', platforms=P.HOSTS,
        asserts=['with the API addresses cut (blackhole route, pf rule or firewall block on the cell\'s own machines only), '
                 'long exec sessions started before the cut keep running and finish with their output',
                 'new exec, pb connect terminal and pb ssh start from the host\'s access rules at 30 s, 5 min and the end '
                 'of the cut; a user revoked before the cut is still refused',
                 'pb status shows "Control plane is unavailable" during the cut and is healthy again within 180 s of its end',
                 'Linux: a control-plane action (pb machine add) during the cut fails in words and never prints a Go error',
                 'macOS, Windows: a user revoked during the cut is refused once the connection returns, and stays refused',
                 'a pb install over an install keeps exec dark for one short window (update_outage.py)'],
        timeout=3500, needs=['account', 'devices:2'],
        breaks={'plane-not-cut': 'the addresses that are cut are not the API\'s, so nothing is cut',
                'restore-late': 'Linux: the subject\'s route is not given back before the recovery bound is judged'})
def run(t):
    account = t.account()
    host = t.device('docker-host', platform=P.LINUX)
    subject = t.machine(account, 'subject')  # a Mac or Windows machine is claimed last
    broken = {name: t.broken(name) for name in ('plane-not-cut', 'restore-late')}
    for key, why in SKIPPED.items():
        t.note(key, why)
    shared = SimpleNamespace(work=t.dir / 'smoke', api_host='', port=443, ips=[], binary='')
    with t.step('the docker host runs containers and resolves the API addresses'):
        api = urlsplit(config.api_url())  # not in setup: setup must survive a harness without the API configured
        shared.api_host, shared.port = api.hostname or '', api.port or 443
        info = host.sh('sudo -n docker info --format {{.ServerVersion}}', timeout=90)
        if info.code:
            raise V.SetupError(f'docker is not usable on {host.label}: {info.output[-300:]}')
        shared.ips = api_addresses(host, shared.api_host)
        shared.binary = str(host.binary_for_host(build.manifest()))
        t.note('api_addresses_cut', len(shared.ips))
    (linux_flow if subject.platform == P.LINUX else device_flow)(t, account, host, subject, shared, broken)
