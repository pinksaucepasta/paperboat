"""G-09: a machine is listed Online with its facts, and turns Offline at once when it is cleanly stopped.

The clean stop is what a user does, `pb service stop`. On Windows the row then brings the machine back and stops it
a second way, as the OS does (Stop-Service -Force on every Paperboat service), with the same bound. While it is
stopped that way, the machine guard's persistent denial of the protected 127.100.0.0/16 range must still hold
(machineguard FailClosed on Windows is the filters staying); `pb daemon start` then undoes the SCM stop through
hostinstall.StartStoppedService, and a login-user child that fails (`pb daemon __userdir ensure`, reached through
paperboatd's runAsUser) must fail `pb doctor --repair`."""
import json
import re
import secrets
import shlex
import threading
import time

from e2e.core import platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.platforms.windows import ps_quote
from e2e.suites.golden import common, lifecycle

OS_WIRE = {P.MACOS: ('darwin', 'macos'), P.WINDOWS: ('windows',)}
OS_SHOWN = {P.MACOS: 'macOS', P.WINDOWS: 'Windows'}
# An address in the guard's protected range (machineguard's fixed 127.100.0.0/16) that no lease is granted for: the
# login user holds no permit for it, so only the persistent WFP block stands between a client and a listener there.
PROTECTED_IP = '127.100.0.250'
DENIAL_BODY = 'pbe2e-guard-denial-body'
DENIAL_CONNECT_SECONDS = 8


@golden('G-09', title='machine list, console /machines and pb status agree; Offline within the bound', platforms=P.HOSTS,
        asserts=['pb machine list shows the machine Online with its OS and pb version',
                 'console /machines shows it Online with OS and version; its overview says Last seen: Connected',
                 'pb status on another machine agrees',
                 f'within {lifecycle.CLEAN_OFFLINE_BOUND} s of `pb service stop` returning, the account, pb machine list, pb '
                 'status and the already open console machine list say Offline',
                 f'Windows: back Online after `pb service start`, the same within {lifecycle.CLEAN_OFFLINE_BOUND} s of an '
                 'OS stop (Stop-Service -Force) returning',
                 'Windows: while the Paperboat services are stopped, a connection to a listener on the protected '
                 '127.100.0.0/16 range is still denied: the guard’s persistent filters survive the stop',
                 'Windows: back Online after `pb daemon start` starts the SCM-stopped Paperboat service',
                 'Windows: when the login-user child behind `pb doctor --repair` fails (user\\logs replaced by a '
                 'file), the repair fails; with the directory restored the repair succeeds and doctor is clean'],
        timeout=1500, needs=['account', 'devices:2', 'browser'],
        breaks={'offline-target': 'the machine is already switched off and Offline when the Online facts are read',
                'unprotected-address': 'the denial listener binds 127.0.0.1, outside the protected range, so the '
                                       'connection succeeds and the denial check must fail',
                'daemon-start-skipped': '`pb daemon start` is not run after the SCM stop, so the machine stays '
                                        'Offline and the recovery step must fail',
                'userdir-not-broken': 'user\\logs is left a directory, so `pb doctor --repair` succeeds instead of '
                                      'failing on the login-user child'})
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
        lifecycle.host_up(t, observed)

    with t.setup('an open machine list watching the machine again'):
        watcher = ConsoleWatch(t, console, record['id'], name, version, shown, 'os_stop')

    with t.step(f'OS stop: after Stop-Service -Force every surface says Offline within '
                f'{lifecycle.CLEAN_OFFLINE_BOUND} s', independent=True):
        surfaces.offline_after(observed.go_offline, watcher, 'os_stop', 'the OS stop (Stop-Service -Force)')

    with t.step("the guard's persistent denial survives the stop: a protected-range listener stays unreachable",
                independent=True):
        # FailClosed on Windows (machineguard/server_windows.go) is a no-op because the WFP filters are persistent:
        # they were installed while the service ran and must still deny now that it is stopped. A listener of this
        # harness on an unleased address in the range, proved listening, must not answer a connection. If stopping
        # the service had withdrawn the filters, the connection would succeed and this step would fail.
        address = '127.0.0.1' if t.broken('unprotected-address') else PROTECTED_IP
        directory = observed.path(observed.workdir, 'guard-denial-' + secrets.token_hex(3))
        t.cleanup(lambda: stop_denial_listener(observed, directory), 'stop the denial listener')
        port = start_denial_listener(t, observed, address, directory)
        listening = observed.sh(f'if (Get-NetTCPConnection -LocalAddress {ps_quote(address)} -LocalPort {port} '
                                '-State Listen -ErrorAction SilentlyContinue) { exit 0 } else { exit 1 }', timeout=60)
        t.check(listening.code == 0, f'nothing is listening on {address}:{port}: {listening.output[-400:]}')
        probe = observed.sh(denial_probe_script(address, port), timeout=60)
        t.check(probe_denied(probe.output),
                f'a connection to {address}:{port} was not denied while Paperboat is stopped: {probe.output[-500:]!r}')
        t.note('guard_denial_probe', probe.output.strip()[:200])
        stop_denial_listener(observed, directory)

    with t.step('back Online after pb daemon start undoes the SCM stop'):
        # StartStoppedService (hostinstall/paperboatd_start_windows.go): `pb daemon start` finds paperboatd not
        # answering, starts the SCM-stopped Paperboat service and goes online through it. The service-manager state
        # before and after is what separates this path from the harness's own Start-Service recovery.
        before = observed.service_manager_state()
        t.check(before.get('Paperboat', {}).get('state') == 'Stopped',
                f'the Paperboat service is not stopped in the service manager: {before}')
        skipped = t.broken('daemon-start-skipped')
        if not skipped:
            observed.pb('daemon', 'start', timeout=300).ok()
        lifecycle.wait_online(t, account, name, timeout=45 if skipped else lifecycle.devices.ONLINE_TIMEOUT)
        lifecycle.host_up(t, observed)
        after = observed.service_manager_state()
        t.check(after.get('Paperboat', {}).get('state') == 'Running',
                f'the Paperboat service is not running in the service manager: {after}')

    with t.step('a failing login-user child fails pb doctor --repair (runAsUser); restored, repair succeeds'):
        # paperboatd's Repair runs `pb daemon __userdir ensure` as the login user (windowsPlatform.runAsUser): a
        # non-zero child exit is "pb daemon __userdir ensure exited with code N" and fails the repair. Replacing
        # user\logs (one of the three directories ensure creates or checks) with a file makes exactly that child
        # fail; PrepareDirs before it touches only Base/root/user themselves. The directory is parked, never
        # deleted, and the cleanup above is registered before the change.
        parked = 'logs.pbe2e-parked-' + secrets.token_hex(3)

        def restore_user_logs():
            done = observed.sh(restore_user_logs_script(parked), timeout=120)
            t.check(done.code == 0, f'user\\logs was not restored as a directory: {done.output[-500:]}')
        t.cleanup(restore_user_logs, 'restore user\\logs as a directory')
        if not t.broken('userdir-not-broken'):
            broken = observed.sh(break_user_logs_script(parked), timeout=120)
            t.check(broken.code == 0 and 'pbe2e-userlogs-broken' in broken.stdout,
                    f'user\\logs could not be replaced by a file: exit {broken.code}: {broken.output[-500:]}')
        failed = observed.pb('doctor', '--repair', timeout=420)
        t.check(failed.code != 0, f'pb doctor --repair succeeded while the login-user child must fail: '
                                  f'{failed.output[-500:]}')
        t.check('could not repair the installation' in failed.output,
                f'pb doctor --repair failed for a reason other than the repair itself: {failed.output[-500:]}')
        restore_user_logs()
        # no .ok(): a tolerated degraded warning (HTTP.sys owning 80/443 on a hosted runner) exits 1; clean_doctor
        # is the assertion, as in G-27.
        observed.pb('doctor', '--repair', timeout=420)
        lifecycle.wait_online(t, account, name)
        lifecycle.clean_doctor(t, observed)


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


