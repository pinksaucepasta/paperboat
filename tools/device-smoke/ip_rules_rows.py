#!/usr/bin/env python3
"""C280 / C281: `pb tunnel ip-rules` and `pb preview ip-rules` against the edge, from two real source addresses.

A disposable enrolled machine (reached through --machine-cmd, a command prefix such as
`ssh Linux test VM sudo -n docker exec -u pbt -e HOME=/home/pbt -e XDG_RUNTIME_DIR=/run/user/1000 small-t1`) runs origin_proxy_matrix/app.py
(it answers with the X-Forwarded-For the edge sent) and a tunnel or a preview in front of it. Two observers fetch the public URL:
A runs on this host, B through --observer-b-cmd (e.g. `ssh tester@host.example.test`), so the edge sees two different client addresses.
Checks: show (empty), deny one address, allow-only, each flag replaces only its own list, deny beats allow, `--allow` /0 and a
malformed address are refused and change nothing, a CIDR form, `--clear`. Everything it creates it removes again.

Usage: ip_rules_rows.py --kind tunnel|preview --machine-cmd '<prefix>' --observer-b-cmd '<prefix>' [--pb /home/pbt/.local/bin/pb]
"""
import argparse
import ipaddress
import json
import os
import shlex
import socket
import sys
import threading
import time
from pathlib import Path

from machine_ctl import Failure, Machine, remote, run
# An owner's deny must hold within seconds: the edge refreshes its ingress snapshot every 5 s (IngressRefreshInterval) and the
# server publishes a change at once, so the check allows 15 s from the PUT to the refusal, the same for tunnels and previews.
RULE_BOUND = 15
STABLE = 8  # consecutive matching answers before a rule counts as applied (both edges)
ORIGIN_PORT = '9317'  # the machine's daemon owns 127.100.0.x ports for local access, so the origin binds loopback on this port
PAID_WORKSPACE = os.environ.get('SMOKE_PAID_WORKSPACE', 'paperboat-smoke-paid')  # public TCP tunnels need a paid workspace


# runs on an observer: python3 -c RAW HOST PORT tcp|tls EDGE_IP -> "answered" when the origin behind the edge spoke, "refused" when the edge closed first
RAW = r'''
import socket, ssl, sys
host, port, mode, ip = sys.argv[1], int(sys.argv[2]), sys.argv[3], sys.argv[4]
def why(error):
    sys.stderr.write("%s: %s\n" % (type(error).__name__, error))
stage = "connect"
try:
    s = socket.create_connection((ip, port), timeout=10)
    stage = "after connect"
    if mode == "tls":
        ctx = ssl.create_default_context(); ctx.check_hostname = False; ctx.verify_mode = ssl.CERT_NONE
        try:
            ctx.wrap_socket(s, server_hostname=host); print("answered")
        except (ssl.SSLEOFError, ssl.SSLZeroReturnError) as error:
            why(error); print("refused")  # the edge closed before any byte came back
        except ssl.SSLError:
            # bytes came back that are not TLS: the plain-HTTP origin answered the hello. The text differs by
            # OpenSSL (3.0 WRONG_VERSION_NUMBER, 3.5 RECORD_LAYER_FAILURE), so the class decides, not the text (P7)
            print("answered")
        except OSError as error:
            why(error); print("refused")
    else:
        s.sendall(b"GET / HTTP/1.0\r\n\r\n")
        reply = s.recv(100)
        if reply.startswith(b"HTTP"):
            print("answered")
        else:
            sys.stderr.write("closed with %d bytes\n" % len(reply)); print("refused")
except OSError as error:
    sys.stderr.write(stage + ": "); why(error); print("refused")
'''


