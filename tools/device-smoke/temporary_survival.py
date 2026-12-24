#!/usr/bin/env python3
"""F7-04: a background temporary tunnel survives a daemon and a host-service restart and reports a stopped app, then recovers.

  1. background temporary tunnel serves the marker
  2. `pb daemon restart` (the user daemon): the same URL serves again and the lease stays ready
  3. the local app stops: the lease becomes origin_unavailable and the URL stops serving it
  4. the app returns on the same port: the lease is ready again and the URL serves the marker
  5. `tunnel delete` ends it: state stopped and the URL no longer serves
  6. Linux, Windows: a second background temporary tunnel survives a restart of the host service (an update
     restarts it): the same URL serves again and the lease stays ready; `tunnel delete` ends it
"""
import json
from pathlib import Path
import platform
import tempfile
import time
import http.client
import urllib.error
import urllib.request
import uuid

from install_lifecycle import registration
from pairing_lifecycle import invoke
from temporary_lifecycle import stoppable_origin
from temporary_receipt import TEMPORARY_COMMAND_TIMEOUT, receipt_value
from tunnel_survival import host_service
import winhost

PB = winhost.pb_path()
WAIT_SECONDS = 150


def body(endpoint):
    try:
        return urllib.request.urlopen(endpoint + '/', timeout=15).read().decode('utf-8', 'replace')
    except urllib.error.HTTPError as error:
        return 'HTTP %d' % error.code
    except (OSError, http.client.HTTPException):  # IncompleteRead: a response cut by the stop being polled for
        return ''


def wait_for(check, what):
    deadline = time.monotonic() + WAIT_SECONDS
    while time.monotonic() < deadline:
        if check():
            return
        time.sleep(3)
    raise RuntimeError('timed out waiting for ' + what)


def state(identifier):
    return invoke(PB, 'tunnel', 'show', identifier, '--json', timeout=30)['lease']['state']


def main():
    before = registration()
    marker = 'PB_TEMPORARY_SURVIVE_' + uuid.uuid4().hex
    identifier = None
    primary_error = None
    result = {'check': 'temporary-survival', 'status': 'PASS'}
    with tempfile.TemporaryDirectory(prefix='paperboat-temporary-survive-') as directory:
        (Path(directory) / 'index.html').write_text('<p>' + marker + '</p>')
        port, stop_origin = stoppable_origin(directory, '<p>' + marker + '</p>')  # on the device itself for Windows
        try:
            lease = invoke(PB, 'preview', str(port), '--background', '--ttl', '15m', '--json', timeout=TEMPORARY_COMMAND_TIMEOUT)
            endpoint = receipt_value(lease, 'stable_endpoint')
            identifier = lease['id']
            wait_for(lambda: marker in body(endpoint), 'the temporary tunnel to serve its marker')

            invoke(PB, 'daemon', 'restart', '--json', timeout=180)
            time.sleep(3)
            wait_for(lambda: marker in body(endpoint) and state(identifier) == 'ready', 'the same URL after a daemon restart')
            result['daemon_restart'] = True

            stop_origin()
            wait_for(lambda: state(identifier) == 'origin_unavailable', 'origin_unavailable after the app stopped')
            assert marker not in body(endpoint), 'the temporary tunnel kept serving a stopped app'
            result['origin_unavailable'] = True

            again, stop_origin = stoppable_origin(directory, '<p>' + marker + '</p>', port)
            assert again == port, 'the origin did not come back on its port'
            wait_for(lambda: state(identifier) == 'ready' and marker in body(endpoint), 'ready again after the app returned')
            result['origin_recovers'] = True

            stopped = invoke(PB, 'tunnel', 'delete', identifier, '--json', timeout=60)
            receipt_value(stopped, 'stopped', identifier)
            identifier_stopped, identifier = identifier, None
            assert state(identifier_stopped) == 'stopped', 'stop did not persist the stopped state'
            wait_for(lambda: marker not in body(endpoint), 'the stopped temporary tunnel to stop serving')
            result['stop_ends'] = True
            result['host_restart'] = 'not_run'
            if winhost.device() or platform.system() == 'Linux':
                lease = invoke(PB, 'preview', str(port), '--background', '--ttl', '15m', '--json', timeout=TEMPORARY_COMMAND_TIMEOUT)
                identifier, endpoint = lease['id'], receipt_value(lease, 'stable_endpoint')
                wait_for(lambda: marker in body(endpoint), 'the second temporary tunnel to serve')
                host_service('restart')
                time.sleep(5)
                wait_for(lambda: marker in body(endpoint) and state(identifier) == 'ready', 'the same URL after a host-service restart')
                result['host_restart'] = 'survived'
                stopped = invoke(PB, 'tunnel', 'delete', identifier, '--json', timeout=60)
                receipt_value(stopped, 'stopped', identifier)
                identifier_stopped, identifier = identifier, None
                wait_for(lambda: marker not in body(endpoint), 'the second temporary tunnel to stop serving')
        except BaseException as error:
            primary_error = error
            raise
        finally:
            try:
                if identifier is not None:
                    invoke(PB, 'tunnel', 'delete', identifier, '--json', timeout=60)
            except BaseException:
                if primary_error is None:
                    raise
                print(json.dumps({'check': 'temporary-survival', 'cleanup': 'failed'}), flush=True)
            finally:
                try:
                    stop_origin()
                except Exception:
                    pass
    assert registration() == before
    result['enrollment_preserved'] = True
    print(json.dumps(result))


if __name__ == '__main__':
    main()
