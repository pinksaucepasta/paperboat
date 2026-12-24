#!/usr/bin/env python3
"""F7-03 (refusal side): --private and --team temporary tunnels refuse a visitor with no session; --public serves."""
import argparse
import json
import os
import time
import urllib.error
import urllib.request
import uuid

from install_lifecycle import registration
from pairing_lifecycle import invoke
from temporary_lifecycle import serving
import winhost
from temporary_receipt import TEMPORARY_COMMAND_TIMEOUT, receipt_value

TEAM_WORKSPACE = os.environ.get('PAPERBOAT_SMOKE_TEAM', 'paperboat-smoke-paid')  # the retained paid team of the signed-in account


def visit(url):
    """Status and body prefix of an unauthenticated HTTPS request, retried while the name is still arriving."""
    last = None
    for _ in range(20):
        try:
            with urllib.request.urlopen(url, timeout=10) as response:
                return response.status, response.read(200).decode(errors='replace')
        except urllib.error.HTTPError as error:
            return error.code, error.read(200).decode(errors='replace')
        except (urllib.error.URLError, OSError) as error:
            last = error
            time.sleep(2)
    raise RuntimeError('temporary tunnel did not answer: ' + type(last).__name__)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('target')
    args = parser.parse_args()
    binary = winhost.pb_path()
    before = registration()
    marker = 'PB_ACCESS_' + uuid.uuid4().hex
    owned = []
    failure = None
    with serving(marker) as port:
        results = {}
        try:
            for mode, flags in [('public', []), ('private', ['--private']),
                                ('team', ['--team', '--workspace', TEAM_WORKSPACE])]:
                lease = invoke(binary, 'preview', str(port), '--background', '--ttl', '10m',
                               *flags, '--json', timeout=TEMPORARY_COMMAND_TIMEOUT)
                receipt_value(lease, 'stable_endpoint')
                owned.append((lease['id'], flags))
                if lease['access_mode'] != mode:
                    raise RuntimeError('preview access mode is %s, not %s' % (lease['access_mode'], mode))
                status, body = visit(lease['stable_endpoint'])
                if mode == 'public':
                    # The name is still reaching resolvers: wait until it serves, then judge.
                    deadline = time.monotonic() + 60
                    while (status != 200 or marker not in body) and time.monotonic() < deadline:
                        time.sleep(2)
                        status, body = visit(lease['stable_endpoint'])
                results[mode] = status
                if mode == 'public' and (status != 200 or marker not in body):
                    raise RuntimeError('the public temporary tunnel did not serve its page to a stranger (HTTP %d)' % status)
                if mode != 'public' and (status not in (401, 403, 404) or marker in body):
                    raise RuntimeError('the %s temporary tunnel did not refuse a visitor with no session (HTTP %d)' % (mode, status))
        except Exception as error:
            failure = error
            raise
        finally:
            try:
                for identity, flags in owned:
                    workspace = flags[-2:] if '--workspace' in flags else []
                    invoke(binary, *workspace, 'tunnel', 'delete', identity, '--json', timeout=30)
            except Exception as error:
                if failure is None:
                    raise
                failure.add_note('Exact temporary tunnel cleanup failed: ' + str(error))
    if registration() != before:
        raise RuntimeError('preview access check changed the enrolled identity')
    print(json.dumps({'check': 'temporary-access', 'target': args.target, 'status': 'PASS',
                      'public_serves': True, 'private_refuses_stranger': True, 'team_refuses_stranger': True,
                      'statuses': results, 'enrollment_unchanged': True}))


if __name__ == '__main__':
    main()
