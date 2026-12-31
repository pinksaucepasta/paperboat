"""G-48: the Free plan's limits and the size and rate bounds hold. Each refusal names its limit and leaves nothing behind;
the sign-in endpoint answers 429 with Retry-After.

PL-10 wraps tools/device-smoke/free_plan.py on this cell's own Free account and paired machine (e2e/fixtures/smokerun.py).
PL-11, PL-13, PL-14 and PL-18 are probed with pb on that machine. Every refusal asserts a non-zero exit, that the refused
thing was not created, and that no raw Go error reached the output. PL-17 runs last: its burst blocks sign-in from this
host's network for about a minute."""
import json
import re
import secrets
import shlex

from e2e.core import config, platforms as P
from e2e.core.meta import golden
from e2e.fixtures import smoke_g48 as S, smokerun
from e2e.suites.golden import common

TEMPORARY_URL = re.compile(r'https://[A-Za-z0-9.-]+\.[a-z]{2,}(?::\d+)?')
TCP_REFUSAL = ('TCP and UDP tunnels need Pro', 'own edge')
TTL_REFUSAL = 'ttl must not exceed 24h'
SYNC_BOUND = 420    # as G-34: the automatic pull of the repository into the machine
CLOSE_BOUND = 300   # a 2 minute temporary tunnel closes, and its URL stops serving, within this
SIGN_IN_WINDOW = 65  # the sign-in limiter's minute for this network, plus margin
BODY = 'PB_G48_TEMPORARY'


def refused(t, result, what):
    """A refused command: non-zero exit, no raw error. -> its output."""
    text = result.stdout + result.stderr
    problem = S.refusal_problem(result.code, text)
    t.check(not problem, f'{what}: {problem}')
    return text


def temporaries(t, machine):
    return [item for item in common.pb_json(t, machine, 'tunnel', 'list', '--json', timeout=60).get('items') or [] if item.get('lease')]


def synced(machine, root, name):
    """The file the repository holds and the one the machine wrote are byte-identical."""
    return machine.sh(f'cmp -s {shlex.quote(root)}/work/cfg/{name} {shlex.quote(root)}/out/{name}', timeout=60).code == 0


@golden('G-48', title='Free plan and size limits refused with the limit named, nothing created; sign-in 429 with Retry-After',
        platforms=(P.LINUX,),
        asserts=['free_plan.py: the paired machine is online with terminal and exec on the Free plan, with no plan gate event',
                 'a public TCP tunnel on the Free plan is refused with the Pro wording, and no tunnel is created',
                 'an ENV name of 129 bytes and an ENV value over 256 KiB are refused and neither is listed; a small ENV value still sets',
                 'a 4.9 MiB config file syncs to the machine; a 5 MiB + 1 byte file does not',
                 'a temporary tunnel with --ttl 25h is refused naming the 24 h maximum and makes no temporary tunnel; a 2 minute temporary tunnel closes on time and its URL stops serving',
                 'a burst of sign-in requests from this network gets 429 rate_limited with a Retry-After of at least 1 s'],
        timeout=2400, needs=['account', 'devices:1'],
        breaks={'machine-offline': 'the machine is taken offline before the Free plan check',
                'small-file-not-pushed': 'the 4.9 MiB file is never pushed, so the sync has nothing to deliver',
                'burst-skipped': 'the sign-in burst is never sent'})
