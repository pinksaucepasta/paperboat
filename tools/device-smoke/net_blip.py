#!/usr/bin/env python3
"""F21-48: after a 5 min network blip the client recovers like the control plane: `pb doctor` stops reporting
healthy within 180 s of the cut, `pb exec` to TARGET fails while the network is down and works again within 30 s of
the network returning, and a native terminal attaches within the same 30 s.

  net_blip.py TARGET [--down-seconds 300]

The blip cuts the CLIENT: network_drop.cut() on Linux and macOS (see network_drop.py), or on a Windows device
(PB_SMOKE_WINDOWS_PB set) winhost's cut_client(), which blocks pb's own traffic there and leaves SSH alone (a cut of the
peer, SMOKE_PEER_CUT, would leave this client's doctor rightly healthy). It is lifted on every exit path and by a
failsafe after down-seconds + 180. A cut that can show what it blocked has to (report "cut"; all but a container's
iptables rule). Prints one JSON line.
"""
import argparse
import datetime
import glob
import json
import os
import re
import socket
import subprocess
import sys
import time
import uuid
from urllib.parse import urlsplit

import cli_credential
import network_drop
from session_cleanup import cleanup
from session_lifecycle import ready
from terminal_lifecycle import Terminal
import windows_target
import winhost

PB = network_drop.PB
RECOVER_SECONDS = 30
DOCTOR_DEADLINE = 180  # doctor must have stopped saying healthy by then (a Linux client: healthy at 90 s, unhealthy by ~170 s)
DOCTOR_PAUSE = 10
DOCTOR_ANSWER_SECONDS = 30  # a run that started by the deadline has this long after it to answer
LATE_SECONDS = 300  # only to tell slow from stuck in the report


def exec_ok(target, timeout=25):
    # a Windows target has no echo program; the platform is asked once, by the precondition, while the network is up
    shell = ['cmd', '/c'] if windows_target.is_windows(PB, target) else []
    try:
        return b'blip-ok' in winhost.run_pb(PB, ['exec', target, '--', *shell, 'echo', 'blip-ok'], timeout).stdout
    except subprocess.TimeoutExpired:  # expected while the network is down
        return False


def doctor_report():
    """What `pb doctor --json` reports: (overall, the checks that did not pass), ('', []) when it gave no report; doctor
    exits non-zero when it is not healthy."""
    try:
        out = winhost.run_pb(PB, ['doctor', '--json'], 120).stdout.decode(errors='replace')
        report = json.loads(out[out.index('{'):])
    except (subprocess.TimeoutExpired, ValueError):
        return '', []
    failing = ['%s=%s' % (c.get('code'), c.get('status')) for c in report.get('checks', []) if c.get('status') != 'pass']
    return report.get('overall', ''), failing


def doctor_flip(cut_at, deadline, expected=None):
    """Ask doctor again and again until it stops saying healthy (or says `expected`) or `deadline` seconds have passed
    since cut_at. A run only counts if it started by then and answered at most DOCTOR_ANSWER_SECONDS after. Returns (last
    overall, seconds it flipped at or None, samples)."""
    samples, overall = [], ''
    while time.monotonic() - cut_at <= deadline:
        overall, failing = doctor_report()
        at = round(time.monotonic() - cut_at, 1)
        samples.append([at, overall, failing])
        if at <= deadline + DOCTOR_ANSWER_SECONDS and (overall == expected if expected else overall not in ('', 'healthy')):
            return overall, at, samples
        time.sleep(DOCTOR_PAUSE)
    return overall, None, samples


def cut_client(seconds, helper_addresses=()):
    """Cut the machine under test; returns (block, failsafe). `helper_addresses`: what the macOS cut leaves reachable for the helper."""
    if network_drop.DEVICE:
        return network_drop.DEVICE.cut_client(seconds), None
    return network_drop.cut(seconds, helper_addresses)


def release_client(block):
    """Lifts the cut; returns what a Unix cut proves at its removal (the Windows cut's proof is read later)."""
    if network_drop.DEVICE:
        block.release()
        return None
    return network_drop.release(block)


def attach(target, name):
    """When a native terminal to target has its shell's prompt and answered a marker (RuntimeError if it never does)."""
    windows = windows_target.is_windows(PB, target)
    terminal = Terminal(winhost.terminal_argv(PB, ['connect', target, '--name', name, '--status-bar', 'off']), env=winhost.terminal_env(PB))
    try:
        ready(terminal, windows)
        return time.monotonic()
    finally:
        terminal.close()


