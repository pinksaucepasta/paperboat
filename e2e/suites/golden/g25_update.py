"""G-25: an installed release updates to the current one with the daemon back and work not lost.

Only an official install can check for and download updates (a hand-built pb has no release source), so this row
installs the release before the latest with the published installer and updates it to the latest, which has to be a
release of the build under test (else SETUP-FAIL; E2E_ALLOW_STALE_RELEASE=1 only dry-runs it).

The peer starts on that same previous release: it drives every `pb exec` in the row, including the one running
during the update, and a newer client's stream is refused by an older target (the version-skew guard in
cli/cmd/pb/machine_version_skew.go names exactly that), so a build-under-test peer could never start the exec.
An older peer exec'ing to the updated machine is the supported direction (the guard fires only when the target
is older), and after the update the peer is used only as an exec client, so it stays on the previous release.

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

On Windows this row also sets the Paperboat service start Manual, then Disabled (sc.exe config). The product's
ServiceDisabled (hostinstall) makes the automatic updater leave such a machine as it is: after a settings change wakes
the scheduler, the check defers to the 5-minute retry floor (`pb update status` next_check minus last_check), the
version does not move and exec still works, and the start type and settings are restored afterwards. A manual
`pb update` is deliberately not refused for a Manual/Disabled service (rootupdate Now works regardless); only the
automatic updater defers, so that is what is asserted.

EXPECTED RED (product bug, fix in flight): a manual update with the service Disabled swaps the binary and exits for
SCM recovery to restart it, but SCM will not start a disabled service, so the machine is left offline with the update
pending. The Windows step below sets the start Disabled and runs a manual update, and asserts the fixed contract:
either the update is refused naming the remedy (enable the service), or the daemon is reachable again within the
back bound. Plain `pb update` is up to date on the installed release and would swap nothing, so the step also runs
`pb update --from` the installed build itself with --force, which drives the same install/restart path Now uses
(rootupdate install(); a same-version supplied build needs --force). The step fails on the current build by design;
its finally/cleanup puts the service Automatic and starts it, so the rollback steps after it still run.
"""
import json
import os
import re
import secrets
import shlex
import time
from datetime import datetime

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
SERVICE_NAME = 'Paperboat'  # hostinstall.WindowsServiceName, as `sc.exe qc` names it
START_WORDS = {'auto': 'AUTO_START', 'demand': 'DEMAND_START', 'disabled': 'DISABLED'}
DEFERRED_MIN_GAP, DEFERRED_MAX_GAP = 60, 600  # the scheduler's retry floor is 5 min (autoupdate.DefaultRetryFloor)
WAKE_BOUND = 180  # a settings change wakes the scheduler at once; its deferred check needs no network
REMOVE_ATTEMPTS, REMOVE_PAUSE = 4, 10
ROLLED_BACK = 'update_rolled_back'  # pb --json: the new version did not start and the previous one was restored
WHY = {'host-exits': 'host child exits at once', 'host-exits-late': 'host child exits 6 s after it started',
       'host-never-ready': 'host child never becomes ready'}
# What each variant's rolled-back error names in error.failed_step (the step that stopped the update; the same
# words in error.message). Every variant's step starts "the new version did not become ready"; the words after
# it say which way the candidate's host child failed, as the live runs recorded (2026-11-30 rollback runs):
# exits at once "exit status 1" (Linux/macOS) or "is still stopped, not running" (Windows), exits late
# "did not keep running" / "did not start serving" / "exited after restart", and never-ready names none of those.
FAILED_STEP_LATE = ('did not keep running', 'did not start serving', 'exited after')
FAILED_STEP_EXITS = ('exit status', 'still stopped, not running')


def failed_step_problem(variant, error):
    """'' when the rolled-back error's failed_step names this variant's failure, else why it does not. The
    error-reason check the old device rows made (official_update.py: the tampered bundle's refusal left the
    install untouched; update_crossbuild.py: each switch ends ready on the target version): a rolled_back code
    from some other step must not pass for this candidate."""
    step = str((error or {}).get('failed_step') or '')
    text = f"{step} {(error or {}).get('message') or ''}".lower()
    if 'did not become ready' not in text and 'never became ready' not in text and 'not become ready' not in text:
        return f'failed_step {step!r} does not say the new version did not become ready'
    late = any(word in text for word in FAILED_STEP_LATE)
    exits = any(word in text for word in FAILED_STEP_EXITS)
    if variant == 'host-exits-late':
        if not late:
            return f'failed_step {step!r} does not say the host child stopped after it started (want one of {FAILED_STEP_LATE})'
    elif variant == 'host-exits':
        if late or not exits:
            return f'failed_step {step!r} does not say the host child exited at once (want one of {FAILED_STEP_EXITS})'
    elif variant == 'host-never-ready':
        if late or exits:
            return f'failed_step {step!r} says the host child exited or stopped, but this candidate never becomes ready and stays up'
    return ''