def stable_on_each(ips, probe, want, seconds, stable=STABLE, interval=0.2, clock=time.time, extra=180):
    """Asks every edge address in parallel until each has answered `want` (probe(ip) returns (answer, value)) `stable` times in a
    row. The rule applied on an edge when the first answer of that run was asked for: that moment must lie within `seconds`;
    the confirming answers may come later, so an observer that is slow to reach is not measured as a slow rule.
    Returns ({ip: seconds until applied}, {ip: last (answer, value)}); an address missing from the first did not make it."""
    started, applied, last = clock(), {}, {}

    def watch(ip):
        streak, since = 0, 0.0
        while streak < stable:
            asked = clock()
            if asked > started + seconds and (not streak or since > started + seconds or asked > started + seconds + extra):
                return
            last[ip] = probe(ip)
            if last[ip][0] == want:
                since = asked if not streak else since
                streak += 1
            else:
                streak = 0
            time.sleep(interval)
        applied[ip] = round(since - started, 1)

    threads = [threading.Thread(target=watch, args=(ip,)) for ip in ips]
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join()
    return applied, last


def find_url(value):
    if isinstance(value, str):
        return value if value.startswith('https://') else None
    for child in (value.values() if isinstance(value, dict) else value if isinstance(value, list) else []):
        found = find_url(child)
        if found:
            return found
    return None


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--kind', choices=['tunnel', 'preview'], required=True)
    parser.add_argument('--machine-cmd', default='', help='command prefix that runs a command on the machine (not with --windows)')
    parser.add_argument('--windows', action='store_true', help='the machine is the Windows device selected by SMOKE_WINDOWS_SSH and PB_SMOKE_WINDOWS_PB')
    parser.add_argument('--observer-b-cmd', required=True)
    parser.add_argument('--pb', default='/home/pbt/.local/bin/pb', help='pb on the machine (ignored with --windows)')
    parser.add_argument('--output', default='')
    parser.add_argument('--wait', type=int, default=RULE_BOUND, help='seconds a rule may take to reach the edge (the bound of the check)')
    args = parser.parse_args()
    try:
        machine = Machine(args.machine_cmd, args.pb, args.windows)
    except Failure as error:
        parser.error(str(error))
    observer_b = shlex.split(args.observer_b_cmd)
    row = 'C280' if args.kind == 'tunnel' else 'C281'
    name = 'tor-ip-%d-%s' % (int(time.time()), os.urandom(2).hex())  # tunnel names are account-wide
    steps, cleanup, latencies, per_edge = [], [], [], []
    probes = []  # every raw TCP/TLS connection: when (UTC), to which edge, the answer and why it counted as refused

    pb = machine.pb

    def good(*arguments, timeout=180):
        code, value = pb(*arguments, '--json', timeout=timeout)
        if code != 0:
            raise Failure('%s: %s' % (' '.join(arguments), str(value)[:300]))
        return value

    def refused(*arguments):
        code, value = pb(*arguments, '--json')
        if code == 0:
            raise Failure('%s succeeded but must be refused' % ' '.join(arguments))
        return value

    def fetch(observer, url, *headers, resolve=None):
        flags = [x for header in headers for x in ('-H', header)]
        if resolve:
            flags += ['--resolve', '%s:443:%s' % resolve]
        code, out, err = run(remote(observer, ['curl', '-sS', '-m', '25', *flags, '-o', '-', '-w', '\\n%{http_code}', url]), 60)
        body, _, status = out.rpartition('\n')
        return (int(status) if status.strip().isdigit() else 0), body

    def eventually(observer, url, want, label, seconds=None):
        # Each edge applies a rule on its own refresh, and DNS gives both: the answer is pinned to every edge address in turn, and
        # the rule counts as applied only when EVERY edge has answered `want` STABLE times in a row within the bound.
        host = url.split('://', 1)[1].split('/', 1)[0]
        ips = sorted({entry[4][0] for entry in socket.getaddrinfo(host, 443, socket.AF_INET)})
        stable_at, last = stable_on_each(ips, lambda ip: fetch(observer, url, resolve=(host, ip)), want, seconds or args.wait)
        if len(stable_at) < len(ips):
            raise Failure('%s: wanted HTTP %d on every edge within %ds, got %s (stable at %s)' % (label, want, seconds or args.wait, {ip: last[ip][0] for ip in last}, stable_at))
        latencies.append(max(stable_at.values()))
        per_edge.append({'step': label, 'seconds_to_stable_per_edge': stable_at})
        return last[ips[0]]

    def step(label, function):
        started = time.time()
        try:
            function()
            steps.append({'step': label, 'status': 'PASS', 'seconds': round(time.time() - started, 1)})
        except Exception as error:  # noqa: BLE001 - keep going so the cleanup runs and the report shows every failure
            steps.append({'step': label, 'status': 'FAIL', 'seconds': round(time.time() - started, 1), 'detail': str(error)[:400]})

    resource = {}
    try:
        cleanup.append(machine.start_origin(ORIGIN_PORT, 'ip-rules-app'))
        if args.kind == 'tunnel':
            created = good('tunnel', 'create', name, '--port', ORIGIN_PORT, '--duration', '30m', '--wait', '--timeout', '90s', timeout=200)
            resource['id'], resource['url'] = created['tunnel']['id'], created['tunnel']['stable_endpoint']

            def delete():
                code, value = pb('tunnel', 'delete', resource['id'], '--json')
                token = (value.get('confirmation_token') if isinstance(value, dict) else None)
                if token:
                    pb('tunnel', 'delete', resource['id'], '--confirm', token, '--json')
            cleanup.append(delete)
        else:
            created = good('preview', ORIGIN_PORT, '--background', '--ttl', '30m', timeout=200)
            resource['id'] = created.get('id') or (created.get('preview') or {}).get('id')
            resource['url'] = find_url(created)
            if not resource['id'] or not resource['url']:
                raise Failure('preview receipt lacks an id or an https URL: ' + json.dumps(created)[:200])

            def stop():
                pb('preview', 'stop', resource['id'], '--json')
                pb('preview', 'delete', resource['id'], '--json')
            cleanup.append(stop)
        group = [args.kind, 'ip-rules', resource['id']]
        url = resource['url']
        addresses = {}

        def net(address):  # the server stores a single address as its /32 or /128
            return str(ipaddress.ip_network(address, strict=False))

        def lists():
            value = good(*group)
            return sorted(net(x) for x in value.get('allow') or []), sorted(net(x) for x in value.get('deny') or [])

        def baseline():
            for who, observer in (('a', []), ('b', observer_b)):
                status, body = eventually(observer, url, 200, 'baseline ' + who, 180)
                addresses[who] = json.loads(body)['xff'].split(',')[0].strip()
            if addresses['a'] == addresses['b']:
                raise Failure('both observers reach the edge from %s: pick another --observer-b-cmd host' % addresses['a'])
            if lists() != ([], []):
                raise Failure('a new %s starts with ip rules: %s' % (args.kind, lists()))

        def deny_one():
            good(*group, '--deny', addresses['a'])
            if lists() != ([], [net(addresses['a'])]):
                raise Failure('lists after --deny: %s' % (lists(),))
            eventually([], url, 403, 'denied address A')
            eventually(observer_b, url, 200, 'other address B stays allowed')
            # An account's edges refresh their snapshots on their own 5 s ticks, so a second request may still reach an edge that has not
            # applied the rule; the refusal page is held to the same bound as every other answer.
            deadline = time.time() + args.wait
            while True:
                status, body = fetch([], url)
                if status == 403 and 'restricted' in body:
                    break
                if time.time() > deadline:
                    raise Failure('the refusal page does not say the link is restricted (last HTTP %d)' % status)
                time.sleep(1)

        def allow_only_replaces_one_list():
            good(*group, '--allow', addresses['b'])
            if lists() != ([net(addresses['b'])], [net(addresses['a'])]):
                raise Failure('--allow replaced more than the allow list: %s' % (lists(),))
            eventually([], url, 403, 'A is denied')
            eventually(observer_b, url, 200, 'B is allowed')

        def deny_beats_allow():
            good(*group, '--deny', addresses['b'])
            if lists() != ([net(addresses['b'])], [net(addresses['b'])]):
                raise Failure('--deny replaced more than the deny list: %s' % (lists(),))
            eventually(observer_b, url, 403, 'B is both allowed and denied')
            eventually([], url, 403, 'A is not on the allow list')

        def allow_list_only():
            good(*group, '--clear')
            if lists() != ([], []):
                raise Failure('--clear left rules: %s' % (lists(),))
            good(*group, '--allow', addresses['b'])
            eventually(observer_b, url, 200, 'B allowed (allow list only)')
            eventually([], url, 403, 'A not on the allow list')

        def refusals():
            refused(*group, '--allow', '0.0.0.0/0')
            refused(*group, '--deny', 'not-an-address')
            if lists() != ([net(addresses['b'])], []):
                raise Failure('a refused command changed the rules: %s' % (lists(),))

        def cidr_and_clear():
            good(*group, '--clear')
            good(*group, '--deny', str(ipaddress.ip_network(addresses['a'])))
            eventually([], url, 403, 'A denied by its CIDR form')
            eventually(observer_b, url, 200, 'B unaffected by the CIDR')
            good(*group, '--clear')
            if lists() != ([], []):
                raise Failure('--clear left rules')
            eventually([], url, 200, 'A served again after --clear')


        def spoofed_header_is_not_believed():
            good(*group, '--clear')
            good(*group, '--deny', addresses['a'])
            eventually([], url, 403, 'A denied')
            claimed = 'X-Forwarded-For: ' + addresses['b']
            answer = fetch([], url, claimed, 'Forwarded: for=' + addresses['b'], 'X-Real-IP: ' + addresses['b'])
            if answer[0] != 403:
                raise Failure('a denied address naming an allowed one in X-Forwarded-For / Forwarded / X-Real-IP got HTTP %s, want 403: %.120s' % (answer[0], answer[1]))
            good(*group, '--clear')
            good(*group, '--allow', addresses['b'])
            eventually([], url, 403, 'A not on the allow list')
            answer = fetch([], url, claimed)
            if answer[0] != 403:
                raise Failure('an address outside the allow list naming an allowed one in X-Forwarded-For got HTTP %s, want 403: %.120s' % (answer[0], answer[1]))
            good(*group, '--clear')
            eventually([], url, 200, 'A served again after --clear')

        def confirmed(*arguments):
            code, preview = pb(*arguments, '--json')  # a destructive command first answers with its confirmation token (and a non-zero exit)
            if not isinstance(preview, dict) or 'confirmation_token' not in preview:
                raise Failure('%s gave no confirmation token: %s' % (' '.join(arguments), str(preview)[:200]))
            good(*arguments, '--confirm', preview['confirmation_token'])

        def raw_answer(observer, host, port, mode, ip):
            asked = time.time()
            code, out, err = run(remote(observer, ['python3', '-c', RAW, host, str(port), mode, ip]), 60)
            # a probe that did not run (ssh, python) is never a refusal
            answer = out.strip() if code == 0 and out.strip() in ('answered', 'refused') else 'probe error %s %s' % (code, err.strip()[-120:])
            probes.append({'at': time.strftime('%H:%M:%S', time.gmtime(asked)) + ('%.3f' % (asked % 1))[1:], 'seconds': round(time.time() - asked, 3),
                           'from': 'b' if observer else 'a', 'mode': mode, 'port': port, 'edge': ip, 'answer': answer,
                           'why': '' if answer == 'answered' else err.strip()[-200:]})
            return answer

        def raw_protocol(mode):
            suffix = name + '-' + mode
            # a public TCP tunnel is a paid feature (a Free workspace is refused): it runs on the paid workspace; TLS stays on the default one
            ws = ['--workspace', PAID_WORKSPACE] if mode == 'tcp' else []
            if mode == 'tcp':
                made = good(*ws, 'tunnel', 'create', suffix, '--from', 'tcp://127.0.0.1:' + ORIGIN_PORT, '--duration', '30m', '--wait', '--timeout', '90s', timeout=200)
            else:
                made = good('tunnel', 'create', suffix, '--port', ORIGIN_PORT, '--duration', '30m', '--wait', '--timeout', '90s', timeout=200)
            tid = made['tunnel']['id']

            def remove():
                code, value = pb(*ws, 'tunnel', 'delete', tid, '--json')
                token = (value.get('confirmation_token') if isinstance(value, dict) else None)
                if token:
                    pb(*ws, 'tunnel', 'delete', tid, '--confirm', token, '--json')
            cleanup.append(remove)
            if mode == 'tls':
                default = good('tunnel', 'route', 'list', tid)['items'][0]
                confirmed('tunnel', 'route', 'remove', tid, default['id'])
                good('tunnel', 'route', 'add', tid, '--name', 'tls1', '--protocol', 'tls', '--to', 'tcp://127.0.0.1:' + ORIGIN_PORT, '--wait', '--timeout', '90s', timeout=200)
            route = good(*ws, 'tunnel', 'route', 'list', tid)['items'][0]
            host, port = route['host_match']['hostname'], route['public_tcp_port']
            ip_group = [*ws, 'tunnel', 'ip-rules', tid]

            def wait_for(observer, want, label, seconds=None):
                # every edge address must give `want` STABLE times in a row within the bound (each edge applies a rule on its own refresh)
                ips = sorted({entry[4][0] for entry in socket.getaddrinfo(host, port, socket.AF_INET)})
                # paced: a source that opens TLS connections as fast as it can is limited by the edge's flood protection (F8-14)
                stable_at, last = stable_on_each(ips, lambda ip: (raw_answer(observer, host, port, mode, ip), None), want, seconds or args.wait, interval=0.5)
                if len(stable_at) < len(ips):
                    raise Failure('%s: wanted %s on every edge within %ds, got %s' % (label, want, seconds or args.wait, {ip: last[ip][0] for ip in last}))
                per_edge.append({'step': '%s %s' % (mode, label), 'seconds_to_stable_per_edge': stable_at})
            wait_for([], 'answered', 'baseline A', 180)
            wait_for(observer_b, 'answered', 'baseline B', 180)
            good(*ip_group, '--deny', addresses['a'])
            wait_for([], 'refused', 'denied A')
            wait_for(observer_b, 'answered', 'B unaffected')
            good(*ip_group, '--clear')
            good(*ip_group, '--allow', addresses['b'])
            wait_for([], 'refused', 'A not on the allow list')
            wait_for(observer_b, 'answered', 'B allowed')
            good(*ip_group, '--clear')
            wait_for([], 'answered', 'A served after --clear')

        step('baseline: both source addresses served, new resource has no rules', baseline)
        if steps[-1]['status'] != 'PASS':
            raise Failure('the baseline failed: the rule steps need two reachable observers')
        for label, function in (('deny one address: it gets 403, the other 200', deny_one),
                                ('--allow replaces only the allow list', allow_only_replaces_one_list),
                                ('deny beats allow', deny_beats_allow),
                                ('allow list alone admits only its addresses (after --clear)', allow_list_only),
                                ('--allow /0 and a malformed address are refused, rules unchanged', refusals),
                                ('a CIDR form, then --clear serves everyone', cidr_and_clear)):
            step(label, function)
        if args.kind == 'tunnel':
            step('a forwarded-for header naming an allowed address does not admit a denied one', spoofed_header_is_not_believed)
            step('a public TCP tunnel refuses a denied or not-allowed address and serves the other', lambda: raw_protocol('tcp'))
            step('a TLS passthrough tunnel refuses a denied or not-allowed address and serves the other', lambda: raw_protocol('tls'))
    except Exception as error:  # noqa: BLE001
        steps.append({'step': 'fixture', 'status': 'FAIL', 'detail': str(error)[:400]})
    finally:
        while cleanup:
            try:
                cleanup.pop()()
            except Exception as error:  # noqa: BLE001
                print('cleanup failed:', str(error)[:200], file=sys.stderr)
    ok = bool(steps) and all(s['status'] == 'PASS' for s in steps)
    report = {'check': 'ip-rules-rows', 'row': row, 'kind': args.kind, 'status': 'PASS' if ok else 'FAIL', 'bound_seconds': args.wait, 'seconds_until_each_answer_changed': latencies, 'per_edge_seconds_to_stable': per_edge, 'steps': steps, 'raw_probes': probes}
    print(json.dumps(report, indent=1))
    if args.output:
        Path(args.output).write_text(json.dumps(report, indent=1))
    return 0 if ok else 1


if __name__ == '__main__':
    sys.exit(main())