def parse_moment(text):
    return datetime.datetime.fromisoformat(text.replace('Z', '+00:00'))


def events_since(since, pattern='.'):
    """The daemon's diagnostic events written at or after `since` whose line matches the regex `pattern` (on the device for a
    Windows client, else this machine's state directory)."""
    device = network_drop.DEVICE
    if device:
        lines = device.matching_lines(device.runtime_dir().parent / 'state' / 'diagnostics', '*.ndjson', pattern)
    else:
        lines = []
        for path in glob.glob(str(network_drop.DIAGNOSTICS / '*.ndjson')):
            with open(path, errors='replace') as handle:
                lines += [line for line in handle if re.search(pattern, line)]
    cutoff = parse_moment(since)
    events = []
    for line in lines:
        try:
            event = json.loads(line)
            if parse_moment(event['at']) >= cutoff:
                events.append(event)
        except (ValueError, KeyError):
            continue
    return events


def clock():
    """Now, on the machine under test (ISO 8601, UTC)."""
    if network_drop.DEVICE:
        return network_drop.DEVICE.ps('device clock', '[DateTime]::UtcNow.ToString("o")')[1]
    return datetime.datetime.now(datetime.timezone.utc).isoformat()


def peer_streams_since(moment):
    """How many peer streams the daemon opened successfully at or after `moment`: the recovery event of a blip, since none can open
    while the network is down (stream_open / peer_stream_opened, cli/internal/localdaemon/peer_stream.go:172)."""
    return sum(event.get('category') == 'stream_open' and event.get('code') == 'peer_stream_opened'
               and event.get('fields', {}).get('outcome') == 'success' for event in events_since(moment, 'peer_stream_opened'))


FENCE_CLEAR_SECONDS = 120  # the fence asks for a fresh grant on a 2 s..60 s jittered backoff once the API is back: ~10-20 s, worst case ~90 s


def fence_events(since):
    """How often the all-relays-refused state was entered and left: the typed diagnostics events peer_transport /
    relay_admission_denied (warning, once when the fence is entered) and relay_admission_restored (info, when it clears),
    cli/internal/peertransport/tailnet/relay_admission_events.go, written with regional_recovery.go's fence."""
    events = [event for event in events_since(since, 'relay_admission_') if event.get('category') == 'peer_transport']
    proof = [{'at': event['at'], 'code': event['code'], 'severity': event['severity'], 'generation': event.get('fields', {}).get('generation')}
             for event in events]
    return {'entered': sum(e['code'] == 'relay_admission_denied' for e in proof),
            'cleared': sum(e['code'] == 'relay_admission_restored' for e in proof), 'events': proof}


class ApiCut:
    """A Linux or macOS client's cut narrowed, atomically, to the API addresses once the whole-client cut is lifted."""

    def __init__(self, pf_block=None):
        self.pf_block = pf_block  # macOS: the whole cut's pf anchor and failsafe; None on Linux (a nft table)

    def release(self):
        if self.pf_block:
            network_drop.pf_release(self.pf_block)
        else:
            network_drop.unit_cut('remove')


DROP_TO_HELPER = ('import os, sys; user, group = int(sys.argv[1]), int(sys.argv[2]); os.setgroups([]); os.setgid(group); '
                  'os.setuid(user); os.execv(sys.argv[3], sys.argv[3:])')


def helper_run(args, *extra):
    """The refusal helper, outside the cut: a Windows cut only blocks pb.exe; on Linux the cut holds this check's cgroup and
    Paperboat's units, so the helper runs in a transient system unit of the same user (no pb, no cut cgroup); on macOS the
    pf cut matches users, so the helper runs as this user with the egid network_drop.pf_helper_rules lets through."""
    if network_drop.DEVICE:
        return network_drop.DEVICE.run([args.refusal_helper, *extra], timeout=90)
    if network_drop.DARWIN:
        return subprocess.run(['sudo', '-n', 'env', 'HOME=' + os.environ['HOME'], sys.executable, '-c', DROP_TO_HELPER,
                               str(os.getuid()), str(network_drop.HELPER_GID), args.refusal_helper, *extra],
                              capture_output=True, text=True, timeout=90)
    env = ['--setenv=%s=%s' % item for item in os.environ.items() if item[0] == 'HOME' or item[0].startswith(('XDG_', 'PAPERBOAT_'))]
    return subprocess.run(['sudo', '-n', 'systemd-run', '--pipe', '--wait', '--quiet', '--collect', '--uid', str(os.getuid()), *env,
                           args.refusal_helper, *extra], capture_output=True, text=True, timeout=90)