def host_child_pids(detail):
    """The host child pids a Device.host_state detail names (linux/macos/windows: "host child pids [..]";
    containers: "host child processes in the container: [..]"); [] when it names none."""
    match = re.search(r'host child (?:pids|processes in the container):? \[([0-9, ]*)\]', detail or '')
    if not match:
        return []
    return [int(word) for word in match.group(1).split(',') if word.strip()]


def update_status(t, device):
    return common.pb_json(t, device, 'update', 'status', '--json', timeout=150)


def parse_start_type(output):
    """The START_TYPE word of `sc.exe qc Paperboat` (AUTO_START, DEMAND_START or DISABLED), or None."""
    match = re.search(r'START_TYPE\s*:\s*\d+\s+(AUTO_START|DEMAND_START|DISABLED)\b', output or '')
    return match.group(1) if match else None


def hhmm_after(hhmm, hours):
    """The HH:MM `hours` after the given HH:MM, wrapping at midnight. Raises ValueError on a malformed time."""
    parts = (hhmm or '').split(':')
    if len(parts) != 2:
        raise ValueError(f'not an HH:MM time: {hhmm!r}')
    hour, minute = int(parts[0]), int(parts[1])
    if not 0 <= hour <= 23 or not 0 <= minute <= 59:
        raise ValueError(f'not an HH:MM time: {hhmm!r}')
    total = (hour * 60 + minute + hours * 60) % (24 * 60)
    return f'{total // 60:02d}:{total % 60:02d}'


def parse_instant(text):
    """An RFC3339 timestamp from `pb update status`, or None when absent or unreadable."""
    value = str(text or '')
    if not value:
        return None
    try:
        return datetime.fromisoformat(value[:-1] + '+00:00' if value.endswith('Z') else value)
    except ValueError:
        return None


def deferred_gap(status):
    """Seconds between the automatic scheduler's last and next check (its retry floor when a check deferred)."""
    last, nxt = parse_instant(status.get('last_check')), parse_instant(status.get('next_check'))
    if last is None or nxt is None:
        return None
    return (nxt - last).total_seconds()


def set_service_start_type(device, word):
    device.sh(f'sc.exe config {SERVICE_NAME} start= {word}', timeout=60).ok()


def service_start_type(device):
    return parse_start_type(device.sh(f'sc.exe qc {SERVICE_NAME}', timeout=60).ok().stdout)


def set_update_settings(device, enabled, hhmm):
    device.pb('update', 'settings', f"--auto={'true' if enabled else 'false'}", '--time', hhmm, timeout=90).ok()