# --- the guard-denial listener and probe (Windows) ---

def denial_listener_script(address):
    """A throwaway HTTP listener bound to `address`: it writes its port to ./port, then serves DENIAL_BODY."""
    return '\n'.join([
        f'$listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Parse({ps_quote(address)}), 0); $listener.Start()',
        'Set-Content -Encoding ascii -Path port.tmp -Value $listener.LocalEndpoint.Port; Move-Item -Force port.tmp port',
        f'$body = [Text.Encoding]::ASCII.GetBytes({ps_quote(DENIAL_BODY)})',
        'while ($true) {',
        '  $client = $listener.AcceptTcpClient()',
        '  try {',
        '    $client.ReceiveTimeout = 10000',
        '    $stream = $client.GetStream(); $reader = [IO.StreamReader]::new($stream)',
        "    while (($line = $reader.ReadLine()) -ne $null -and $line -ne '') { }",
        '    $head = [Text.Encoding]::ASCII.GetBytes("HTTP/1.1 200 OK`r`nContent-Type: text/plain`r`nContent-Length: $($body.Length)`r`nConnection: close`r`n`r`n")',
        '    $stream.Write($head, 0, $head.Length); $stream.Write($body, 0, $body.Length); $stream.Flush()',
        '  } catch { } finally { $client.Close() }',
        '}',
    ])


def denial_probe_script(address, port):
    """One connection attempt to address:port, bounded. Prints 'pbe2e-got ...' with what arrived, or
    'pbe2e-denied ...' with why the connection failed (refused, access denied or timed out)."""
    return '\n'.join([
        '$c = [System.Net.Sockets.TcpClient]::new()',
        'try {',
        f'  $iar = $c.BeginConnect({ps_quote(address)}, {int(port)}, $null, $null)',
        f'  if (-not $iar.AsyncWaitHandle.WaitOne({DENIAL_CONNECT_SECONDS * 1000})) {{ throw \'connect timed out\' }}',
        '  $c.EndConnect($iar)',
        '  $c.ReceiveTimeout = 8000',
        '  $s = $c.GetStream()',
        '  $req = [Text.Encoding]::ASCII.GetBytes("GET / HTTP/1.0`r`n`r`n")',
        '  $s.Write($req, 0, $req.Length); $s.Flush()',
        '  $buf = New-Object byte[] 4096; $n = $s.Read($buf, 0, $buf.Length)',
        "  'pbe2e-got ' + [Text.Encoding]::ASCII.GetString($buf, 0, $n)",
        "} catch { 'pbe2e-denied ' + $_.Exception.Message } finally { $c.Close() }",
    ])


