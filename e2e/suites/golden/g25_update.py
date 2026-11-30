"""G-25: an installed release updates to the current one with the daemon back and work not lost.

Only an official install can check for and download updates (a hand-built pb has no release source), so this row
installs the release before the latest with the published installer and updates it to the latest, which has to be a
release of the build under test (else SETUP-FAIL; E2E_ALLOW_STALE_RELEASE=1 only dry-runs it).

On Windows the installer is run as the console's Add-machine command runs it, with the enrollment token, so it pairs
by itself; browser approval of a bare one-liner is G-03's and G-10's.
"""
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.core import config
from e2e.fixtures import build, devices
from e2e.suites.golden import common, lifecycle

TICKS = 45  # two seconds each: the exec outlives the download and the switch
UPDATE_TIMEOUT = 900
BACK_BOUND = 180
HEALTH_CHECK_BOUND = 720  # "up to 10 minutes" (cli update messages) plus 2


def update_status(t, device):
    return common.pb_json(t, device, 'update', 'status', '--json', timeout=150)


@golden('G-25', title='pb update: check, download, install; daemon back; an open exec survives or reconnects',
        platforms=P.HOSTS,
        asserts=['pb update check reports the newer release as available and verified',
                 'pb update download then install succeed', 'pb --version is the new release',
                 'the daemon and hostd itself are back (one hostd process that stays) and the account sees the machine Online; '
                 'doctor clean at the end (containers: serving again)',
                 'an exec that was running during the update finishes completely, or ends and a new one works within 90 s',
                 'pb update status agrees: current version is the new one and nothing is pending'],
        timeout=2400, needs=['account', 'devices:2', 'published-release'],
        breaks={'daemon-stopped-after-update': 'the daemon is stopped right after the update installed'})
def run(t):
    with t.setup('the published releases'):
        latest = build.check_published(t)
        previous = build.release_before(latest)
        t.note('update_from_to', f'{previous} -> {latest}')
    account = t.account()
    peer = t.machine(account, 'peer', platform=P.LINUX)
    with t.setup('pb login on the peer'):
        common.sign_in(t, peer, account)
    device = t.device('machine')
    name = t.unique('g25')
    with t.setup(f'install release {previous} with the published installer and pair it'):
        t.note('install', f'published {previous}')
        if device.is_windows:
            # the address users are given, as is: it redirects by client; an appended /install.ps1 is a 404
            devices.published_paired_install(t, device, config.install_url(), name, account.enrollment_token(),
                                             environment={'PB_VERSION': previous}).ok()
        else:
            how = {}
            if device.os == 'container':
                device.hostname = name
            else:
                how['options'] = '--no-setup'
            devices.published_install(t, device, config.install_url(), environment={'PB_VERSION': previous}, **how).ok()
            device.pair(name, t.secret(account.enrollment_token())).ok()
        online = devices.wait_online(t, account, name)
        device.machine_id = device.machine_id or online.get('id', '')
        t.equal(lifecycle.installed_version(t, device), previous, 'installed release before the update')

    ticking = None
    with t.step('an exec is running on the machine'):
        script = (f'foreach ($i in 1..{TICKS}) {{ "tick$i"; Start-Sleep 2 }}; "finished"' if device.is_windows
                  else f'i=0; while [ $i -lt {TICKS} ]; do i=$((i+1)); echo tick$i; sleep 2; done; echo finished')
        ticking = peer.spawn_pb('exec', name, '--timeout', '10m', '--', *device.shell(script))
        ticking.expect(r'tick2\b', 120)

    with t.step('pb update check'):
        check = common.pb_json(t, device, 'update', 'check', '--json', timeout=300)
        t.equal(check.get('installed_version'), previous, 'installed_version')
        t.equal(check.get('latest_version'), latest, 'latest_version')
        t.equal(check.get('update_available'), True, 'update_available')
        t.equal(check.get('verified'), True, 'verified')

    with t.step('pb update download'):
        common.pb_json(t, device, 'update', 'download', '--json', timeout=UPDATE_TIMEOUT)
        status = update_status(t, device)
        candidate = (status.get('candidate') or {}).get('id', '')
        t.check(candidate, f'pb update status names no downloaded candidate: {status}')

    with t.step('pb update installs it'):
        result = device.pb('update', '--approve', candidate, '--force', '--json', timeout=UPDATE_TIMEOUT)
        t.equal(result.code, 0, f'pb update exit ({result.output[-1500:]})')

    if t.broken('daemon-stopped-after-update'):
        device.daemon_stop()

    with t.step('pb --version is the new release'):
        t.wait_until(lambda: latest in device.pb('--version', timeout=90).stdout, 180, f'pb --version says {latest}', interval=5)

    with t.step('the daemon is back'):
        if device.os == 'container':
            t.wait_until(lambda: device.daemon_running(), 90, 'pb daemon --foreground running again', interval=3)
        else:
            def serving():
                data = common.pb_json(t, device, 'service', 'status', '--json', timeout=150)
                assert data.get('status') in ('running', 'active'), str(data)
                return True
            t.wait_until(serving, BACK_BOUND, 'pb service status says running again', interval=5)
        lifecycle.hostd_up(t, device, 'hostd running again after the update', timeout=BACK_BOUND)
        lifecycle.wait_online(t, account, name, timeout=BACK_BOUND)

    with t.step('the running exec survived, or exec reconnects', independent=True):
        outcome = ticking.wait(TICKS * 2 + 300)
        if outcome.code == 0 and 'finished' in outcome.stdout:
            t.check(all(f'tick{i}' in outcome.stdout for i in range(1, TICKS + 1)), 'the surviving exec lost output')
            t.note('exec_during_update', 'survived')
        else:
            t.note('exec_during_update', f'ended with exit {outcome.code}: {outcome.stdout[-300:]}')

            def again():
                reply = peer.pb('exec', name, '--timeout', '30s', '--', *device.echo('back'), timeout=60)
                assert reply.code == 0 and 'back' in reply.stdout, reply.output[-500:]
                return True
            t.wait_until(again, 90, 'a new exec after the update', interval=5)

    with t.step('pb update status agrees'):
        def settled():
            status = update_status(t, device)
            assert (status.get('cli_version') == latest and not status.get('update_available')
                    and not status.get('activation_pending') and not status.get('activation_failure')), str(status)[:800]
            return status
        # the product holds an update "pending" until its own post-update health check passes (up to 10 minutes)
        t.wait_until(settled, HEALTH_CHECK_BOUND, 'pb update status shows the new version with nothing pending', interval=15)
        if device.os != 'container':
            lifecycle.clean_doctor(t, device, 'pb doctor after the update finished', timeout=120)