def api_addresses(server):
    """The API host's addresses as the client resolves them."""
    if network_drop.DEVICE:
        device = network_drop.DEVICE
        found = json.loads(device.ps('resolve API on device', '[Net.Dns]::GetHostAddresses($req.host) | ForEach-Object {$_.IPAddressToString} | ConvertTo-Json -Compress',
                                     host=urlsplit(server).hostname)[1])
        return [found] if isinstance(found, str) else found
    return sorted({item[4][0] for item in socket.getaddrinfo(urlsplit(server).hostname, None, proto=socket.IPPROTO_TCP)})


def server_url():
    if network_drop.DEVICE:
        return json.loads((network_drop.DEVICE.runtime_dir() / 'machine-registration.json').read_text())['server_url']
    return cli_credential.server_url()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('target')
    parser.add_argument('--down-seconds', type=int, default=300)
    parser.add_argument('--refusal-helper', help='net-blip-refusal (net-blip-refusal.exe on Windows), built from cli/tools/net-blip-refusal')
    parser.add_argument('--refusal-endpoint', help='exact throwaway CLI endpoint id to rotate and restore (default: the signed-in CLI\'s own)')
    args = parser.parse_args()
    forced = bool(args.refusal_helper)
    strict = forced and bool(network_drop.DEVICE)  # a Windows forced run needs doctor 'unhealthy'; a Linux one, as a plain blip, not healthy
    if args.refusal_endpoint and not forced or forced and not (network_drop.DEVICE or network_drop.UNIT_CUT or network_drop.DARWIN):
        parser.error('forced refusal needs --refusal-helper and a Windows device, a Mac or a Linux machine with systemd units (the cut by unit)')
    if not network_drop.DEVICE:
        network_drop.require_cut_tool()
    network_drop.join_cgroup()
    if not exec_ok(args.target):
        raise SystemExit('precondition: exec to %s does not work before the blip' % args.target)
    name = 'smoke-blip-' + uuid.uuid4().hex[:10]
    report = {}
    since = clock()
    control_block = cut_error = None
    server = addresses = None
    if forced:  # resolved before the cut: a macOS cut lets the helper through to exactly these addresses
        server = server_url()
        addresses = api_addresses(server)
        if not addresses:
            raise SystemExit('the client could not resolve the API address')
    block, failsafe = cut_client(args.down_seconds + 180, addresses or ())
    blocked = True
    try:
        cut_at = time.monotonic()
        if forced:
            if network_drop.DEVICE:  # Windows: only the API stays blocked, from before the whole cut is lifted
                control_block = network_drop.DEVICE.cut_network(args.down_seconds + 180, addresses=addresses)
            endpoint = args.refusal_endpoint
            if not endpoint:
                shown = helper_run(args, '--server', server, '--show')
                if shown.returncode:
                    raise RuntimeError('refusal helper could not name this CLI endpoint: ' + shown.stderr)
                endpoint = json.loads(shown.stdout)['endpoint_id']
            rotation = helper_run(args, '--endpoint', endpoint, '--server', server)
            if rotation.stdout.strip():
                report['refusal_rotation'] = json.loads(rotation.stdout)
            if rotation.returncode:
                raise RuntimeError('forced refusal registration failed: ' + rotation.stderr)
        report['doctor_while_down'], report['doctor_flipped_after_s'], report['doctor_samples'] = doctor_flip(
            cut_at, min(DOCTOR_DEADLINE, args.down_seconds), 'unhealthy' if strict else None)
        report['exec_while_down'] = exec_ok(args.target)
        time.sleep(max(0, args.down_seconds - (time.monotonic() - cut_at)))
        try:
            if forced and network_drop.DARWIN:  # one pf load: the whole cut becomes the API-only cut
                control_block, block, blocked = ApiCut(block), None, False  # released by the finally even if the narrowing fails
                proof = network_drop.pf_api_only(addresses)
            elif forced and not network_drop.DEVICE:  # one transaction: the whole cut becomes the API-only cut
                network_drop.unit_cut('add', 'server', *addresses, failsafe=args.down_seconds + 180, replace=True)
                control_block, proof = ApiCut(), None
            else:
                proof = release_client(block)
            if proof:
                report['cut'] = proof
        except (RuntimeError, subprocess.SubprocessError) as error:  # it did not hold: still measure the recovery, then fail
            report['cut'], cut_error = None, str(error)
        blocked = False
        if forced:
            # Keep only the API blocked: real relays now refuse the cached grants
            # below the floor advanced by the registration API. Never release the
            # API until a fresh diagnostic proves the refusal fence was entered.
            deadline = time.monotonic() + 60
            while True:
                events = fence_events(since)
                if events['entered']:
                    report['refused_fence_entries'] = events['entered']
                    break
                if time.monotonic() >= deadline:
                    raise RuntimeError('forced refusal never engaged the relay fence within 60 s')
                time.sleep(3)
            control_block.release()
            control_block = None
        restored, restored_at = time.monotonic(), clock()  # for a forced run: the API release
        report['exec_after_s'] = None
        while time.monotonic() - restored < RECOVER_SECONDS:
            if exec_ok(args.target, 10):  # short tries: one hung request must not use the whole 30 s
                report['exec_after_s'] = round(time.monotonic() - restored, 1)
                break
            time.sleep(1)
        if report['exec_after_s'] is None:  # the row fails; keep waiting so a slow recovery reads differently from a stuck one
            while time.monotonic() - restored < LATE_SECONDS and not exec_ok(args.target, 10):
                time.sleep(1)
            report['exec_late_s'] = round(time.monotonic() - restored, 1) if time.monotonic() - restored < LATE_SECONDS else None
        else:
            answered = attach(args.target, name)
            report['terminal_after_s'] = round(answered - restored, 1)
            deadline = time.monotonic() + 15  # diagnostics persistence may trail the successful stream
            while not report.get('peer_streams_after') and time.monotonic() < deadline:
                report['peer_streams_after'] = peer_streams_since(restored_at)
                time.sleep(2)
        if forced:
            events = fence_events(since)
            while not events['cleared'] and time.monotonic() - restored < FENCE_CLEAR_SECONDS:
                time.sleep(2)
                events = fence_events(since)
            report['refused_fence_clears'] = events['cleared']
            if events['cleared']:
                first = min(parse_moment(e['at']) for e in events['events'] if e['code'] == 'relay_admission_restored')
                report['refused_fence_clear_s'] = round(max(0.0, (first - parse_moment(restored_at)).total_seconds()), 1)
            report['refusal_fence_events'] = events['events']
            verified = helper_run(args, '--endpoint', endpoint, '--server', server, '--verify')
            if verified.returncode:
                raise RuntimeError('recovered registration verification failed: ' + verified.stderr)
            report['recovered_registration'] = json.loads(verified.stdout)
            if (report['recovered_registration']['key_generation'] !=
                    report['refusal_rotation']['key_generation_restored']):
                raise RuntimeError('recovered authority has not applied the restored registration')
    except (RuntimeError, subprocess.SubprocessError) as error:  # the terminal missed its deadline
        report['terminal_after_s'] = None
        report['error'] = str(error)
    finally:
        if blocked:
            try:
                release_client(block)
            except (RuntimeError, subprocess.SubprocessError) as error:
                print(error, file=sys.stderr, flush=True)
        if control_block is not None:
            control_block.release()
        if failsafe is not None and failsafe.poll() is None:
            failsafe.terminate()
        try:
            cleanup(PB, args.target, name)
        except Exception:
            pass
    if network_drop.DEVICE:  # read after the recovery timings: reading the capture and the event log takes a while
        try:
            report['cut'] = block.proof()
        except RuntimeError as error:
            report['cut'] = None
            report['error'] = ' '.join(filter(None, (report.get('error'), str(error))))
    if cut_error:
        report['error'] = ' '.join(filter(None, (report.get('error'), cut_error)))
    ok = (report.get('doctor_flipped_after_s') is not None and report.get('exec_while_down') is False and not cut_error
          and (not network_drop.DEVICE or bool(report.get('cut')))
          and report.get('exec_after_s') is not None and report['exec_after_s'] <= RECOVER_SECONDS
          and report.get('terminal_after_s') is not None and report['terminal_after_s'] <= RECOVER_SECONDS
          and report.get('peer_streams_after', 0) > 0)
    if forced:
        ok = (ok and (report.get('doctor_while_down') == 'unhealthy' or not strict)
              and report.get('refused_fence_entries', 0) > 0 and report.get('refused_fence_clears', 0) > 0)
    print(json.dumps({'check': 'net-blip', 'target': args.target, 'down_seconds': args.down_seconds,
                      'started_at': since, 'forced_refusal': forced,
                      'status': 'PASS' if ok else 'FAIL', **report}), flush=True)
    return 0 if ok else 1


if __name__ == '__main__':
    sys.exit(main())