def automatic_deferred_when_service_not_automatic(t, peer, device, name, version):
    """Windows: with the service start Manual, then Disabled, the scheduled automatic check defers instead of
    acting (hostinstall.ServiceDisabled -> paperboatd updateEligible -> rootupdate automaticCheck Deferred), while
    the running machine is otherwise unchanged. A deferred check is the one whose next check sits at the scheduler's
    retry floor (autoupdate scheduler.go: a deferred result reschedules in RetryFloor, an ordinary one in hours or
    at the next maintenance window, which this step keeps hours away). `pb update settings` wakes the scheduler, so
    the check runs inside the bound instead of at the next jittered hour. The cleanup is registered before the first
    change, and the step itself puts Automatic and the original settings back before returning, because the rollback
    steps after it restart the service through SCM recovery."""
    if not device.is_windows:
        return
    schedule = update_status(t, device).get('settings') or {}
    original_time = schedule.get('local_time') or '04:00'
    original_auto = schedule.get('enabled', True)
    shown = device.sh("Get-Date -Format 'HH:mm'", timeout=60).ok().stdout
    match = re.search(r'(\d{2}:\d{2})', shown)
    t.check(match is not None, f'the device did not report its local time: {shown[-200:]!r}')
    far = {word: hhmm_after(match.group(1), hours) for word, hours in (('demand', 2), ('disabled', 4))}
    left_automatic = t.broken('service-not-disabled')

    def restore():
        set_update_settings(device, original_auto, original_time)
        set_service_start_type(device, 'auto')

    def restore_quietly():
        try:
            restore()
        except Exception:
            pass  # the registered cleanup retries at the end of the cell; never mask the step's own failure

    t.cleanup(restore, 'restore the Paperboat service start type and update settings')
    try:
        for word, label in (('demand', 'Manual'), ('disabled', 'Disabled')):
            what = f'Windows: the automatic update check defers while the service start is {label}'
            with t.step(what, independent=True):
                if left_automatic:
                    t.note(f'service_start_sabotage {word}', 'left Automatic')
                else:
                    set_service_start_type(device, word)
                    t.equal(service_start_type(device), START_WORDS[word],
                            f'service start type after sc.exe config start= {word}')
                before = update_status(t, device).get('last_check') or ''
                set_update_settings(device, True, far[word])

                def checked():
                    now = update_status(t, device)
                    assert (now.get('last_check') or '') not in ('', before), str(now)[:300]
                    return now
                settled = t.wait_until(checked, WAKE_BOUND, 'the scheduled automatic check ran', interval=5)
                gap = deferred_gap(settled)
                t.note(f'automatic_check_gap_seconds {word}', gap)
                t.check(gap is not None and DEFERRED_MIN_GAP <= gap <= DEFERRED_MAX_GAP,
                        f'the automatic check was not deferred to the retry floor while the service start is {label} '
                        f'(next check {gap} s after the last, want {DEFERRED_MIN_GAP}..{DEFERRED_MAX_GAP} s): '
                        f'{str(settled)[:500]}')
                t.equal(lifecycle.installed_version(t, device), version,
                        f'installed version while the service start is {label}')
                reply = peer.pb('exec', name, '--timeout', '30s', '--', *device.echo('deferred'), timeout=60)
                t.check(reply.code == 0 and 'deferred' in reply.stdout,
                        f'pb exec while the service start is {label}: {reply.output[-400:]}')
    finally:
        restore_quietly()
    t.equal(service_start_type(device), START_WORDS['auto'], 'service start type restored to Automatic')


def refusal_names_remedy(text):
    """True when an update refusal tells the user to enable the Paperboat service (any of its wordings)."""
    lowered = (text or '').lower()
    return 'service' in lowered and any(word in lowered for word in ('enable', 'services.msc', 'start=', 'automatic'))


def update_outcome(text):
    """The `result` of a `pb update --json` answer (updated, up_to_date, ...), or '' when there is none."""
    try:
        value = common.payload(common.document(text or ''))
    except Exception:
        return ''
    return value.get('result', '') if isinstance(value, dict) else ''


def restore_service(device):
    """The Paperboat service back on Automatic start, started if it is stopped (a disabled service is not)."""
    set_service_start_type(device, 'auto')
    device.sh(f'Start-Service -Name {SERVICE_NAME} -ErrorAction SilentlyContinue', timeout=120)


def manual_update_on_disabled_service(t, peer, device, name, version):
    """EXPECTED RED until the product fix: a manual update while the Paperboat service start is Disabled must not
    strand the machine. On Windows the update swaps pb.exe and exits for SCM recovery to restart the service
    (rootupdate restartSoon -> windowsPlatform.Restart exit 3); SCM does not start a disabled service, so no new
    paperboatd ever answers, the pending update never confirms and the machine stays offline. The fixed contract
    asserted here is the disjunction: the manual update is refused before anything changes, with a message telling
    the user to enable the service, or it goes ahead and the daemon is reachable again within BACK_BOUND. Plain
    `pb update` on the installed release is up to date and swaps nothing, so after an up-to-date answer the step
    also runs `pb update --from` the installed build with --force (the same install path, same-version forced);
    an `updated` answer from plain `pb update` (a build that was behind) already counts as the attempt. The
    Automatic-and-start cleanup is registered before the first change, and the step's finally recovers the same way
    so the rollback steps after it run on the restored machine even while this step is red."""
    if not device.is_windows:
        return
    t.cleanup(lambda: restore_service(device), 'restore the Paperboat service to Automatic and start it')
    staged = device.stage_build(build.manifest(), f'pb-same-{secrets.token_hex(3)}.exe')
    t.cleanup(lambda: remove(device, staged), 'remove the staged same-version update candidate')

    def exec_works():
        reply = peer.pb('exec', name, '--timeout', '30s', '--', *device.echo('back'), timeout=60)
        assert reply.code == 0 and 'back' in reply.stdout, reply.output[-600:]
        return True

    def refused(result, how):
        output = (result.stdout or '') + (result.stderr or '')
        t.note(f'disabled_service_update_refusal {how}', output[-500:].replace('\n', ' '))
        t.check(refusal_names_remedy(output),
                f'the {how} refusal does not tell the user to enable the Paperboat service: {output[-800:]}')
        t.equal(service_start_type(device), START_WORDS['disabled'], 'service start type after the refused update')
        t.equal(lifecycle.installed_version(t, device), version, 'installed version after the refused update')
        t.check(exec_works(), 'exec after the refused update')

    def reachable_again():
        t.wait_until(exec_works, BACK_BOUND, 'pb exec again after the update on a Disabled service', interval=5)
        t.equal(lifecycle.installed_version(t, device), version, 'installed version after the update')

    def recover_quietly():
        try:
            restore_service(device)
            t.wait_until(exec_works, BACK_BOUND, 'pb exec after restoring the service to Automatic', interval=5)
        except Exception:
            pass  # the registered cleanup retries at the end of the cell; never mask this step's own result

    what = ('Windows: a manual update with the service Disabled refuses naming the remedy or leaves the daemon '
            'reachable (EXPECTED RED until the fix)')
    try:
        with t.step(what, independent=True):
            set_service_start_type(device, 'disabled')
            t.equal(service_start_type(device), START_WORDS['disabled'], 'service start type set to Disabled')
            now = device.pb('update', '--json', timeout=UPDATE_TIMEOUT)
            t.note('disabled_service_pb_update_exit', now.code)
            t.note('disabled_service_pb_update_outcome', update_outcome(now.stdout))
            if now.code != 0:
                refused(now, 'pb update')
            elif update_outcome(now.stdout) == 'updated':
                reachable_again()
            else:
                supplied = device.pb('update', '--from', staged, '--force', '--json', timeout=UPDATE_TIMEOUT)
                t.note('disabled_service_update_from_exit', supplied.code)
                t.note('disabled_service_update_from_outcome', update_outcome(supplied.stdout))
                if supplied.code != 0:
                    refused(supplied, 'pb update --from')
                else:
                    reachable_again()
    finally:
        recover_quietly()
    t.equal(service_start_type(device), START_WORDS['auto'], 'service start type restored to Automatic')


