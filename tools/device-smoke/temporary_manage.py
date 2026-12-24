#!/usr/bin/env python3
"""Verify that `pb tunnel` lists, shows and deletes a temporary tunnel, and its declared TTL."""
import argparse
import json
import time

from install_lifecycle import registration
from pairing_lifecycle import invoke
from temporary_lifecycle import serving
import winhost
from temporary_receipt import TEMPORARY_COMMAND_TIMEOUT, receipt_timestamp, receipt_value


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('target')
    args = parser.parse_args()
    binary = winhost.pb_path()
    before = registration()
    owned = set()
    failure = None
    with serving('Paperboat synthetic temporary tunnel fixture') as port:

        def create(ttl):
            lease = invoke(binary, 'preview', str(port), '--background', '--ttl', ttl, '--json', timeout=TEMPORARY_COMMAND_TIMEOUT)
            receipt_value(lease, 'stable_endpoint')
            owned.add(lease['id'])
            return lease

        try:
            lease = create('5m')
            identity = lease['id']
            status = invoke(binary, 'tunnel', 'show', identity, '--json', timeout=20)
            if status['id'] != identity or status['lease']['state'] != 'ready':
                raise RuntimeError('tunnel show did not identify the ready resource')
            page = invoke(binary, 'tunnel', 'list', '--q', identity, '--json', timeout=20)
            if [item['id'] for item in page['items']] != [identity]:
                raise RuntimeError('filtered tunnel list did not retain its exact resource')
            stopped = invoke(binary, 'tunnel', 'delete', identity, '--json', timeout=20)
            receipt_value(stopped, 'stopped', identity)
            status = invoke(binary, 'tunnel', 'show', identity, '--json', timeout=20)
            if status['lease']['state'] != 'stopped':
                raise RuntimeError('tunnel delete did not persist its documented stopped state')
            owned.remove(identity)
            lease = create('60s')
            deadline = receipt_timestamp(lease['expires_at']).timestamp()
            if deadline - time.time() > 60:
                raise RuntimeError('temporary tunnel extended its requested TTL')
            while time.time() < deadline + 30:
                status = invoke(binary, 'tunnel', 'show', lease['id'], '--json', timeout=20)
                if status['lease']['state'] == 'expired':
                    owned.remove(lease['id'])
                    break
                time.sleep(1)
            else:
                raise RuntimeError('temporary tunnel did not expire at its declared TTL')
        except Exception as error:
            failure = error
            raise
        finally:
            try:
                for identity in owned:
                    invoke(binary, 'tunnel', 'delete', identity, '--json', timeout=20)
            except Exception as error:
                if failure is None:
                    raise
                failure.add_note('Exact temporary tunnel cleanup failed: ' + str(error))
    if registration() != before:
        raise RuntimeError('temporary tunnel management changed the enrolled identity')
    print(json.dumps({'check': 'temporary-manage', 'target': args.target, 'status': 'PASS',
                      'phases': ['list', 'status', 'stop', 'delete', 'ttl'], 'enrollment_unchanged': True}))


if __name__ == '__main__':
    main()
