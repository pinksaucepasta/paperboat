#!/usr/bin/env python3
"""Public raw TCP, UDP and TLS passthrough tunnels end to end on the shared engine path (F20-03).

Runs on an enrolled Linux machine. The public TCP success path runs on the paid team workspace (paperboat-smoke-paid)
from a host given by SMOKE_PAID_TCP_HOST (an ssh command prefix such as `ssh alias`, already signed into that workspace).
Its origin is a throwaway echo listener this run starts on a free loopback port of that host, never a real service such
as sshd, and the echo is checked through the public port. The same tunnel then gets a UDP route to a UDP echo on the same loopback
port: it must get the same public number, and whole packets up to 1,472 bytes must come back. A second tunnel is made with both
protocols in one command, and both must answer at one address and one number. The Free refusal runs first on the local (Free) workspace and must give the upgrade
wording. An HTTP tunnel's default route is replaced by a TLS passthrough route to a TLS origin with its own self-signed
certificate, and the certificate that comes back through the edge is that origin's. Every tunnel this run created is
deleted on every exit path, the paid ones by their IDs only.
"""
import contextlib
import json
import os
from pathlib import Path
import shlex
import socket
import socketserver
import ssl
import subprocess
import tempfile
import threading
import time
import uuid

from install_lifecycle import registration
from machine_ctl import remote, run
from pairing_lifecycle import command_result, confirmed_command, invoke
from preview_lifecycle import exposed
import winhost

# A public TCP tunnel is a paid feature: the success path runs on the paid team workspace; the Free workspace must refuse it.
PAID_WORKSPACE = os.environ.get('SMOKE_PAID_WORKSPACE', 'paperboat-smoke-paid')
PAID_PB = os.environ.get('SMOKE_PAID_TCP_PB', 'pb')  # the pb on that host

# A throwaway echo listener on the host's loopback: it binds a free port for TCP and UDP, writes that port to a file, and
# echoes "echo:<data>".
LISTENER = '''import socket, sys, threading
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(('127.0.0.1', 0))
s.listen(16)
u = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
u.bind(s.getsockname())
def packets():
    while True:
        data, client = u.recvfrom(65535)
        u.sendto(b'echo:' + data, client)
threading.Thread(target=packets, daemon=True).start()
open(sys.argv[1], 'w').write(str(s.getsockname()[1]))
def handle(c):
    with c:
        c.sendall(b'echo:' + c.recv(100))
while True:
    c, _ = s.accept()
    threading.Thread(target=handle, args=(c,), daemon=True).start()
'''


class Echo(socketserver.BaseRequestHandler):
    def handle(self):
        self.request.sendall(b'echo:' + self.request.recv(100))


def retry(action, seconds=60):
    deadline = time.time() + seconds
    while True:
        try:
            return action()
        except OSError:
            if time.time() > deadline:
                raise
            time.sleep(2)


def paid_host_prefix():
    value = os.environ.get('SMOKE_PAID_TCP_HOST', '').strip()
    if not value:
        raise RuntimeError('set SMOKE_PAID_TCP_HOST to an ssh command prefix (e.g. "ssh alias") signed into the %s workspace, '
                           'or to "env" when this device is the paid host; the public TCP success step cannot run without it'
                           % PAID_WORKSPACE)
    if value == 'env':  # this device is the paid host: its commands run locally (an empty prefix)
        return []
    return shlex.split(value)


def start_paid_echo(prefix):
    """Start LISTENER on the host in the background; returns (pid, port, directory) once it has written its port."""
    script = ('d=$(mktemp -d); nohup python3 -u -c "$1" "$d/port" >/dev/null 2>&1 & p=$!; i=0; '
              'while [ ! -s "$d/port" ] && [ $i -lt 50 ]; do sleep 0.2; i=$((i+1)); done; '
              'echo "$p $(cat "$d/port") $d"')
    code, out, err = run(remote(prefix, ['sh', '-c', script, 'sh', LISTENER]), 60)
    parts = out.split()
    if code != 0 or len(parts) != 3 or not parts[1].isdigit():
        raise RuntimeError('could not start the echo listener on the paid host: %s' % (out + err)[-200:])
    return parts[0], int(parts[1]), parts[2]


def stop_paid_echo(prefix, pid, directory):
    code, out, err = run(remote(prefix, ['sh', '-c', 'kill %s 2>/dev/null; rm -rf "%s"' % (pid, directory)]), 60)
    if code != 0:
        raise RuntimeError('could not stop the echo listener on the paid host: %s' % (out + err)[-200:])


