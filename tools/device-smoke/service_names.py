#!/usr/bin/env python3
"""Port services (`pb service publish/ls/unpublish` of a port, `pb port front-desk`): run on the HOST machine; VIEWER is another machine of the account.

  python3 service_names.py VIEWER [--shadow-machine NAME] [--late-machine NAME]

The host serves two synthetic pages, names them from the host, and the viewer (nothing configured there) fetches each
address over HTTPS with normal certificate verification through `pb exec VIEWER -- curl`. Unix or Windows host (PB_SMOKE_WINDOWS_PB set: run from the
controller, the origin servers run there with python, see winorigin.py); the viewer needs curl. --shadow-machine NAME (an existing machine of the account) also
checks that a top-level name equal to a machine is refused. --late-machine NAME (a spare machine of the account, not the
host or the viewer) is renamed to an existing top-level name for the check and renamed back: the name must show shadowed
and the viewer must reach that machine's own page, not the named port.
"""
import argparse
import contextlib
import json
import re
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import uuid
from pathlib import Path

import winhost
import winorigin
from install_lifecycle import registration
from pairing_lifecycle import command_result

BINARY = winhost.pb_path()


def pb(*arguments, timeout=120):
    result = command_result(BINARY, *arguments, timeout=timeout)
    try:
        body = json.loads(result.stdout)
    except ValueError:
        body = None
    data = body.get('data', body) if isinstance(body, dict) and 'ok' in body else body
    code = body['error'].get('code') if isinstance(body, dict) and isinstance(body.get('error'), dict) else None
    return result.returncode, data, code, result.stderr


def pb_ok(*arguments):
    status, data, code, stderr = pb(*arguments)
    if status:
        raise RuntimeError('pb %s failed (%s)' % (' '.join(arguments[:4]), code or stderr[-200:]))
    return data


def free_port():
    with socket.socket() as probe:
        probe.bind(('127.0.0.1', 0))
        return probe.getsockname()[1]


