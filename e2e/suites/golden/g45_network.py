"""G-45: a network drop, a 5 minute network blip and a UDP block on a Linux machine, and the blip and the relay refusal on a Mac and a Windows PC: the work resumes, or fails with one clear error.

Wraps the existing device-smoke checks network_drop.py (a held terminal through a 30 s drop: same shell, input exactly once),
net_blip.py (exec and a native terminal recover within 30 s of a 5 minute blip; doctor is not healthy while it is down) and
udp_blocked.py (exec falls back to TCP when the target blocks UDP) on the cell's own two Linux machines (e2e/fixtures/smoke_g45.py).
The client runs the checks; the cuts are made on the client (network_drop, net_blip) and on the target (udp_blocked) only.

macOS and Windows: the cell's runner is the client and a Linux peer the target (common.pairs). Only the two net_blip steps run there (the plain
blip and the forced relay refusal, the same typed events: the fence is shared Go code). network_drop and udp_blocked are Linux steps: a note
in the result says so on the other platforms (never a silent pass). The Mac's cut is a pf anchor (the helper passes through it with the egid
`daemon`, tools/device-smoke/network_drop.py); the Windows client is cut by Windows Firewall rules and driven from the controller (winhost.py).

Not wrapped: rebind.py and relay_paths.py need two containers behind a NAT lab on a shared Docker host, not a cell machine, so
they are left to tools/device-smoke. PL-03's `pb doctor`/`status` relay + region + why is not asserted here.
"""
import json

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import smoke_g45
from e2e.suites.golden import common

DROP_SECONDS = 30  # PL-01: the network is down for 30 s while the terminal holds input
BLIP_SECONDS = 300  # F21-48: a 5 minute blip; the check's own bound is 30 s after it returns
RECOVER_SECONDS = 30  # the bound for exec and the native terminal after the network returns
UDP_SECONDS = 90  # the check's own recovery bound for the TCP fallback
SCRIPTS = ('network_drop', 'net_blip', 'udp_blocked')
NOT_RUN = {'network-drop': 'the held-terminal drop is the Linux row\'s step: its cut (host_cut.sh) is a Linux nft cut, and a Windows client needs a container peer (SMOKE_PEER_CUT)',
           'udp-blocked': 'udp_blocked.py blocks UDP with nft on a Linux target; the target of a macOS or Windows cell is its Linux peer, whose block this row does not repeat'}


@golden('G-45', title='network drop, a 5 minute blip and UDP blocked: the work resumes or fails with one clear error',
        platforms=P.HOSTS,
        asserts=['a held terminal keeps its shell through a 30 s network drop: the same shell, and every typed line arrives exactly once (Linux only)',
                 'during a 5 minute network blip exec to the machine fails and `pb doctor` is not healthy; both work again within 30 s of the network returning, a native terminal attaches within the same 30 s, and the daemon records the recovery as a `peer_stream_opened` diagnostics event (stream_open, outcome success) written after the network returned',
                 'when every relay refuses this machine after a 5 minute blip (forced: the endpoint key is rotated through the registration API while only the API is blocked), the fence is recorded as a typed diagnostics event `relay_admission_denied` (peer_transport) when entered and `relay_admission_restored` within 120 s of the API release, and exec and a native terminal recover within 30 s',
                 'with UDP blocked on the target (outbound except DNS and 443), `pb exec` still works over TCP within 90 s, the block is removed, and the enrolled identity is unchanged (Linux only)'],
        timeout=2700, needs=['account', 'devices:2'],
        breaks={'no-refusal': 'the forced relay refusal is not made (a plain blip), so the relays never refuse and no refusal fence is entered',
                'no-drop': 'the terminal is not dropped at all (a zero-second drop), so the check finds no connection failure',
                'target-offline': 'the target is taken offline (every Paperboat service stopped) before the first check'})
