"""G-09: a machine is listed Online with its facts, and turns Offline at once when it is cleanly stopped.

The clean stop is what a user does, `pb service stop`. On Windows the row then brings the machine back and stops it
a second way, as the OS does (Stop-Service -Force on every Paperboat service), with the same bound."""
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
                 f'within {lifecycle.CLEAN_OFFLINE_BOUND} s of `pb service stop` returning, the account, pb machine list, pb '
                 'status and the already open console machine list say Offline',
                 f'Windows: back Online after `pb service start`, the same within {lifecycle.CLEAN_OFFLINE_BOUND} s of an '
                 'OS stop (Stop-Service -Force) returning'],
        timeout=900, needs=['account', 'devices:2', 'browser'],
        breaks={'offline-target': 'the machine is already switched off and Offline when the Online facts are read'})
def run(t):
    account = t.account()
    observer, observed = common.pairs(t, account)[-1]
    name = observed.name
    # the stops below leave the observed machine stopped; the next row of a shared cell (core/group.py) needs it running
    t.cleanup(lambda: restart(observed), 'start the observed machine again after the stops')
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

    surfaces = Surfaces(t, account, observer, name)

    with t.setup('an open machine list watching the machine'):
        watcher = ConsoleWatch(t, console, record['id'], name, version, shown, 'clean_stop')

    with t.step(f'after the clean stop (pb service stop) every surface says Offline within '
                f'{lifecycle.CLEAN_OFFLINE_BOUND} s', independent=True):
        surfaces.offline_after(observed.clean_stop, watcher, 'clean_stop', 'the clean stop (pb service stop)')

    with t.step("the console's list and overview of the offline machine", independent=True):
        console.run('console_machines', args={'id': record['id'], 'name': name, 'version': version, 'os': shown,
                                              'online': False, 'timeout_ms': lifecycle.CLEAN_OFFLINE_BOUND * 1000},
                    timeout=300)

    if not observed.is_windows:
        return

    with t.step('back Online after pb service start'):
        observed.daemon_start()
        lifecycle.wait_online(t, account, name)
        lifecycle.hostd_up(t, observed)

    with t.setup('an open machine list watching the machine again'):
        watcher = ConsoleWatch(t, console, record['id'], name, version, shown, 'os_stop')

    with t.step(f'OS stop: after Stop-Service -Force every surface says Offline within '
                f'{lifecycle.CLEAN_OFFLINE_BOUND} s', independent=True):
        surfaces.offline_after(observed.go_offline, watcher, 'os_stop', 'the OS stop (Stop-Service -Force)')


def restart(device):
    """The machine as the row found it: Paperboat's services running."""
    if device._offline is not None:
        device.come_online()
    elif not device.running():
        device.daemon_start()


class Surfaces:
    """Everywhere that shows the machine's presence, judged after one stop."""

    def __init__(self, t, account, observer, name):
        self.t, self.account, self.observer, self.name = t, account, observer, name

    def account_list(self):
        item = lifecycle.listed(self.t, self.account, self.name)
        assert item and item.get('online') is False, f'account list: online={item and item.get("online")}'
        return True

    def cli_list(self):
        item = lifecycle.cli_machine(self.t, self.observer, self.name)
        assert item and item.get('online') is False, f'pb machine list: online={item and item.get("online")}'
        return True

    def cli_status(self):
        state = machine_status(self.t, self.observer, self.name).get('runtime_state')
        assert state in ('offline', 'stopped', 'failed'), f'pb status: runtime_state {state!r}'
        return True

    def offline_after(self, stop, watcher, kind, what):
        """stop(then=...) stops the machine; every surface is judged from the moment it returns."""
        try:
            stop(then=lambda stopped_at: lifecycle.clean_offline(
                self.t, stopped_at, {'account': self.account_list, 'cli_list': self.cli_list,
                                     'cli_status': self.cli_status, 'console': watcher.probe(stopped_at)},
                kind=kind, what=what))
        finally:
            watcher.finish()  # its driver must be gone before the same browser session runs again


class ConsoleWatch:
    """The browser driver holding the machine list open from before the stop; it reports when the row's status dot
    changed. Returns once the page is watching."""

    def __init__(self, t, console, machine_id, name, version, shown, kind):
        self.result, self.error = None, None
        ready = f'{console.out}/watching-{t.tag}-{kind}'  # one per watch: an earlier file would answer too soon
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

    def finish(self):
        """Wait for the watching driver to end: it does when the row changes, or at its own time limit."""
        self.thread.join(lifecycle.OFFLINE_BOUND + 200)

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
