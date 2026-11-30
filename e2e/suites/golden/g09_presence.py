"""G-09: a machine is listed Online with its facts, and turns Offline at once when it is cleanly stopped."""
import json
import re
import shlex
import threading
import time

from e2e.core import platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.suites.golden import common, lifecycle

OS_WIRE = {P.MACOS: ('darwin', 'macos'), P.WINDOWS: ('windows',)}
OS_SHOWN = {P.MACOS: 'macOS', P.WINDOWS: 'Windows'}


@golden('G-09', title='machine list, console /machines and pb status agree; Offline within the bound', platforms=P.HOSTS,
        asserts=['pb machine list shows the machine Online with its OS and pb version',
                 'console /machines shows it Online with OS and version; its overview says Last seen: Connected',
                 'pb status on another machine agrees',
                 f'within {lifecycle.CLEAN_OFFLINE_BOUND} s of the clean stop returning, the account, pb machine list, pb status and the '
                 'already open console machine list say Offline'],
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

    with t.step('pb status agrees', independent=True):
        def ready():
            state = machine_status(t, observer, name)
            assert state.get('runtime_state') in ('ready', 'degraded'), f'runtime_state {state.get("runtime_state")!r}'
            assert state.get('id') == record['id'], f'pb status resolves {name} to {state.get("id")}'
            return state
        t.wait_until(ready, 90, f'pb status {name} ready', interval=5)

    with t.setup('an open machine list watching the machine'):
        watcher = ConsoleWatch(t, console, record['id'], name, version, shown)

    with t.step(f'after the clean stop every surface says Offline within {lifecycle.CLEAN_OFFLINE_BOUND} s'):
        def listed_offline():
            item = lifecycle.listed(t, account, name)
            assert item and item.get('online') is False, f'account list: online={item and item.get("online")}'
            return True

        def cli_list_offline():
            item = lifecycle.cli_machine(t, observer, name)
            assert item and item.get('online') is False, f'pb machine list: online={item and item.get("online")}'
            return True

        def status_offline():
            state = machine_status(t, observer, name).get('runtime_state')
            assert state in ('offline', 'stopped', 'failed'), f'pb status: runtime_state {state!r}'
            return True

        observed.go_offline(then=lambda stopped_at: lifecycle.clean_offline(
            t, stopped_at, {'account': listed_offline, 'cli_list': cli_list_offline, 'cli_status': status_offline,
                            'console': watcher.probe(stopped_at)}))

    with t.step("the console's list and overview of the offline machine"):
        console.run('console_machines', args={'id': record['id'], 'name': name, 'version': version, 'os': shown,
                                              'online': False, 'timeout_ms': lifecycle.CLEAN_OFFLINE_BOUND * 1000},
                    timeout=300)


class ConsoleWatch:
    """The browser driver holding the machine list open from before the stop; it reports when the row's status dot
    changed. Returns once the page is watching."""

    def __init__(self, t, console, machine_id, name, version, shown):
        self.result, self.error = None, None
        ready = f'{console.out}/watching-{t.tag}'
        args = {'id': machine_id, 'name': name, 'version': version, 'os': shown, 'online': True, 'watch_offline': True,
                'ready_file': ready, 'watch_ms': (lifecycle.OFFLINE_BOUND + 60) * 1000}

        def run():
            try:
                self.result = console.run('console_machines', args=args, timeout=lifecycle.OFFLINE_BOUND + 180)
            except BaseException as problem:
                self.error = problem
        self.thread = threading.Thread(target=run, daemon=True)
        self.thread.start()

        def watching():
            if self.error:
                raise self.error
            code, _, _ = console.runner.ssh(f'test -f {shlex.quote(ready)}', timeout=30)
            assert code == 0, 'the watching page is not ready'
            return True
        t.wait_until(watching, 150, 'the open machine list is watching', interval=2, error=V.SetupError)
        # the runner's clock minus the controller's, so the page's own timestamp can be compared with the stop
        before = time.time()
        code, out, _ = console.runner.ssh('date +%s%3N', timeout=30)
        if code:
            raise V.SetupError('could not read the browser runner\'s clock')
        self.skew = int(out.strip()) / 1000 - (before + time.time()) / 2

    def probe(self, stopped_at):
        stopped_wall = time.time() - (time.monotonic() - stopped_at)

        def changed():
            self.thread.join(1)
            if self.error:
                raise self.error
            assert not self.thread.is_alive(), 'the open machine list still says Connected'
            return max(0.0, self.result['offline_at_ms'] / 1000 - self.skew - stopped_wall)
        return changed


def machine_status(t, observer, name):
    data = common.pb_json(t, observer, 'status', name, '--json', timeout=90)
    machines = data.get('machines') or []
    return next((m for m in machines if m.get('alias') == name), machines[0] if len(machines) == 1 else {})
