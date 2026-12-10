"""G-25: an installed release updates to the current one with the daemon back and work not lost.

Only an official install can check for and download updates (a hand-built pb has no release source), so this row
installs the release before the latest with the published installer and updates it to the latest, which has to be a
release of the build under test (else SETUP-FAIL; E2E_ALLOW_STALE_RELEASE=1 only dry-runs it).

Then the rollbacks: `pb update --from` broken candidates of the build under test, one after the other: the host child
(`pb daemon __host`) exits at once, exits 6 s after it started, and stays up without ever becoming ready
(fixtures/broken_candidate.py; E2E_G25_VARIANT=<name> runs that one alone; a bare executable is what --from takes, unsigned, as a custom build) has to fail with
update_rolled_back and leave the machine on the release it had, its old host child running and reachable.

Which pb is judged: `pb update --from` and its rollback are run by the pb already installed (it starts the privileged
install, rollback and commit steps from its own executable and waits for the new version itself:
cli/internal/hostruntimecmd install_running_unix.go and _windows.go). Here that is the latest published release.
E2E_G25_ROLLBACK_ONLY=build judges the build under test instead, published or not: it installs that build (the
harness's install_build), pairs it, proves the host child and exec work, and runs only the rollback with its four checks. A pass
in that mode says nothing about updating from a release; the result's note g25_mode says which ran.

On Windows the installer is run as the console's Add-machine command runs it, with the enrollment token, so it pairs
by itself; browser approval of a bare one-liner is G-03's and G-10's.
"""
import json
import os
import secrets
import shlex
import time

from e2e.core import platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.core import config
from e2e.fixtures import build, devices
from e2e.platforms.linux import manifest_version
from e2e.platforms.windows import ps_quote
from e2e.suites.golden import common, lifecycle

TICKS = 45  # two seconds each: the exec outlives the download and the switch
UPDATE_TIMEOUT = 900
BACK_BOUND = 180
HEALTH_CHECK_BOUND = 720  # "up to 10 minutes" (cli update messages) plus 2
ROLLBACK_ONLY = 'E2E_G25_ROLLBACK_ONLY'
ROLLBACK_EXEC_BOUND = 30  # from the moment the failed update returns until pb exec works again
REMOVE_ATTEMPTS, REMOVE_PAUSE = 4, 10
ROLLED_BACK = 'update_rolled_back'  # pb --json: the new version did not start and the previous one was restored
WHY = {'host-exits': 'host child exits at once', 'host-exits-late': 'host child exits 6 s after it started',
       'host-never-ready': 'host child never becomes ready'}


def update_status(t, device):
    return common.pb_json(t, device, 'update', 'status', '--json', timeout=150)


@golden('G-25', title='pb update: check, download, install; daemon back; an open exec survives or reconnects',
        platforms=P.HOSTS,
        asserts=['pb update check reports the newer release as available and verified',
                 'pb update download then install succeed', 'pb --version is the new release',
                 'the daemon and its host child are back (one host child process that stays) and the account sees the machine Online; '
                 'doctor clean at the end (containers: serving again)',
                 'an exec that was running during the update finishes completely, or ends and a new one works within 90 s',
                 'pb update status agrees: current version is the new one and nothing is pending',
                 'pb update --from a candidate whose host child exits at once fails and says it rolled back',
                 'the same for a host child that exits 6 s after it started, and for one that stays up without becoming ready',
                 'after each, pb exec works within 30 s, the host child runs and the version is unchanged'],
        timeout=3600, needs=['account', 'devices:2', 'published-release', 'broken-candidate'],
        breaks={'daemon-stopped-after-update': 'the daemon is stopped right after the update installed'})
def run(t):
    mode = os.environ.get(ROLLBACK_ONLY, '').strip()
    if mode:
        return rollback_on_the_build(t, mode)
    with t.setup('the published releases'):
        latest = build.check_published(t)
        previous = build.release_before(latest)
        t.note('update_from_to', f'{previous} -> {latest}')
    with t.setup('the broken update candidates of the build under test'):
        broken = candidates(t)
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
        lifecycle.host_up(t, device, 'host child running again after the update', timeout=BACK_BOUND)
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

    broken_update_rolls_back(t, peer, device, name, latest, broken)


