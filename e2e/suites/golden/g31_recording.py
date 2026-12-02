"""G-31: a recording opened from a machine tab plays like the one at its own address, and the team's recording checks
(tools/device-smoke: recordings_key_rotation.py, recordings_lifecycle.py, team_bucket_lifecycle.py) run on the same team.

The row says "Terminals tab", but the console's machine Terminals tab lists no recordings (it has only open and
closed sessions); the machine page's Recordings tab is the machine-tab entry, and that is what is driven here.

Extension (G-31 team part, wrapping tools/device-smoke): on a fresh paid team with a member, the recording key is replaced
and reset first (the smoke needs a team with NO key; its recordings start in the console through g31_record_start), then the
team's four recordings checks run on the controller under its own pb client, and last the owner's machine records and
archives to the team's own S3 bucket. The key is valid again after the reset, which the later checks rely on.
Last, because it ends the team's plan: recordings_planloss.py (F25-03) records while the team's Stripe sandbox subscription is
cancelled at once (planloss_g31), as a user loses the plan."""
import secrets

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import controller_pb, planloss_g31, recordings_smoke, smoke_g31k, teams
from e2e.suites.golden import common

SMOKE_PHASES = (('manual', 'recordings: start, stop, list, export and play while REC is on'),
                ('second', 'recordings: a client attaching mid-recording shows REC'),
                ('rule', 'recordings: a record rule starts a recording and removing it stops new ones'),
                ('long', 'recordings: a long recording exports whole'))


@golden('G-31', title='A recording opened from a machine tab plays under the same rules as /recordings/<id>',
        platforms=(P.WEB,),
        asserts=['a console terminal can be recorded after the vault is created',
                 "the machine's Recordings tab lists it and opens /recordings/<id>",
                 'from the tab and by its address alike: locked until the vault password, a wrong password '
                 'refused, then it plays the recorded output, with the same length', 'no 5xx',
                 'team recording key: the first console recording makes the key, replace keeps older recordings readable '
                 'for the member, reset makes them and new ones unreadable for everyone; the member is refused after reset',
                 'the team smoke (recordings_lifecycle.py): manual start and stop with REC, list, export and play',
                 'the team smoke: a client attaching mid-recording shows REC',
                 'the team smoke: a record rule starts a recording; removing it stops new ones',
                 'the team smoke: a long recording exports whole',
                 'team: the team bucket refuses a private address and a wrong secret, saves without showing the secret, '
                 'archives a recording to the bucket as ciphertext, replays it with --archive and removes it',
                 'plan loss (last): with a recording running, the team\'s Stripe subscription is cancelled at once; after the '
                 'webhook the team\'s recordings are refused with team_plan_required and a new start is refused; the '
                 'recording is kept (state ended, at least one segment) and ended at the loss with no stop sent'],
        timeout=3600, needs=['account:2', 'team', 'devices:2', 'browser'],
        breaks={'replay-unavailable': "the recording's data cannot be fetched when opened from the tab",
                'cancel-not-sent': 'the Stripe cancel is not sent, so the plan is never lost'})
def run(t):
    account = t.account('owner')
    member = t.account('member')
    machine = t.machine(account, 'host', platform=P.LINUX)
    member_machine = t.machine(member, 'member-machine', platform=P.LINUX)
    session = t.browser(account, name='recorder')
    password = t.secret(f'Vault-{secrets.token_urlsafe(18)}')
    broken = t.broken('replay-unavailable')
    with t.step('record, then play from the machine tab and by address'):
        session.run('g31_recording', args={'machineId': machine.machine_id, 'windows': False, 'tag': t.tag,
                                           'vaultPassword': password, 'breakReplay': broken}, timeout=900)

    with t.setup('a paid team with the member in it; the member signs in and has an unlocked vault'):
        team = teams.create_with_member(t, account, member)
        common.sign_in(t, member_machine, member)
        member_password = t.secret(f'Vault-{secrets.token_urlsafe(18)}')
        smoke_g31k.member_vault(t, member_machine, member_password)

    def generation():
        return account.data('GET', f'/teams/{team.id}')['generation']

    with t.setup('pb login on the host, then the machine is shared with the team, the terminal granted to all members'):
        common.sign_in(t, machine, account)
        common.pb_json(t, machine, 'team', 'machine', 'share', team.id, machine.machine_id, '--generation',
                       str(generation()), '--json', timeout=120)
        t.cleanup(lambda: machine.pb('team', 'machine', 'unshare', team.id, machine.machine_id, '--generation',
                                     str(generation()), '--json', timeout=120), "end the machine's sharing with the team")
        common.pb_json(t, machine, 'team', 'machine', 'grant', team.id, machine.machine_id, '--all-members',
                       '--capability', 'terminal', '--active', '--generation', str(generation()), '--json', timeout=120)
    with t.setup('a pb client on the controller, signed in to the account'):
        client = controller_pb.Client(t, account)
        t.cleanup(client.close, 'remove the controller pb client and its sign-in')
        client.sign_in()
    vault = client.vault_file(password)
    with t.setup('the owner unlocks the vault on the machine for the bucket smoke'):
        password_file = smoke_g31k.secret_file(t, machine, 'g31k-vault.pw', password + '\n')

    with t.step('team recording key: the first console recording makes it, replace, reset, the member refused after reset'):
        smoke_g31k.key_rotation_step(t, client, session, password, team, machine, member_machine, vault)
    for phase, what in SMOKE_PHASES:
        with t.step(what):
            recordings_smoke.run_phase(t, client, phase, team.id, machine.machine_id, vault)
    with t.step('team bucket: refusals, a saved bucket, an archived recording that replays from it, remove'):
        smoke_g31k.bucket_step(t, team, machine, password_file)
    with t.step('plan loss (last): the Stripe subscription cancelled while recording; recordings refused, the recording kept'):
        planloss_g31.step(t, client, team, account, machine.machine_id, vault, sabotage=t.broken('cancel-not-sent'))