def install_previous_paired(t, device, name, account, previous):
    """Install release `previous` with the published installer and pair this computer under `name`: on Windows the
    console's Add-machine one-liner (it pairs by itself), elsewhere the installer without setup, then `pb pair`."""
    if device.is_windows:
        # the address users are given, as is: it redirects by client; an appended /install.ps1 is a 404
        devices.published_paired_install(t, device, config.install_url(), name, account.enrollment_token(),
                                         environment={'PB_VERSION': previous}).ok()
        return
    how = {}
    if device.os == 'container':
        device.hostname = name
    else:
        how['options'] = '--no-setup'
    devices.published_install(t, device, config.install_url(), environment={'PB_VERSION': previous}, **how).ok()
    device.pair(name, t.secret(account.enrollment_token())).ok()


@golden('G-25', title='pb update: check, download, install; daemon back; an open exec survives or reconnects',
        platforms=P.HOSTS,
        asserts=['pb update check reports the newer release as available and verified',
                 'pb update installs the new release and says so', 'pb --version is the new release',
                 'the daemon and its host child are back (one host child process that stays) and the account sees the machine Online; '
                 'doctor clean at the end (containers: serving again)',
                 'an exec that was running during the update finishes completely, or ends and a new one works within 90 s',
                 'pb update status agrees: current version is the new one and nothing is pending',
                 'pb update --from a candidate whose host child exits at once fails and says it rolled back',
                 'the same for a host child that exits 6 s after it started, and for one that stays up without becoming ready',
                 'the error\'s failed_step names that variant\'s failure (exited at once, exited after it started, '
                 'or never became ready)',
                 'after the rollbacks a second update installs',
                 'after each, pb exec works within 30 s, exactly one host child serves (the previous generation '
                 'alone, no leftover) and the version is unchanged',
                 'Windows: while the Paperboat service start is Manual and then Disabled, the automatic update check '
                 'defers to its 5-minute retry floor (version unchanged, exec works); the start type is Automatic '
                 'and the update settings are restored afterwards',
                 'Windows, EXPECTED RED until the product fix: a manual update with the service Disabled is refused '
                 'naming the remedy or leaves the daemon reachable again; the machine is not left offline/pending'],
        timeout=3600, needs=['account', 'devices:2', 'published-release', 'broken-candidate'],
        breaks={'daemon-stopped-after-update': 'the daemon is stopped right after the update installed',
                'service-not-disabled': 'the Paperboat service is left on Automatic, so the automatic check is not deferred'})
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
    peer = t.device('peer', platform=P.LINUX)
    peer_name = t.unique('peer')
    with t.setup(f'install release {previous} on the peer and pair it'):
        t.note('peer_install', f'published {previous}')
        install_previous_paired(t, peer, peer_name, account, previous)
        online = devices.wait_online(t, account, peer_name)
        peer.machine_id = peer.machine_id or online.get('id', '')
        t.equal(lifecycle.installed_version(t, peer), previous, 'peer release before the update')
    with t.setup('pb login on the peer'):
        common.sign_in(t, peer, account)
    device = t.device('machine')
    name = t.unique('g25')
    with t.setup(f'install release {previous} with the published installer and pair it'):
        t.note('install', f'published {previous}')
        install_previous_paired(t, device, name, account, previous)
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

    with t.step('pb update installs it'):
        result = device.pb('update', '--json', timeout=UPDATE_TIMEOUT)
        t.equal(result.code, 0, f'pb update exit ({result.output[-1500:]})')
        data = common.payload(common.document(result.stdout or result.stderr))
        t.equal((data.get('result'), data.get('to')), ('updated', latest), 'what pb update says it did')

    if t.broken('daemon-stopped-after-update'):
        device.daemon_stop()

    with t.step('pb --version is the new release'):
        t.wait_until(lambda: latest in device.pb('--version', timeout=90).stdout, 180, f'pb --version says {latest}', interval=5)

    with t.step('the daemon is back'):
        if device.os == 'container':
            t.wait_until(lambda: device.daemon_running(), 90, 'pb daemon --foreground running again', interval=3)
        else:
            def serving():
                data = common.pb_json(t, device, 'daemon', 'status', '--json', timeout=150)
                assert data.get('status') in ('running', 'active'), str(data)
                return True
            t.wait_until(serving, BACK_BOUND, 'pb daemon status says running again', interval=5)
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

    automatic_deferred_when_service_not_automatic(t, peer, device, name, latest)
    manual_update_on_disabled_service(t, peer, device, name, latest)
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
    automatic_deferred_when_service_not_automatic(t, peer, device, name, version)
    manual_update_on_disabled_service(t, peer, device, name, version)
    broken_update_rolls_back(t, peer, device, name, version, broken)


