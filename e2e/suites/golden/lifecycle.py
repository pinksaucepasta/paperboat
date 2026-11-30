"""Helpers for the install, pairing, presence, update, uninstall and doctor rows. Not a test module."""
import time

from e2e.fixtures import build, devices
from e2e.platforms.linux import manifest_version
from e2e.suites.golden import common

# `pb doctor` becomes healthy after a start within the product's own readiness window.
HEALTHY_TIMEOUT = 90
# The server marks a machine Offline 90 s after its last heartbeat (server config OfflineAfter); 30 s covers the
# heartbeat in flight and the reader's own refresh.
OFFLINE_BOUND = 120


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


def service_running(t, device):
    """`pb service status` says the daemon runs."""
    data = common.pb_json(t, device, 'service', 'status', '--json', timeout=120)
    t.check(data.get('status') in ('running', 'active'), f'pb service status on {device.label}: {data}')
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
    item = t.wait_until(probe, timeout, f'{name} Offline' + (' or removed' if gone_ok else ''), interval=3)
    t.note(f'offline_after_seconds {name}', round(time.monotonic() - started, 1))
    return item


def cli_machine(t, observer, name):
    """The machine named `name` in `pb machine list --all --json` run on `observer`, or None."""
    data = common.pb_json(t, observer, 'machine', 'list', '--all', '--json', timeout=120)
    return next((m for m in data.get('machines', []) if m.get('alias') == name), None)