@contextlib.contextmanager
def page(root, marker):
    target = winhost.device()
    if target:
        with winorigin.origin(target, winorigin.PAGE, marker) as port:
            yield int(port)
        return
    directory = Path(tempfile.mkdtemp(dir=root))
    (directory / 'who').write_text(marker)
    port = free_port()
    server = subprocess.Popen([sys.executable, '-m', 'http.server', str(port), '--bind', '127.0.0.1', '--directory', str(directory)],
                              stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        yield port
    finally:
        server.terminate()
        try:
            server.wait(timeout=10)
        except subprocess.TimeoutExpired:
            server.kill()


def fetch(viewer, address, expected, wait=90, path='/who', curl=('-fsS',)):
    """curl on the viewer until the address answers `expected` (a string, or a function of the body); the guard
    publishes new names within seconds."""
    matches = expected if callable(expected) else (lambda body: body == expected)
    deadline, last = time.monotonic() + wait, ''
    while True:
        result = command_result(BINARY, 'exec', viewer, '--timeout', '30s', '--', 'curl', *curl, '--noproxy', '*',
                                '--max-time', '10', 'https://' + address + path, timeout=60)
        last = result.stdout.strip() or result.stderr.strip()[-200:]
        if result.returncode == 0 and matches(result.stdout.strip()):
            return
        if time.monotonic() >= deadline:
            raise RuntimeError('%s answered %r, wanted %r' % (address, last, expected))
        time.sleep(3)


def version(viewer=None):
    words = ['sh', '-c', '"/usr/local/bin/pb" --version']
    if viewer:
        result = command_result(BINARY, 'exec', viewer, '--timeout', '30s', '--', *words, timeout=60)
    else:
        result = command_result(BINARY, '--version')
    text = result.stdout.strip()
    banner = re.search(r'Version (\S+)', text)  # pb prints its banner when it has a console, as on Windows
    return (banner.group(1) if banner else text) if result.returncode == 0 else 'unknown'


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('viewer')
    parser.add_argument('--shadow-machine')
    parser.add_argument('--late-machine')
    args = parser.parse_args()
    before = registration()
    machines = pb_ok('machine', 'list', '--all', '--json')
    machines = machines.get('machines', machines.get('items', [])) if isinstance(machines, dict) else machines
    host = next(m['alias'] for m in machines if m['id'] == before['machine_id'])
    assert any(m['alias'] == args.viewer for m in machines), 'the viewer is not a machine of this account'
    domain = pb_ok('config', 'local-access', 'show', '--json')['domain']
    prefix = 'pn' + uuid.uuid4().hex[:6]
    steps, created, failure, renamed = {}, [], None, None
    root = tempfile.mkdtemp(prefix='pb-service-names-')

    def step(name, action):
        try:
            action()
            steps[name] = 'PASS'
        except Exception as error:
            steps[name] = 'FAIL: ' + str(error)[:300]
            raise

    def publish(name, port, scope='machine'):
        """publish a port service on the host (scope: machine, all-machines or top-level); returns its id"""
        record = pb_ok('service', 'publish', host, str(port), '--name', name, '--scope', scope, '--json')
        created.append(record['id'])
        return record

    try:
        with page(root, 'portA') as a, page(root, 'portB') as b:
            def names():
                publish('app', a)
                publish(prefix + 'all', a, 'all-machines')
                publish(prefix + 'all', b)
                publish(prefix + 'top', a, 'top-level')
                pb_ok('port', 'front-desk', host, str(a), 'http')
                status, record, code, _ = pb('service', 'publish', host, str(a), '--name', args.viewer, '--scope', 'top-level', '--json')
                if status == 0:
                    created.append(record['id'])
                assert status != 0 and code == 'name_is_machine', 'a top-level name equal to a machine was not refused (%s)' % code
            step('set_names', names)
            for name, address, expected in [
                    ('machine_name', 'app.%s.%s' % (host, domain), 'portA'),
                    ('machine_beats_all_machines', '%sall.%s.%s' % (prefix, host, domain), 'portB'),
                    ('top_level', '%stop.%s' % (prefix, domain), 'portA'),
                    ('port_number', '%d.%s.%s' % (a, host, domain), 'portA'),
                    ('front_desk', 'zz%s.%s.%s' % (prefix, host, domain), 'portA')]:
                step('viewer_' + name, lambda address=address, expected=expected: fetch(args.viewer, address, expected))

            def listing():
                records = pb_ok('service', 'ls', '--json')
                records = records.get('items', records) if isinstance(records, dict) else records
                top = [r for r in records if r['name'] == prefix + 'top']
                assert len(top) == 1 and top[0]['shadowed'] is False, 'the top-level record is missing or shadowed'
            step('list', listing)
            if args.shadow_machine:
                def shadow():
                    name = args.shadow_machine
                    assert any(m['alias'] == name for m in machines), 'the shadow machine is not in the account'
                    status, record, code, _ = pb('service', 'publish', host, str(a), '--name', name, '--scope', 'top-level', '--json')
                    if status == 0:
                        created.append(record['id'])
                    assert status != 0 and code == 'name_is_machine', 'a machine-named top-level name was accepted'
                step('shadow_refused', shadow)
            if args.late_machine:
                def late():
                    nonlocal renamed
                    spare = next((m for m in machines if m['alias'] == args.late_machine), None)
                    assert spare and args.late_machine not in (host, args.viewer), 'the late machine must be a third machine'
                    name = prefix + 'top'
                    pb_ok('machine', 'rename', spare['id'], name, '--json')
                    renamed = spare
                    records = pb_ok('service', 'ls', '--json')
                    records = records.get('items', records) if isinstance(records, dict) else records
                    top = [r for r in records if r['name'] == name]
                    assert len(top) == 1 and top[0]['shadowed'] is True, 'the top-level record is not shadowed by the machine'
                    fetch(args.viewer, '%s.%s' % (name, domain), lambda body: name in body and 'portA' not in body, path='/')
                step('late_machine_takes_address', late)
    except Exception as error:
        failure = error
        print('service-names: %s' % error, file=sys.stderr)
    finally:
        cleanup = []
        for service_id in reversed(created):
            status, _, _, _ = pb('service', 'unpublish', service_id)
            if status:
                cleanup.append(service_id)
        if renamed:
            status, _, _, _ = pb('machine', 'rename', renamed['id'], renamed['alias'], '--json')
            if status:
                cleanup.append('rename of ' + renamed['alias'])
        status, _, _, _ = pb('port', 'front-desk', host, '80', 'http', '--json')
        if status:
            cleanup.append('front-desk')
        shutil.rmtree(root, ignore_errors=True)
    steps['cleanup'] = 'PASS' if not cleanup else 'FAIL: ' + ', '.join(cleanup)
    ok = failure is None and not cleanup and registration() == before
    print(json.dumps({'check': 'service-names', 'target': args.viewer, 'status': 'PASS' if ok else 'FAIL', 'steps': steps,
                      'versions': {'host': version(), 'viewer': version(args.viewer)}, 'enrollment_unchanged': registration() == before}))
    sys.exit(0 if ok else 1)


if __name__ == '__main__':
    main()