def run(t):
    account = t.account()
    client, target = common.pairs(t, account)[0]  # macOS and Windows: the runner as the client, its Linux peer as the target
    linux = client.platform == P.LINUX
    with t.setup('build the relay refusal helper and copy it and the smoke checks to the client machine'):
        directory = smoke_g45.stage(client, *SCRIPTS, files=[(smoke_g45.HELPER, smoke_g45.build_helper(client)),
                                                             *([smoke_g45.CUT_SCRIPT] if linux else [])])
    if t.broken('target-offline'):
        target.go_offline()
    drop = 0 if t.broken('no-drop') else DROP_SECONDS
    receipts = {}

    def check(script, args, name, seconds):
        found = smoke_g45.run(client, directory, script, [target.name, *args], name, seconds, t)
        receipts[name] = found
        t.log(f'{name} receipt: {json.dumps(found)}')  # the measured seconds and events, kept in the transcript
        return found

    if linux:
        with t.step(f'a held terminal survives a {DROP_SECONDS} s network drop (mid-terminal)', independent=True):
            found = check('network_drop', ['--drop-seconds', drop], 'network-drop', 600)
            drop_asserts(t, found)
    else:
        t.note('not run: network-drop', NOT_RUN['network-drop'])
    with t.step(f'exec and a native terminal recover after a {BLIP_SECONDS} s blip (mid-exec)', independent=True):
        found = check('net_blip', ['--down-seconds', BLIP_SECONDS], 'net-blip', BLIP_SECONDS + 900)
        blip_asserts(t, found)
    if linux:
        with t.step(f'exec works over TCP with UDP blocked on the target (within {UDP_SECONDS} s)', independent=True):
            found = check('udp_blocked', [], 'udp-blocked', UDP_SECONDS + 300)
            udp_asserts(t, found)
    else:
        t.note('not run: udp-blocked', NOT_RUN['udp-blocked'])
    refusal = [] if t.broken('no-refusal') else ['--refusal-helper', smoke_g45.helper_path(client, directory)]
    with t.step(f'every relay refuses this machine after a {BLIP_SECONDS} s blip: the refusal fence is entered and cleared, and exec and a terminal recover',
                independent=True):
        found = check('net_blip', ['--down-seconds', BLIP_SECONDS, *refusal], 'net-blip', BLIP_SECONDS + 900)
        refusal_asserts(t, found)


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
    t.check((found.get('peer_streams_after') or 0) > 0,
            f'the daemon recorded the recovery: stream_open/peer_stream_opened (cli/internal/localdaemon/peer_stream.go:172) '
            f'{found.get("peer_streams_after") or 0} time(s) after the network returned; exec took {found.get("exec_after_s")!r} s, '
            f'the terminal {found.get("terminal_after_s")!r} s')


def udp_asserts(t, found):
    t.equal(found.get('block_removed'), True, 'the UDP block was removed from the target')
    t.equal(found.get('enrollment_unchanged'), True, 'the enrolled identity is unchanged')


FENCE_CLEAR_SECONDS = 120  # relay_admission_restored within this long of the API release


def refusal_asserts(t, found):
    t.equal(found.get('forced_refusal'), True, 'the relay refusal was forced (the helper rotated the endpoint key while only the API was blocked)')
    t.check((found.get('refused_fence_entries') or 0) > 0,
            f'every relay refused admission: relay_admission_denied (peer_transport, warning) was recorded when the fence was entered '
            f'(x{found.get("refused_fence_entries") or 0}; cli/internal/peertransport/tailnet/regional_recovery.go:911, relay_admission_events.go)')
    cleared = found.get('refused_fence_clear_s')
    t.check((found.get('refused_fence_clears') or 0) > 0 and cleared is not None and cleared <= FENCE_CLEAR_SECONDS,
            f'relays accepted the machine again: relay_admission_restored (peer_transport, info) was recorded within {FENCE_CLEAR_SECONDS} s of the API '
            f'release (x{found.get("refused_fence_clears") or 0}, after {cleared!r} s)')
    blip_asserts(t, found)
