"""G-52: pb switch between Personal and a team, pb auth status/logout/login, pb setup recovery, and pb reset then pb pair.

Wraps tools/device-smoke workspace_lifecycle.py, setup_recovery.py (Ctrl-C and network fault), auth_lifecycle.py and
reset_lifecycle.py on this cell's own account and machine (e2e/fixtures/smoke_g52.py). The shared machine is signed out
and reset by these checks, so the row is LAST: the non-destructive checks run first, the network cut, the logout and
the reset after them, and the machine is signed in again before the row ends.

The workspace check needs a team the smoke cannot buy itself (team creation opens a paid Checkout), so the row buys
one in the console (teams.create) and gives it to the check as PAPERBOAT_SMOKE_TEAM; the account's deletion removes it.
"""
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import smoke_g52, smokerun, teams
from e2e.suites.golden import common


def restore_sign_in(t, device, owner):
    """The machine is signed in as the owner: a step that left it signed out (or the cleanup) signs it back in."""
    if common.pb_json(t, device, 'auth', 'status', '--json').get('signed_in') is not True:
        common.sign_in(t, device, owner)


def recover(t, device, directory, owner, reset, scratch):
    """Cleanup. A reset that failed before its pair ran leaves the machine unpaired, so finish the pair (reset_lifecycle
    pair), then sign in again, then prove the machine is enrolled and answers: otherwise this cell fails here."""
    try:
        if reset['started'] and not reset['paired']:
            code, output = smoke_g52.run_script(device, directory, 'reset_lifecycle', ['pair'], None, 900, scratch)
            t.log(f'reset_lifecycle pair after a failed reset exit={code}\n{output[-1500:]}')
    finally:
        smoke_g52.drop_scratch(scratch)
    restore_sign_in(t, device, owner)
    if reset['started']:
        t.wait_until(lambda: device.pb('exec', device.name, '--timeout', '30s', '--', *device.echo('enrolled'),
                                       timeout=60).code == 0, 180, 'the machine is enrolled and answers after the reset step',
                     interval=5)


def expect(found, *keys):
    """Each key of a smoke receipt must be true; the step names what was not."""
    for key in keys:
        assert found.get(key) is True, f'smoke receipt does not say {key}: {found}'


@golden('G-52', title='pb switch Personal and team; pb auth status, logout and login; pb setup recovery; pb reset then pb pair',
        platforms=P.HOSTS,
        asserts=['pb switch to a team with no machines shows no personal machine or environment, pb switch personal '
                 'restores the personal list, and the machine enrollment is unchanged',
                 'pb setup interrupted with Ctrl-C after enrollment recovers the same machine identity, Inbox and a healthy pb doctor',
                 'pb logout reports the session revoked on the server; signed-out commands say to run pb login; pb login '
                 'approved in the browser restores sign-in and pb exec works (LAST)',
                 'pb setup with the server connection cut mid-pair recovers the same machine identity (LAST)',
                 'pb reset refuses a wrong hostname and changes nothing; the exact reset then pb pair make a new record with '
                 'the same name and local address, the old record is gone and the Inbox file is kept (LAST)',
                 'the machine is signed in as the owner at the end'],
        timeout=3600, needs=['account', 'devices:1', 'browser'],
        breaks={'signed-out': 'the machine is signed out before the workspace check starts',
                'no-team': 'the workspace check is given a team that does not exist'})
def run(t):
    owner = t.account()
    device = common.single(t, owner)
    with t.setup('copy the smoke checks to the machine'):
        directory = smokerun.stage(device, *smoke_g52.SCRIPTS)
    with t.setup('a paid team for the workspace check'):
        team = teams.create(t, owner, strict=True)
    if device.platform == P.MACOS:
        # The smoke checks require a healthy pb doctor, and on a Mac that includes the approved browser certificate.
        # Allowed for the whole row (pb reset then pb pair installs it again); restored after the recover cleanup.
        with t.setup('macOS: the browser certificate approved as the person at the screen would'):
            common.allow_trust_without_dialog(t, device)
            device.pb('trust', timeout=300).ok()
    scratch, reset = smoke_g52.make_scratch(device), {'started': False, 'paired': False}
    t.cleanup(lambda: recover(t, device, directory, owner, reset, scratch), 'finish an interrupted reset, sign the machine back in')
    if t.broken('signed-out'):
        device.pb('logout', '--json', timeout=60).ok()
    team_env = {'PAPERBOAT_SMOKE_TEAM': t.unique('gpnoteam') if t.broken('no-team') else team}

    with t.step('pb switch to the empty team and back: no personal machines there, enrollment unchanged', independent=True):
        found = smoke_g52.check(device, directory, 'workspace_lifecycle', [], 'workspace-switch', 900, team_env)
        expect(found, 'empty_team_isolated', 'enrollment_preserved')
    with t.step('pb setup interrupted with Ctrl-C recovers the same identity', independent=True):
        found = smoke_g52.check(device, directory, 'setup_recovery', ['sigint'], 'setup-recovery-sigint', 900)
        expect(found, 'same_identity')

    # LAST: the steps below sign the shared machine out, cut its connection or reset it.
    with t.step('pb setup with the server connection cut recovers the same identity (LAST)', independent=True):
        restore_sign_in(t, device, owner)
        found = smoke_g52.check(device, directory, 'setup_recovery', ['network'], 'setup-recovery-network', 900)
        expect(found, 'same_identity')
    with t.step('pb logout revokes; signed-out commands say pb login; a browser approval signs in again (LAST)',
                independent=True):
        restore_sign_in(t, device, owner)
        job = smoke_g52.Background(device, directory, 'auth_lifecycle', device.name, {}, 'auth')
        try:
            link = t.wait_until(job.approval_link, 300, 'pb login prints its approval link', interval=2)
            owner.approve_cli_login(t.secret(link))
            code, output = t.wait_until(job.ended, 900, 'the auth check ends', interval=5)
        finally:
            job.discard()
        receipt = smokerun.judge(code, output, 'auth-lifecycle')
        expect(receipt, 'logout_revokes', 'signed_out_hint', 'login_restores')
    with t.step('pb reset refuses a wrong hostname; reset then pb pair replaces the record (LAST)', independent=True):
        restore_sign_in(t, device, owner)
        reset['started'] = True
        smoke_g52.phase(device, directory, 'reset_lifecycle', ['reset'], scratch=scratch)
        reset['paired'] = True  # the pair phase removes its state whether it works or not
        found = smoke_g52.check(device, directory, 'reset_lifecycle', ['pair'], 'reset-lifecycle', 900, scratch=scratch)
        expect(found, 'wrong_hostname_refused', 'new_record_same_alias', 'old_record_removed', 'local_address_kept',
               'inbox_preserved')
    restore_sign_in(t, device, owner)
