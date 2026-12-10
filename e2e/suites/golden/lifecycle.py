"""Helpers for the install, pairing, presence, update, uninstall and doctor rows. Not a test module."""
import threading
import time

from e2e.fixtures import build, devices
from e2e.platforms.linux import manifest_version
from e2e.suites.golden import common

# `pb doctor` becomes healthy after a start within the product's own readiness window.
HEALTHY_TIMEOUT = 90
# The server marks a machine Offline 90 s after its last heartbeat (server config OfflineAfter); 30 s covers the
# heartbeat in flight and the reader's own refresh.
OFFLINE_BOUND = 120  # unplanned loss only (host killed, network cut), and waits that merely set up a sabotage
# After a CLEAN stop (pb service stop, pb uninstall; on Windows also an OS stop of the services) every surface that
# shows presence says Offline within this, measured from the return of the stop command. A miss is the product's FAIL.
CLEAN_OFFLINE_BOUND = 10


def doctor(device, timeout=150):
    """The `pb doctor --json` report (not an envelope; exit 1 whenever it is not healthy)."""
    result = device.pb('doctor', '--json', timeout=timeout)
    return common.payload(common.document(result.stdout or result.stderr)), result


def failing(report):
    return [f'{c.get("category")}:{c.get("code")}={c.get("status")} {c.get("summary", "")}'
            for c in report.get('checks', []) if c.get('status') != 'pass']


def tolerated(device, report):
    """The one documented exception: a hosted Windows runner where HTTP.sys already owns ports 80/443 makes exactly
    the daemon:browser_urls_unavailable warning. Anything else is not clean."""
    if not device.is_windows or report.get('overall') != 'degraded':
        return False
    bad = [c for c in report.get('checks', []) if c.get('status') != 'pass']
    return bool(bad) and all(c.get('code') == 'browser_urls_unavailable' for c in bad)


def clean_doctor(t, device, what='pb doctor', timeout=HEALTHY_TIMEOUT):
    """Wait, within the product's readiness window, for a clean doctor; return the report."""
    def probe():
        report, _ = doctor(device)
        if (report.get('overall') == 'healthy' and not failing(report)) or tolerated(device, report):
            return report
        raise AssertionError(f'overall={report.get("overall")}; {"; ".join(failing(report))[:1200]}')
    report = t.wait_until(probe, timeout, f'{what} clean on {device.label}', interval=4)
    if report.get('overall') != 'healthy':
        t.note(f'doctor_tolerated {device.label}', 'daemon:browser_urls_unavailable (HTTP.sys owns 80/443 on this runner)')
    return report


HOST_STAYS = 12  # seconds one host child process must stay: longer than launchd's 10 s relaunch and systemd's 5 s
HOST_BOUND = 90


def host_up(t, device, what='', timeout=HOST_BOUND):
    """THE check that paperboatd's host child (`pb daemon __host`: hostd, the work socket, config sync) runs, for every
    "service running" / "daemon is back" claim: paperboatd running under the service manager (containers: the process
    table) with one live host child, and the same one HOST_STAYS seconds later, so a child that keeps crashing and
    being restarted does not pass. Nothing pb reports is trusted for this (see Device.host_state).
    Only for states where the product says the host child runs: a paired machine that was not stopped. It is legitimately not
    serving before pairing (install --no-setup, signed out), after `pb service stop` or any other stop, and in a
    container whose `pb daemon --foreground` is not running. Returns the state."""
    def stays():
        first = device.host_state()
        assert first['pid'], f'the host child is not running on {device.label}: {first["detail"]}'
        t.pause(HOST_STAYS, 'the same host child process must still run (a crash loop restarts it within this)')
        later = device.host_state()
        assert later['pid'] == first['pid'], (f'the host child on {device.label} did not stay up for {HOST_STAYS} s: '
                                              f'{first["detail"]} then {later["detail"]}')
        return later
    return t.wait_until(stays, timeout, what or f'host child running on {device.label}', interval=3)


