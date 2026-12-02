"""G-45: a network drop, a 5 minute network blip and a UDP block on a Linux machine: the work resumes, or fails with one clear error.

Wraps the existing device-smoke checks network_drop.py (a held terminal through a 30 s drop: same shell, input exactly once),
net_blip.py (exec and a native terminal recover within 30 s of a 5 minute blip; doctor is not healthy while it is down) and
udp_blocked.py (exec falls back to TCP when the target blocks UDP) on the cell's own two Linux machines (e2e/fixtures/smoke_g45.py).
The client runs the checks; the cuts are made on the client (network_drop, net_blip) and on the target (udp_blocked) only.

Not wrapped: rebind.py and relay_paths.py need two containers behind a NAT lab on a shared Docker host, not a cell machine, so
they are left to tools/device-smoke. PL-03's `pb doctor`/`status` relay + region + why is not asserted here.
"""
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import smoke_g45
from e2e.suites.golden import common

DROP_SECONDS = 30  # PL-01: the network is down for 30 s while the terminal holds input
BLIP_SECONDS = 300  # F21-48: a 5 minute blip; the check's own bound is 30 s after it returns
RECOVER_SECONDS = 30  # the bound for exec and the native terminal after the network returns
UDP_SECONDS = 90  # the check's own recovery bound for the TCP fallback
SCRIPTS = ('network_drop', 'net_blip', 'udp_blocked')


@golden('G-45', title='network drop, a 5 minute blip and UDP blocked: the work resumes or fails with one clear error',
        platforms=(P.LINUX,),
        asserts=['a held terminal keeps its shell through a 30 s network drop: the same shell, and every typed line arrives exactly once',
                 'during a 5 minute network blip exec to the machine fails and `pb doctor` is not healthy; both work again within 30 s of the network returning, and a native terminal attaches within the same 30 s',
                 'the relay refusal fence of the blip is entered and logged as a diagnostics event (known product gap: regional_recovery.go:910 is a TryWarn, not a diagnostics event)',
                 'with UDP blocked on the target (outbound except DNS and 443), `pb exec` still works over TCP within 90 s, the block is removed, and the enrolled identity is unchanged'],
        timeout=2700, needs=['account', 'devices:2'],
        breaks={'no-drop': 'the terminal is not dropped at all (a zero-second drop), so the check finds no connection failure',
                'target-offline': 'the target is taken offline (every Paperboat service stopped) before the first check'})
def run(t):
    account = t.account()
    (client, target), = common.pairs(t, account)
    with t.setup('copy the smoke checks to the client machine'):
        directory = smoke_g45.stage(client, *SCRIPTS)
    if t.broken('target-offline'):
        target.go_offline()
    drop = 0 if t.broken('no-drop') else DROP_SECONDS
    receipts = {}

    def check(script, args, name, seconds):
        found = smoke_g45.run(client, directory, script, [target.name, *args], name, seconds)
        receipts[name] = found
        return found

    with t.step(f'a held terminal survives a {DROP_SECONDS} s network drop (mid-terminal)', independent=True):
        found = check('network_drop', ['--drop-seconds', drop], 'network-drop', 600)
        drop_asserts(t, found)
    with t.step(f'exec and a native terminal recover after a {BLIP_SECONDS} s blip (mid-exec)', independent=True):
        found = check('net_blip', ['--down-seconds', BLIP_SECONDS], 'net-blip', BLIP_SECONDS + 900)
        blip_asserts(t, found)
    with t.step('the relay refusal fence is logged as a diagnostics event after the blip', independent=True):
        refusal_asserts(t, receipts.get('net-blip', {}))
    with t.step(f'exec works over TCP with UDP blocked on the target (within {UDP_SECONDS} s)', independent=True):
        found = check('udp_blocked', [], 'udp-blocked', UDP_SECONDS + 300)
        udp_asserts(t, found)


def drop_asserts(t, found):
    t.equal(found.get('same_shell'), True, 'the terminal came back in the same shell')
    t.equal(found.get('input_exactly_once'), True, 'every typed line arrived exactly once')


def blip_asserts(t, found):
    t.equal(found.get('exec_while_down'), False, 'exec to the machine fails while the network is down')
    t.check(found.get('doctor_while_down') not in (None, '', 'healthy'),
            f'pb doctor is not healthy while the network is down (said {found.get("doctor_while_down")!r})')
    t.check(found.get('exec_after_s') is not None and found['exec_after_s'] <= RECOVER_SECONDS,
            f'exec works again within {RECOVER_SECONDS} s of the network returning (took {found.get("exec_after_s")!r} s)')
    t.check(found.get('terminal_after_s') is not None and found['terminal_after_s'] <= RECOVER_SECONDS,
            f'a native terminal attaches within {RECOVER_SECONDS} s of the network returning (took {found.get("terminal_after_s")!r} s)')


def refusal_asserts(t, found):
    """Forced refusal runs only from a Windows device (net_blip --refusal-helper), so a Linux run has no refusal evidence:
    the diagnostics event for regional_recovery.go:910 (every relay refused admission) is not written. Failing here is the gap."""
    entries = found.get('refused_fence_entries', 0)
    t.check(isinstance(entries, int) and entries > 0,
            f'no relay refusal fence event in the diagnostics (receipt has refused_fence_entries={entries!r}): '
            'the refusal is a TryWarn at regional_recovery.go:910, not a diagnostics event')


def udp_asserts(t, found):
    t.equal(found.get('block_removed'), True, 'the UDP block was removed from the target')
    t.equal(found.get('enrollment_unchanged'), True, 'the enrolled identity is unchanged')