def candidates(t):
    """{name: manifest} of the broken candidates this cell runs, in order."""
    return {variant: build.broken(variant) for variant in build.rollback_variants()}


def broken_update_rolls_back(t, peer, device, name, latest, manifests):
    """Each candidate in turn on the same machine. The next one is only judged on a machine the last one left as it
    was; otherwise the rest are noted as not run (the cell has failed by then)."""
    waiting = list(manifests)
    failed = len(t.failed_steps)
    t.note('rollback_candidates', ', '.join(waiting))
    while waiting:
        variant = waiting.pop(0)
        if not one_rolls_back(t, peer, device, name, latest, variant, manifests[variant]) and waiting:
            t.note('rollback_candidates_not_run',
                   f'{", ".join(waiting)}: {variant} did not leave the machine on {latest} and working')
            return
    if len(t.failed_steps) == failed:
        second_update_installs(t, device)


def second_update_installs(t, device):
    """A rolled-back update leaves nothing in the way of the next one: the installed build, forced, installs."""
    with t.step('after the rollbacks a second update installs', independent=True):
        suffix = secrets.token_hex(3)
        staged = device.stage_build(build.manifest(), f'pb-again-{suffix}.exe' if device.is_windows
                                    else f'/tmp/pb-again-{suffix}')
        t.cleanup(lambda: remove(device, staged), 'remove the staged build of the second update')
        data = common.pb_json(t, device, 'update', '--from', staged, '--force', '--json', timeout=UPDATE_TIMEOUT)
        t.equal(data.get('result'), 'updated', 'what the second update says it did')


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
        problem = failed_step_problem(variant, error)
        t.check(not problem, f'the rolled-back error does not name this variant\'s failed step ({variant}): {problem}')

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

    with t.step(f'after the failed update ({variant}) the previous generation serves alone', independent=True):
        # host_up proves one host child stayed up; the count proves it is alone: host-never-ready stays alive
        # until paperboatd closes its pipe, so a leftover candidate generation beside the restored previous one
        # would pass host_up and the version step while two generations serve (the leftover-generation check
        # the old device rows made with their pin/job inventories).
        state = lifecycle.host_up(t, device, 'the old host child running after the failed update', timeout=ROLLBACK_EXEC_BOUND)
        pids = host_child_pids(state.get('detail', ''))
        note('rollback_host_child_pids', pids)
        t.check(len(pids) == 1, f'{len(pids)} host child processes serve after the failed update ({variant}), want '
                                f'the previous generation alone: {state.get("detail")}')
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
