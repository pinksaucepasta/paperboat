"""G-57: the team's own S3 bucket, then the team losing its plan (tools/device-smoke: team_bucket_lifecycle.py,
recordings_planloss.py), on a paid team of its own (split from G-31 to keep both rows under 30 minutes).

The owner buys the team the way G-31 does, shares a Linux machine with it, and makes the team's recording key with one
console recording (first_recording_key.py through the console-start bridge). The bucket step archives a recording to the
public S3 fixture (s3_fixture.py) and replays it. Last, because it ends the team's plan: recordings_planloss.py records while
the team's Stripe sandbox subscription is cancelled at once (planloss_g31). LAST in its cell: it buys a team."""
import secrets

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import controller_pb, planloss_g31, smoke_g31k, teams
from e2e.suites.golden import common


@golden('G-57', title='Team bucket and plan loss',
        platforms=(P.WEB,),
        asserts=['team: the team bucket refuses a private address and a wrong secret, saves without showing the secret, '
                 'archives a recording to the bucket as ciphertext, replays it with --archive and removes it',
                 'plan loss (last): with a recording running, the team\'s Stripe subscription is cancelled at once; after the '
                 'webhook the team\'s recordings are refused with team_plan_required and a new start is refused; the '
                 'recording is kept (state ended, at least one segment) and ended at the loss with no stop sent'],
        timeout=1800, needs=['account', 'team', 'devices:1', 'browser'],
        breaks={'cancel-not-sent': 'the Stripe cancel is not sent, so the plan is never lost'})
def run(t):
    account = t.account('owner')
    machine = t.machine(account, 'host', platform=P.LINUX)
    session = t.browser(account, name='recorder')
    password = t.secret(f'Vault-{secrets.token_urlsafe(18)}')
    sabotage = t.broken('cancel-not-sent')

    with t.setup('a paid team; the owner signs in on the host and has an unlocked vault'):
        team = teams.Team(teams.create(t, account), account, None)
        common.sign_in(t, machine, account)
        smoke_g31k.member_vault(t, machine, password)  # any account's vault: init with the password, then unlock
        password_file = smoke_g31k.secret_file(t, machine, 'g57-vault.pw', password + '\n')
    with t.setup('the machine is shared with the team, the terminal granted to all members'):
        common.pb_json(t, machine, 'team', 'machine', 'share', team.id, machine.machine_id, '--generation',
                       str(team.generation()), '--json', timeout=120)
        t.cleanup(lambda: machine.pb('team', 'machine', 'unshare', team.id, machine.machine_id, '--generation',
                                     str(team.generation()), '--json', timeout=120), "end the machine's sharing with the team")
        common.pb_json(t, machine, 'team', 'machine', 'grant', team.id, machine.machine_id, '--all-members',
                       '--capability', 'terminal', '--active', '--generation', str(team.generation()), '--json', timeout=120)
    with t.setup('a pb client on the controller, signed in to the account'):
        client = controller_pb.Client(t, account)
        t.cleanup(client.close, 'remove the controller pb client and its sign-in')
        client.sign_in()
    vault = client.vault_file(password)
    with t.setup("the team's first recording, started in the console, makes its recording key"):
        smoke_g31k.first_key(t, client, session, password, team, machine, vault)

    with t.step('team bucket: refusals, a saved bucket, an archived recording that replays from it, remove'):
        smoke_g31k.bucket_step(t, team, machine, password_file)
    with t.step('plan loss (last): the Stripe subscription cancelled while recording; recordings refused, the recording kept'):
        planloss_g31.step(t, client, team, account, machine.machine_id, vault, sabotage=sabotage)
