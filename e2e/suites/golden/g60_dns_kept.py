"""G-60: DNS down, kept address carries the machine (shared/dnscap + cli/internal/dnsfile).

A verified address for each fixed host is kept for a day and persisted in dns.json between processes
(shared/dnscap/cache.go:13-22, cli/internal/dnsfile/file.go). With port 53 dropped on the machine, a restarted
daemon must still reach the API at the kept address (TLS verifies it), and pb ping must work. Linux only: the
drop is an nft output/input drop of tcp/udp port 53 on the machine itself, armed with its own removal timer
(the netblock.py pattern), so it also catches the loopback stub resolver.
"""
import shlex
from urllib.parse import urlsplit

from e2e.core import config, platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.fixtures import netblock
from e2e.suites.golden import common, lifecycle

TABLE = 'pbe2e_g60dns'
SCRIPT = '/var/tmp/pbe2e-g60dns-remove.sh'
TTL = 900
PING_BOUND = 240
API_BOUND = 150


def _removal():
    return '\n'.join(['#!/bin/sh', f'nft delete table inet {TABLE} 2>/dev/null', 'exit 0', ''])


RULES = '\n'.join([
    f'table inet {TABLE} {{',
    '  chain out { type filter hook output priority 0; policy accept;',
    '    udp dport 53 drop; tcp dport 53 drop; }',
    '  chain in { type filter hook input priority 0; policy accept;',
    '    udp sport 53 drop; tcp sport 53 drop; }',
    '}'])


def drop_dns(device):
    """Drop DNS (tcp+udp port 53, both ways) on `device` until lift_dns; the machine arms its own 900 s timer."""
    rules = RULES
    script = '\n'.join([
        'set -eu', 'command -v nft >/dev/null', 'command -v systemd-run >/dev/null', 'umask 077',
        f"cat > {SCRIPT} <<'PBE2E_REMOVE'", _removal() + 'PBE2E_REMOVE',
        f'systemd-run --quiet --collect --unit=pbe2e-g60dns --timer-property=AccuracySec=1s --on-active={TTL}s /bin/sh {SCRIPT}',
        'systemctl is-active --quiet pbe2e-g60dns.timer',
        f"printf '%s\\n' {shlex.quote(rules)} | nft -f -",
        f'nft list table inet {TABLE} >/dev/null', 'echo BLOCKED'])
    done = device.sh(netblock.as_root(script), timeout=120)
    if done.code or done.stdout.strip().splitlines()[-1:] != ['BLOCKED']:
        raise AssertionError(f'could not drop DNS on {device.label} (exit {done.code}): {done.output[-400:]}')


def lift_dns(device):
    # _removal() ends in `exit 0`, so the timer stop is its own script, checked like the removal itself
    device.sh(netblock.as_root(_removal()), timeout=60).ok()
    device.sh(netblock.as_root(f'systemctl stop pbe2e-g60dns.timer 2>/dev/null; rm -f {SCRIPT}'), timeout=60).ok()
    if device.sh(netblock.as_root(f'nft list table inet {TABLE}'), timeout=60).code == 0:
        raise AssertionError(f'the DNS drop table inet {TABLE} is still on {device.label} after lifting it')


def dns_dead(device, host):
    """A fresh resolver lookup of `host` fails on the device (the port-53 drop is really in effect)."""
    probe = (f'import socket,sys\ntry:\n socket.getaddrinfo({host!r}, 443)\nexcept OSError:\n print("dead")\nelse:\n print("alive")')
    done = device.sh('python3 -c ' + shlex.quote(probe), timeout=60)
    return done.code == 0 and done.stdout.strip() == 'dead'


@golden('G-60', title='DNS down: a restarted daemon reaches the API at its kept verified address; ping still works',
        platforms=(P.LINUX,),
        asserts=['with DNS port 53 dropped, a fresh lookup of the API host fails on the machine',
                 'the daemon restarted under the DNS drop comes back (host child up)',
                 'under the DNS drop, `pb team list` answers (a fresh daemon-to-API call at the kept address)',
                 'under the DNS drop, `pb ping` to a paired peer succeeds'],
        timeout=1500, needs=['account', 'devices:2'],
        breaks={'kept-address-blocked': 'the API host addresses are also blocked (netblock) while DNS is down, so no kept dial can land'},
        proof_pending='not yet run live: on 2026-12-11 the pool had no host source and every claim timed out before a cell started; qualify in the stacked run')
def run(t):
    account = t.account()
    subject = t.machine(account, 'subject')
    peer = t.machine(account, 'peer')
    api_host = urlsplit(config.api_url()).hostname
    api_addresses = netblock.resolve(subject, [api_host])  # before any block: DNS still works
    # what a sabotage block may never take: ssh, gateway and the controller's way in (the API host itself is the target)
    keep = {address: why for address, why in netblock.needed([subject], netblock.protected_names()).items()
            if 'ssh' in why or 'gateway' in why or 'controller' in why}

    with t.step('baseline under working DNS: team list and ping warm the kept addresses'):
        common.pb_json(t, subject, 'team', 'list', '--json', timeout=120)
        subject.pb('ping', peer.name, '--timeout', '90s', timeout=180).ok()

    t.cleanup(lambda: lift_dns(subject), 'lift the DNS drop on the subject')
    drop_dns(subject)

    with t.step('DNS port 53 dropped: a fresh lookup of the API host fails'):
        t.wait_until(lambda: dns_dead(subject, api_host), 60, 'API host lookup to fail under the drop', interval=2)

    def team_list_answers():
        done = subject.pb('team', 'list', '--json', timeout=60)
        assert done.code == 0, f'pb team list exit {done.code}: {(done.stderr or done.stdout)[-400:]}'
        return True

    with t.step('daemon restarted under the DNS drop: kept address carries API calls and ping', independent=True):
        if t.broken('kept-address-blocked'):
            # The kept address itself is unreachable: the step below must FAIL, not pass on a live lookup.
            refused = [address for address in api_addresses if address in keep]
            if refused:
                raise V.SetupError(f'the kept API address {refused} is also {keep[refused[0]]}: the sabotage may not cut it')
            with netblock.blocked(t, subject, api_addresses, 'sabotage: the kept API address is blocked too', ttl=TTL):
                subject.daemon_restart()
                lifecycle.host_up(t, subject)
                t.wait_until(team_list_answers, API_BOUND, 'pb team list under kept-address block', interval=5)
                t.wait_until(lambda: subject.pb('ping', peer.name, '--timeout', '60s', timeout=90).code == 0,
                             PING_BOUND, 'pb ping under kept-address block', interval=5)
            return
        subject.daemon_restart()
        lifecycle.host_up(t, subject)
        t.wait_until(team_list_answers, API_BOUND, 'pb team list at the kept address under DNS drop', interval=5)
        t.wait_until(lambda: subject.pb('ping', peer.name, '--timeout', '60s', timeout=90).code == 0,
                     PING_BOUND, 'pb ping at the kept address under DNS drop', interval=5)
        t.check(dns_dead(subject, api_host), 'the API host lookup works again before the drop was lifted')