def service_running(t, device):
    """`pb service status` says the daemon runs, and the host child runs (host_up)."""
    data = common.pb_json(t, device, 'service', 'status', '--json', timeout=120)
    t.check(data.get('status') in ('running', 'active'), f'pb service status on {device.label}: {data}')
    host_up(t, device)
    return data


def installed_version(t, device):
    return common.pb_json(t, device, 'version', '--json', timeout=90).get('version')


def expect_version(t, device, version=None):
    version = version or manifest_version(build.manifest())
    t.equal(installed_version(t, device), version, f'pb version on {device.label}')


def listed(t, account, name):
    """The account's own view of one machine, or None."""
    return devices.find_machine(account, name)


def wait_online(t, account, name, timeout=devices.ONLINE_TIMEOUT):
    return devices.wait_online(t, account, name, timeout)


def wait_offline(t, account, name, timeout=OFFLINE_BOUND, gone_ok=False):
    """The account sees the machine Offline within the bound (or, with gone_ok, no longer lists it)."""
    started = time.monotonic()

    def probe():
        item = devices.find_machine(account, name)
        if item is None:
            if gone_ok:
                return {'gone': True}
            raise AssertionError(f'{name} is not in the machine list at all')
        if item.get('online') is False:
            return item
        raise AssertionError(f'{name} still online={item.get("online")}')
    try:
        item = t.wait_until(probe, timeout, f'{name} Offline' + (' or removed' if gone_ok else ''), interval=3)
    except AssertionError:
        t.note(f'offline_seconds_account_wait {name}', f'not within {timeout}s')
        raise
    t.note(f'offline_seconds_account_wait {name}', round(time.monotonic() - started, 1))
    return item


def clean_offline(t, stopped_at, surfaces, bound=None, give_up=OFFLINE_BOUND, kind='', what='a clean stop'):
    """Every surface says Offline within CLEAN_OFFLINE_BOUND of `stopped_at` (time.monotonic()). surfaces: {label:
    probe}, polled together about once a second. A probe returns True (it says Offline now: counted from when that probe
    was started), a number (the seconds after the stop at which the surface changed, measured by the probe), or raises
    AssertionError / returns False while it does not. A late surface is still watched up to `give_up` s so the failure
    says how late it was; every surface is reported, not only the first that missed. The measured seconds are notes
    `offline_seconds_<label>`; a row that measures more than one stop names each with `kind`
    (`offline_seconds_<kind>_<label>`) and says which stop it was in `what`."""
    bound = CLEAN_OFFLINE_BOUND if bound is None else bound
    seen, errors = {}, {}

    def watch(label, probe):
        last = ''
        try:
            while True:
                began = time.monotonic() - stopped_at
                try:
                    value = probe()
                except AssertionError as problem:
                    value, last = False, str(problem)[-300:]
                if value is True:
                    seen[label] = (began, '')
                    return
                if value is not False and value is not None:
                    seen[label] = (float(value), '')
                    return
                if time.monotonic() - stopped_at >= give_up:
                    seen[label] = (None, last)
                    return
                time.sleep(1)
        except BaseException as problem:  # a broken harness must reach the test, not die with this thread
            errors[label] = problem

    threads = [threading.Thread(target=watch, args=item, daemon=True) for item in surfaces.items()]
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join()
    # the measured times are in the result on a pass, on a miss, and when another surface broke the harness
    for label in surfaces:
        if label in seen:
            took = seen[label][0]
            t.note(f'offline_seconds_{kind + "_" if kind else ""}{label}', f'not within {give_up}s' if took is None else round(took, 1))
    for problem in errors.values():
        raise problem
    late = []
    for label in surfaces:
        took, last = seen[label]
        if took is None:
            late.append(f'{label}: still not Offline after {give_up}s ({last})')
        elif took > bound:
            late.append(f'{label}: Offline only after {took:.1f}s')
    t.check(not late, f'after {what}, Offline must show within {bound}s: ' + '; '.join(late))


def cli_machine(t, observer, name):
    """The machine named `name` in `pb machine list --all --json` run on `observer`, or None."""
    data = common.pb_json(t, observer, 'machine', 'list', '--all', '--json', timeout=120)
    return next((m for m in data.get('machines', []) if m.get('alias') == name), None)