def rollback_on_the_build(t, mode):
    """The rollback step alone, with the build under test as the installed pb: what judges a fix before it is released."""
    with t.setup(f'the {ROLLBACK_ONLY} mode'):
        if mode != 'build':
            raise V.SetupError(f'{ROLLBACK_ONLY}={mode!r}: the only value is "build" (unset runs the whole row)')
        t.note('g25_mode', 'ROLLBACK ONLY on the build under test: updating from a published release was NOT run')
    with t.setup('the build under test and its broken update candidates'):
        broken = candidates(t)
        version = manifest_version(build.manifest())
    account = t.account()
    peer = t.machine(account, 'peer', platform=P.LINUX)
    with t.setup('pb login on the peer'):
        common.sign_in(t, peer, account)
    device = t.device('machine')
    name = t.unique('g25')
    with t.setup('install the build under test on the machine and pair it, host child running'):
        t.note('install', 'build')
        if device.os == 'container':
            device.hostname = name
        device.install_build(build.manifest()).ok()
        device.pair(name, t.secret(account.enrollment_token())).ok()
        online = devices.wait_online(t, account, name)
        device.machine_id = device.machine_id or online.get('id', '')
        lifecycle.expect_version(t, device, version)
        lifecycle.host_up(t, device, timeout=BACK_BOUND)
    with t.setup('pb exec works before the broken update'):
        def ready():
            answer = peer.pb('exec', name, '--timeout', '30s', '--', *device.echo('ready'), timeout=60)
            assert answer.code == 0 and 'ready' in answer.stdout, answer.output[-600:]
            return True
        t.wait_until(ready, 90, 'pb exec to the freshly paired machine', interval=5)
    broken_update_rolls_back(t, peer, device, name, version, broken)


def candidates(t):
    """{name: manifest} of the broken candidates this cell runs, in order."""
    return {variant: build.broken(variant) for variant in build.rollback_variants()}


def broken_update_rolls_back(t, peer, device, name, latest, manifests):
    """Each candidate in turn on the same machine. The next one is only judged on a machine the last one left as it
    was; otherwise the rest are noted as not run (the cell has failed by then)."""
    waiting = list(manifests)
    t.note('rollback_candidates', ', '.join(waiting))
    while waiting:
        variant = waiting.pop(0)
        if not one_rolls_back(t, peer, device, name, latest, variant, manifests[variant]) and waiting:
            t.note('rollback_candidates_not_run',
                   f'{", ".join(waiting)}: {variant} did not leave the machine on {latest} and working')
            return