def probe_reached(output):
    return DENIAL_BODY in output


def probe_denied(output):
    """The probe was denied: it failed to connect or to read, and the listener's body never arrived. A probe
    that printed neither marker is not a denial."""
    return 'pbe2e-denied' in output and not probe_reached(output)


def start_denial_listener(t, device, address, directory):
    """Start the denial listener in `directory` detached (it must outlive the ssh command that starts it);
    -> its port. The pid file the start writes is what stop_denial_listener ends it by."""
    device.sh(f'New-Item -ItemType Directory -Force -Path {ps_quote(directory)} | Out-Null', timeout=60).ok()
    server = device.path(directory, 'server.ps1')
    device.write(server, denial_listener_script(address).encode())
    line = f'powershell.exe -NoProfile -ExecutionPolicy Bypass -File "{server}"'
    port_file, pid_file = device.path(directory, 'port'), device.path(directory, 'pid')
    out = device.sh(f'$r = Invoke-CimMethod -ClassName Win32_Process -MethodName Create -Arguments '
                    f'@{{ CommandLine = {ps_quote(line)}; CurrentDirectory = {ps_quote(directory)} }}; '
                    f'Set-Content -Encoding ascii -Path {ps_quote(pid_file)} -Value $r.ProcessId; '
                    f'foreach ($i in 1..150) {{ if (Test-Path -LiteralPath {ps_quote(port_file)}) {{ break }}; '
                    f'Start-Sleep -Milliseconds 200 }}; Get-Content -LiteralPath {ps_quote(port_file)}', timeout=90)
    ports = [line.strip() for line in out.stdout.splitlines() if line.strip().isdigit()]
    t.check(ports, f'the denial listener on {address} did not start: {out.output[-800:]}')
    return int(ports[-1])


def stop_denial_listener(device, directory):
    pid_file = device.path(directory, 'pid')
    if not device.exists(pid_file):
        return
    device.sh(f'$id = [int](Get-Content -LiteralPath {ps_quote(pid_file)}); '
              'Stop-Process -Force -Id $id -ErrorAction SilentlyContinue; exit 0', timeout=60)


# --- user\logs, parked and restored (Windows) ---
# statedir.UserDir() is <ProgramData>\Paperboat\user (statedir/paths_windows.go); UserDirEnsure creates config,
# runtime and logs inside it and refuses a file or link in place of any of them.

def _user_logs_lines(parked):
    return ["$logs = Join-Path $env:ProgramData 'Paperboat\\user\\logs'",
            f'$parked = Join-Path (Split-Path $logs) {ps_quote(parked)}']


def break_user_logs_script(parked):
    """Park user\\logs under `parked` and put an empty file in its place. Refuses (exit 1) when there is no
    directory to park or the parked name is already taken, so a second run can never clobber the first park."""
    return '\n'.join(_user_logs_lines(parked) + [
        'if (Test-Path -LiteralPath $parked) { exit 1 }',
        '$item = Get-Item -Force -LiteralPath $logs -ErrorAction Stop',
        'if (-not $item.PSIsContainer) { exit 1 }',
        'Move-Item -LiteralPath $logs -Destination $parked',
        'New-Item -ItemType File -Path $logs | Out-Null',
        "'pbe2e-userlogs-broken'",
        'exit 0',
    ])


def restore_user_logs_script(parked):
    """Undo break_user_logs_script: remove the placeholder file (or an empty directory recreated in its place)
    and move the parked directory back. With nothing parked it only verifies user\\logs is a directory again,
    so running it twice, or when the break never happened, is a no-op."""
    return '\n'.join(_user_logs_lines(parked) + [
        'if (Test-Path -LiteralPath $parked) {',
        '  if (Test-Path -LiteralPath $logs) {',
        '    $item = Get-Item -Force -LiteralPath $logs',
        '    if (-not $item.PSIsContainer) { Remove-Item -Force -LiteralPath $logs }',
        '    elseif (@(Get-ChildItem -Force -LiteralPath $logs).Count -eq 0) { Remove-Item -Force -LiteralPath $logs }',
        '    else { exit 1 }',
        '  }',
        '  Move-Item -LiteralPath $parked -Destination $logs',
        '}',
        'if (-not (Test-Path -LiteralPath $logs)) { exit 1 }',
        'if (-not (Get-Item -Force -LiteralPath $logs).PSIsContainer) { exit 1 }',
        'exit 0',
    ])