def paid_pb(prefix, *args, timeout=200):
    """Run pb on the paid host in the paid workspace; returns (exit code, parsed JSON or raw text)."""
    code, out, err = run(remote(prefix, [PAID_PB, '--workspace', PAID_WORKSPACE, 'tunnel', *args, '--json']), timeout)
    try:
        return code, json.loads(out)
    except ValueError:
        return code, (out + err)


def tls_origin(directory):
    cert, key = Path(directory) / 'origin.crt', Path(directory) / 'origin.key'
    subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-keyout', str(key), '-out', str(cert),
                    '-days', '2', '-subj', '/CN=smoke-tls-origin'], check=True, capture_output=True)
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(cert, key)
    listener = socket.socket()
    listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    listener.bind(('127.0.0.1', 0))
    listener.listen(8)

    def serve():
        while True:
            try:
                connection, _ = listener.accept()
            except OSError:
                return
            try:
                with context.wrap_socket(connection, server_side=True) as secured:
                    secured.recv(100)
                    secured.sendall(b'tls-origin-ok')
            except (OSError, ssl.SSLError):
                pass

    threading.Thread(target=serve, daemon=True).start()
    return listener


def main():
    binary = winhost.pb_path()
    before = registration()
    suffix = uuid.uuid4().hex[:12]
    created = []  # tunnels on the local (default) workspace
    paid_created = []  # tunnel IDs this run created on the paid workspace (cleanup deletes only these)

    def call(*args):
        return invoke(binary, 'tunnel', *args, '--json', timeout=120)

    echo = socketserver.ThreadingTCPServer(('127.0.0.1', 0), Echo)
    echo.daemon_threads = True
    threading.Thread(target=echo.serve_forever, daemon=True).start()
    stack = contextlib.ExitStack()  # holds the ssh -R forwards on Windows
    echo_port = stack.enter_context(exposed(echo.server_address[1]))
    primary_error = None
    prefix = None
    paid_echo = None  # (pid, port, directory) of the listener this run started on the paid host
    with tempfile.TemporaryDirectory(prefix='paperboat-public-protocols-') as directory:
        origin = tls_origin(directory)
        origin_port = stack.enter_context(exposed(origin.getsockname()[1]))
        try:
            # The Free workspace refuses a public TCP tunnel with the upgrade wording (the edge's own answer, not a plan-limit code).
            refused = command_result(binary, 'tunnel', 'create', 'smoke-tcp-free-' + suffix, '--from',
                                     'tcp://127.0.0.1:%d' % echo_port, '--wait', '--timeout', '90s', '--json', timeout=120)
            if refused.returncode == 0:  # a Free workspace must not get one: remove what it made, then fail
                created.append(json.loads(refused.stdout)['tunnel']['id'])
                raise AssertionError('the Free workspace created a public TCP tunnel')
            text = refused.stdout + refused.stderr
            for phrase in ('Public TCP tunnels need Pro', 'own edge', 'private address'):
                assert phrase in text, ('the Free refusal does not say %r: %s' % (phrase, text[-400:]))

            # The paid success path: on the host given by SMOKE_PAID_TCP_HOST, in the paid workspace (fails clearly when unset).
            prefix = paid_host_prefix()
            paid_echo = start_paid_echo(prefix)
            code, made = paid_pb(prefix, 'create', 'smoke-tcp-' + suffix, '--from', 'tcp://127.0.0.1:%d' % paid_echo[1],
                                 '--wait', '--timeout', '90s')
            assert code == 0 and isinstance(made, dict), ('paid tunnel create failed: %s' % str(made)[-400:])
            paid_created.append(made['tunnel']['id'])
            code, listed = paid_pb(prefix, 'route', 'list', paid_created[-1])
            assert code == 0 and isinstance(listed, dict), ('paid route list failed: %s' % str(listed)[-400:])
            route = listed['items'][0]
            assert route['protocol'] == 'tcp' and route['public_tcp_port'] >= 1024, route
            host = route['host_match']['hostname']

            def through_tcp(host, port):
                with socket.create_connection((host, port), timeout=15) as connection:
                    connection.sendall(b'smoke')
                    return connection.recv(100)
            assert retry(lambda: through_tcp(host, route['public_tcp_port'])) == b'echo:smoke'

            code, added = paid_pb(prefix, 'route', 'add', paid_created[-1], '--name', 'packets', '--protocol', 'udp',
                                  '--to', 'udp://127.0.0.1:%d' % paid_echo[1], '--wait', '--timeout', '90s')
            assert code == 0, ('paid UDP route add failed: %s' % str(added)[-400:])
            code, listed = paid_pb(prefix, 'route', 'list', paid_created[-1])
            assert code == 0 and isinstance(listed, dict), ('paid route list failed: %s' % str(listed)[-400:])
            packets = next(r for r in listed['items'] if r['protocol'] == 'udp')
            assert packets['public_udp_port'] == route['public_tcp_port'], ('TCP and UDP got different numbers', packets, route)

            def through_udp(host, port, size):
                payload = os.urandom(size)
                with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as client:
                    client.settimeout(3)  # an unanswered packet raises TimeoutError, an OSError: retry sends another
                    client.sendto(payload, (host, port))
                    assert client.recv(65535) == b'echo:' + payload, ('a %d-byte UDP packet came back changed' % size)
            for size in (1, 512, 1200, 1467):  # the answer to the last one is 1,472 bytes, a 1500-byte link's largest
                retry(lambda: through_udp(host, packets['public_udp_port'], size))

            # Both at once: one tunnel, one address, one number.
            code, made = paid_pb(prefix, 'create', 'smoke-both-' + suffix, '--tcp', str(paid_echo[1]),
                                 '--udp', str(paid_echo[1]), '--wait', '--timeout', '90s')
            assert code == 0 and isinstance(made, dict), ('paid TCP + UDP tunnel create failed: %s' % str(made)[-400:])
            paid_created.append(made['tunnel']['id'])
            address, _, number = made['tunnel']['stable_endpoint'].rpartition(':')
            assert retry(lambda: through_tcp(address, int(number))) == b'echo:smoke'
            retry(lambda: through_udp(address, int(number), 1200))

            tls = call('create', 'smoke-tls-' + suffix, '--port', str(origin_port), '--wait', '--timeout', '90s')
            created.append(tls['tunnel']['id'])
            default = call('route', 'list', created[-1])['items'][0]
            confirmed_command(binary, 'tunnel', 'route', 'remove', created[-1], default['id'])
            call('route', 'add', created[-1], '--name', 'tls1', '--protocol', 'tls',
                 '--to', 'tcp://127.0.0.1:%d' % origin_port, '--wait', '--timeout', '90s')
            added = call('route', 'list', created[-1])['items']
            assert [r['protocol'] for r in added] == ['tls'] and added[0]['public_tcp_port'] == 443, added
            tls_host = added[0]['host_match']['hostname']
            client = ssl.create_default_context()
            client.check_hostname, client.verify_mode = False, ssl.CERT_NONE

            def through_tls():
                with socket.create_connection((tls_host, 443), timeout=15) as plain:
                    with client.wrap_socket(plain, server_hostname=tls_host) as secured:
                        secured.sendall(b'smoke')
                        certificate = ssl.DER_cert_to_PEM_cert(secured.getpeercert(binary_form=True))
                        return secured.recv(100), certificate
            payload, certificate = retry(through_tls)
            assert payload == b'tls-origin-ok', payload
            # The certificate is the origin's own: the edge passed the TLS session through untouched.
            subject = subprocess.run(['openssl', 'x509', '-noout', '-subject'], input=certificate, text=True,
                                     capture_output=True, check=True).stdout
            assert 'smoke-tls-origin' in subject, subject
        except BaseException as error:
            primary_error = error
            raise
        finally:
            stack.close()
            origin.close()
            echo.shutdown()
            echo.server_close()
            for identifier in paid_created:  # only the tunnel this run created, by its ID, on the paid workspace
                try:
                    code, value = paid_pb(prefix, 'delete', identifier, '--yes')
                    if code != 0:
                        raise RuntimeError('paid tunnel %s was not deleted: %s' % (identifier, str(value)[-200:]))
                except BaseException:
                    if primary_error is None:
                        raise
                    print(json.dumps({'check': 'tunnel-public-protocols', 'cleanup': 'failed', 'tunnel': identifier}), flush=True)
            if paid_echo is not None:  # the throwaway listener, stopped by its PID and removed on every exit path
                try:
                    stop_paid_echo(prefix, paid_echo[0], paid_echo[2])
                except BaseException:
                    if primary_error is None:
                        raise
                    print(json.dumps({'check': 'tunnel-public-protocols', 'cleanup': 'failed', 'echo_pid': paid_echo[0]}), flush=True)
            for identifier in created:
                try:
                    confirmed_command(binary, 'tunnel', 'delete', identifier)
                except BaseException:
                    if primary_error is None:
                        raise
                    print(json.dumps({'check': 'tunnel-public-protocols', 'cleanup': 'failed', 'tunnel': identifier}), flush=True)
    assert registration() == before
    print(json.dumps({'check': 'tunnel-public-protocols', 'status': 'PASS', 'public_tcp_echo': True, 'public_udp_echo': True,
                      'tls_passthrough_origin_certificate': True, 'enrollment_preserved': True}))


if __name__ == '__main__':
    main()
