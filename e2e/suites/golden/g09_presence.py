"""G-09: a machine is listed Online with its facts, and turns Offline within the bound when its daemon stops."""
import json
import re

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.suites.golden import common, lifecycle

OS_WIRE = {P.MACOS: ('darwin', 'macos'), P.WINDOWS: ('windows',)}
OS_SHOWN = {P.MACOS: 'macOS', P.WINDOWS: 'Windows'}


@golden('G-09', title='machine list, console /machines and pb status agree; Offline within the bound', platforms=P.HOSTS,
        asserts=['pb machine list shows the machine Online with its OS and pb version',
                 'console /machines shows it Online with OS and version; its overview says Last seen: Connected',
                 'pb status on another machine agrees',
                 f'within {lifecycle.OFFLINE_BOUND} s of the machine being switched off the account, pb machine list, pb status and the '
                 'console say Offline'],
        timeout=900, needs=['account', 'devices:2', 'browser'],
        breaks={'offline-target': 'the machine is already switched off and Offline when the Online facts are read'})
def run(t):
    account = t.account()
    observer, observed = common.pairs(t, account)[-1]
    name = observed.name
    with t.setup('facts of the machine under test and a browser'):
        version = lifecycle.installed_version(t, observed)
        console = t.browser(account, 'console')

    if t.broken('offline-target'):
        observed.go_offline()
        lifecycle.wait_offline(t, account, name)

    wire = OS_WIRE.get(t.platform, ('linux',))
    shown = OS_SHOWN.get(t.platform, 'Linux')

    with t.step('pb machine list: Online with OS and version'):
        record = lifecycle.cli_machine(t, observer, name)
        t.check(record, f'{name} is not in pb machine list --all')
        t.equal(record.get('online'), True, 'online in pb machine list')
        t.check(str(record.get('platform', '')).lower() in wire, f'platform {record.get("platform")!r}, want one of {wire}')
        t.check(record.get('architecture'), 'no architecture in pb machine list')
        t.check(version in json.dumps(record), f'pb machine list does not show the pb version {version}')
        t.check((record.get('availability') or {}).get('observed_at'),
                'pb machine list does not say when the machine was last seen (availability.observed_at)')
        t.note('machine_record_keys', ' '.join(sorted(record)))

    with t.step('console /machines: Online with OS, version, last seen'):
        console.run('console_machines', args={'id': record['id'], 'name': name, 'version': version, 'os': shown,
                                              'online': True}, timeout=300)

    with t.step('pb status agrees'):
        def ready():
            state = machine_status(t, observer, name)
            assert state.get('runtime_state') in ('ready', 'degraded'), f'runtime_state {state.get("runtime_state")!r}'
            assert state.get('id') == record['id'], f'pb status resolves {name} to {state.get("id")}'
            return state
        t.wait_until(ready, 90, f'pb status {name} ready', interval=5)

    with t.step('Offline within the bound after the machine is switched off'):
        observed.go_offline()
        lifecycle.wait_offline(t, account, name)

    with t.step('pb machine list, pb status and the console say Offline'):
        record_after = lifecycle.cli_machine(t, observer, name)
        t.check(record_after and record_after.get('online') is False, f'pb machine list after the stop: {record_after and record_after.get("online")}')

        def offline():
            state = machine_status(t, observer, name).get('runtime_state')
            assert state in ('offline', 'stopped', 'failed'), f'runtime_state {state!r}'
            return True
        t.wait_until(offline, 45, f'pb status {name} offline', interval=5)
        console.run('console_machines', args={'id': record['id'], 'name': name, 'version': version, 'os': shown,
                                              'online': False}, timeout=300)


def machine_status(t, observer, name):
    data = common.pb_json(t, observer, 'status', name, '--json', timeout=90)
    machines = data.get('machines') or []
    return next((m for m in machines if m.get('alias') == name), machines[0] if len(machines) == 1 else {})