def one_rolls_back(t, peer, device, name, latest, variant, manifest):
    """`pb update --from` a candidate that cannot run must fail and leave a working machine on `latest`. Every step is
    independent: one failure does not hide the others, and the cell's cleanup (uninstall check included) runs on
    whatever state this leaves. True when the machine is still on `latest` and working."""
    def note(key, value):
        t.note(f'{key} {variant}', value)

    with t.setup(f'copy the broken update candidate {variant} to the machine'):
        suffix = secrets.token_hex(3)
        # Windows takes a name under the user's profile and returns the full path
        staged = device.stage_build(manifest, f'pb-rollback-{suffix}.exe' if device.is_windows
                                    else f'/tmp/pb-rollback-{suffix}')
        t.cleanup(lambda: remove(device, staged), 'remove the broken update candidate')
        artifacts = json.loads(manifest.read_text())['artifacts']
        copied = device.sha256(staged)
        t.check(copied in {entry['sha256'] for entry in artifacts.values()},
                f'the file on the machine is not a binary of the broken candidate (sha256 {copied})')
        note('broken_candidate_sha256', copied)

    started = returned = time.monotonic()
    with t.step(f'pb update --from a candidate whose {WHY[variant]} fails and says it rolled back', independent=True):
        result = device.pb('update', '--from', staged, '--force', '--json', timeout=UPDATE_TIMEOUT)
        returned = time.monotonic()
        note('rollback_update_seconds', round(returned - started))
        note('rollback_update_exit', result.code)
        t.check(result.code != 124, f'pb update neither succeeded nor failed within {UPDATE_TIMEOUT} s')
        t.check(result.code != 0, f'pb update reported success for a candidate whose {WHY[variant]}: '
                                  f'{result.output[-1500:]}')
        reply = common.document(result.stdout or result.stderr)
        error = (reply.get('error') or {}) if isinstance(reply, dict) else {}
        note('rollback_error', f'{error.get("code")} failed_step={error.get("failed_step", "")}: '
                               f'{str(error.get("message", ""))[:400]}')
        # any other refusal may come before anything was replaced, and then the checks below would prove nothing
        t.check(isinstance(reply, dict) and reply.get('ok') is False and error.get('code') == ROLLED_BACK,
                f'the failure is not {ROLLED_BACK}: {result.output[-1500:]}')

    before = len(t.failed_steps)  # what fails from here on says the machine is not as it was
    with t.step(f'after the failed update ({variant}) pb exec works within {ROLLBACK_EXEC_BOUND} s', independent=True):
        def reply_arrives():
            answer = peer.pb('exec', name, '--timeout', '20s', '--', *device.echo('rolled-back'), timeout=30)
            assert answer.code == 0 and 'rolled-back' in answer.stdout, answer.output[-600:]
            return True
        t.wait_until(reply_arrives, ROLLBACK_EXEC_BOUND, 'pb exec after the failed update', interval=2)
        took = time.monotonic() - returned
        note('rollback_exec_seconds', round(took, 1))
        t.check(took <= ROLLBACK_EXEC_BOUND, f'pb exec first answered {took:.0f} s after the failed update returned')

    with t.step(f'after the failed update ({variant}) the old host child is running', independent=True):
        # the host-exits candidates cannot stay up, so a process that stays is the previous version's;
        # host-never-ready stays alive until paperboatd closes its pipe, so for it the version step below tells which
        # one is installed
        lifecycle.host_up(t, device, 'the old host child running after the failed update', timeout=ROLLBACK_EXEC_BOUND)
        note('rollback_host_proven_seconds', round(time.monotonic() - returned, 1))

    with t.step(f'after the failed update ({variant}) the version is unchanged', independent=True):
        said = device.pb('--version', timeout=90).ok().stdout
        broken_version = json.loads(manifest.read_text())['version']
        t.check(broken_version not in said, f'pb is the broken candidate: {said[-300:]}')
        t.equal(lifecycle.installed_version(t, device), latest, 'installed version after the failed update')
        status = update_status(t, device)
        note('rollback_update_status', str({key: status.get(key) for key in
                                            ('cli_version', 'activation_pending', 'activation_failure',
                                             'failed_update', 'last_failure')})[:900])
        t.equal(status.get('cli_version'), latest, 'pb update status cli_version after the failed update')
    return len(t.failed_steps) == before


def remove(device, path):
    """Delete the staged candidate. Removing twice is harmless, so a lost connection (ssh's own 255: seen when the jump
    host's name did not resolve for a moment, so nothing ran) is tried again."""
    script = (f'Remove-Item -Force -ErrorAction SilentlyContinue -LiteralPath {ps_quote(path)}' if device.is_windows
              else f'rm -f {shlex.quote(path)}')
    for attempt in range(1, REMOVE_ATTEMPTS + 1):
        try:
            done = device.sh(script)
        except V.CheckFailed:  # the driver's "stopped answering": the follow-up probe did not get through either
            if attempt == REMOVE_ATTEMPTS:
                raise
        else:
            if done.code != 255 or attempt == REMOVE_ATTEMPTS:
                done.ok()
                return
        time.sleep(REMOVE_PAUSE)