def run(t):
    account = t.account()
    machine = common.single(t, account)
    with t.setup('copy the Free plan check to the machine'):
        staged = smokerun.stage(machine, 'free_plan')
    if t.broken('machine-offline'):
        machine.go_offline()
    with t.setup('a local server for the refused tunnel and the temporary'):
        port = machine.serve_http(BODY)
        t.cleanup(lambda: machine.stop_http(port), 'the local server')

    with t.step('free_plan.py: the paired machine works on the Free plan', independent=True):
        found = smokerun.run(t, machine, staged, 'free_plan', [machine.name], 'free-plan', 600)
        t.equal(found.get('state'), 'free', 'plan state')
        t.equal(found.get('online_with_terminal_exec'), True, 'online with terminal and exec')
        t.equal(found.get('no_plan_gate_events'), True, 'no plan gate events')

    with t.step('a public TCP tunnel is refused on the Free plan, and none is created', independent=True):
        name = t.unique('tcp')
        result = machine.pb('tunnel', 'create', name, '--from', f'tcp://127.0.0.1:{port}', '--wait', '--timeout', '90s',
                            '--json', timeout=150)
        text = refused(t, result, 'the Free public TCP tunnel')
        for phrase in TCP_REFUSAL:
            t.check(phrase in text, f'the refusal does not say {phrase!r}: {text[-400:]}')
        listed = common.pb_json(t, machine, 'tunnel', 'list', '--json', timeout=90)
        t.check(name not in json.dumps(listed), 'a tunnel with the refused name was created')

    with t.setup('the ENV vault of the account on the machine, so a refusal is the limit and not a missing vault'):
        password = t.secret('Pw-' + secrets.token_urlsafe(18))
        machine.pb('env', 'init', '--password-stdin', input=password + '\n', timeout=240).ok()
        machine.pb('env', 'unlock', '--password-stdin', input=password + '\n', timeout=120).ok()

    with t.step('an ENV name over 128 bytes and an ENV value over 256 KiB are refused; a small value still sets',
                independent=True):
        small = machine.pb('env', 'set', 'G48_SMALL', '--value-stdin', input='ok\n', timeout=90)
        t.equal(small.code, 0, f'a small ENV value does not set (the refusals below prove nothing without it): {small.stderr[-300:]}')
        # G48_SMALL goes with the throwaway account at cleanup: `env unset` wants its own confirmation code
        refused(t, machine.pb('env', 'set', S.NAME_129, '--value-stdin', input='x\n', timeout=90), 'an ENV name of 129 bytes')
        refused(t, machine.pb('env', 'set', 'G48_BIG', '--value-stdin', input=S.VALUE_OVER + '\n', timeout=150),
                'an ENV value over 256 KiB')
        listing = machine.pb('env', 'list', '--json', timeout=90).stdout
        t.check(S.NAME_129 not in listing and 'G48_BIG' not in listing, 'a refused ENV name or value is listed')

    root = f'{machine.workdir}/g48-config'
    with t.setup('a config repository with a 4.9 MiB file and a 5 MiB + 1 byte file'):
        machine.sh(S.repo_script(root, ok=not t.broken('small-file-not-pushed')), timeout=900).ok()
        connected = common.pb_json(t, machine, 'config', 'repository', 'connect', f'{root}/repo.git', '--name',
                                   t.unique('g48cfg'), '--json', timeout=120)
        out = f'{root}/out'
        path = machine.pb('config', 'sync', 'path', timeout=60).stdout.strip()
        machine.sh(f'mkdir -p "$(dirname {shlex.quote(path)})" {shlex.quote(out)}', timeout=60).ok()
        machine.sh(f'cat > {shlex.quote(path)}', input=S.machine_file(connected['repository']['display_name'], out).encode(), timeout=60).ok()
        t.cleanup(lambda: machine.sh(f'rm -f {shlex.quote(path)}', timeout=60), 'the config sync file')
        common.config_sync_apply(t, machine)  # the worker starts only on `apply`; a written file alone syncs nothing

    with t.step('a 4.9 MiB config file syncs; a 5 MiB + 1 byte file does not', independent=True):
        t.wait_until(lambda: synced(machine, root, 'ok.bin'), SYNC_BOUND, '4.9 MiB file to sync to the machine', interval=10)
        t.check(machine.sh(f'test -e {shlex.quote(out)}/big.bin', timeout=60).code != 0,
                'the 5 MiB + 1 byte file arrived on the machine')

    with t.step('--ttl above 24h is refused and makes no temporary', independent=True):
        t.equal(len(temporaries(t, machine)), 0, 'temporary tunnels before the refusal')
        text = refused(t, machine.pb('tunnel', str(port), '--ttl', S.TTL_OVER, timeout=60), 'a temporary tunnel with --ttl 25h')
        t.check(TTL_REFUSAL in text, f'the refusal does not name the 24 h maximum: {text[-300:]}')
        t.equal(len(temporaries(t, machine)), 0, 'temporary tunnels after the refusal')

    with t.step('a 2 minute temporary tunnel closes on time and its URL stops serving', independent=True):
        result = machine.pb('tunnel', str(port), '--ttl', '2m', timeout=240)
        t.equal(result.code, 0, f'pb tunnel --ttl 2m exit: {(result.stdout + result.stderr)[-400:]}')
        found = TEMPORARY_URL.search(result.stdout + result.stderr)
        t.check(found, 'pb tunnel printed no public URL')
        url = found[0]
        t.wait_until(lambda: not temporaries(t, machine), CLOSE_BOUND, 'the 2 minute temporary tunnel to leave the list', interval=5)
        t.wait_until(common.gone(url + '/', BODY), CLOSE_BOUND, f'{url} to stop serving after its ttl', interval=5)

    with t.step('sign-in burst: 429 rate_limited with Retry-After from this network', independent=True):
        output = '' if t.broken('burst-skipped') else machine.sh(
            'python3 -I -', input=S.burst_script(config.api_url() + '/v1/auth/workos/state').encode(), timeout=180).output
        burst = S.parse_burst(output)
        t.check(burst, 'no request in the burst of 15 was limited (429)')
        t.check(burst['rate_limited'], 'the 429 body does not say rate_limited')
        t.check(S.retry_after_ok(burst['retry_after']), f'the 429 has no usable Retry-After: {burst["retry_after"]!r}')
        t.pause(SIGN_IN_WINDOW, 'the sign-in limit of this network ends, so the account and its cleanup can sign in again')
