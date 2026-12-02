"""G-23: pb team create and invite; the invitee signs up from the mail, joins, sees the team and opens a terminal
on a machine the owner shared with the team.

On the live service a team is paid for: `pb team create` prints a Checkout, paid here with the 4242 card in the
Stripe sandbox. Sharing is two owner steps (share the machine with the team, grant members the terminal)."""
import secrets

from e2e.core import config
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import accounts, teams
from e2e.suites.golden import common


@golden('G-23', title='Team create and invite; invitee signs up from the mail, joins, opens a shared terminal',
        platforms=P.HOSTS,
        asserts=['pb team create gives a test-mode Checkout; once paid pb lists the team',
                 'pb team invite records the invitation mail: to the invited address, subject and text naming the '
                 'team, with a link to the console Team page',
                 'the invitee signs up from that link, joins and sees the team',
                 'with the machine shared and the terminal granted, the invitee opens a terminal on it that '
                 'runs a command', 'no 5xx'],
        timeout=1800, needs=['account', 'devices:1', 'browser'],
        breaks={'invitation-revoked': 'the owner cancels the invitation before the invitee uses its link'})
def run(t):
    owner = t.account('owner')
    with t.setup('the invitee: an inbox, no account yet'):
        member = accounts.pending(t, 'member')
        teams.leave_first(t, member)
        inbox = member.runner.node('account_inbox', args={'identity': member.identity_path}, timeout=180)
        address = t.secret(inbox['email'])
    team = teams.slug(t)
    machine = common.single(t, owner)  # last: on macOS it is the Mac, and the team commands run on it

    with t.step('pb team create, paid in the Stripe sandbox'):
        order = common.pb_json(t, machine, 'team', 'create', team, '--seats', '2', '--interval', 'month',
                               '--accept-terms', '--no-wait', '--json', timeout=150)
        t.check(str(order.get('checkout_url', '')).startswith('https://checkout.stripe.com/'),
                f'pb team create gave no Stripe Checkout: {sorted(order)}')
        teams.create(t, owner, name=team, seats=2, checkout_url=order['checkout_url'], strict=True)
        listed = common.pb_json(t, machine, 'team', 'list', '--json', timeout=90)
        t.check(team in str(listed), f'pb team list does not show the new team: {str(listed)[:600]}')

    def generation():
        return owner.data('GET', f'/teams/{team}')['generation']

    with t.step('pb team invite'):
        invitation = common.pb_json(t, machine, 'team', 'invite', team, address, '--generation', str(generation()),
                                    '--json', timeout=120)
        invitation_id = str(invitation.get('invitation_id') or '')

    # the rehearsal records mail instead of sending it: what would be sent is the recorded row of this invitation
    with t.step('the invitation mail'):
        mail = teams.recorded_invitation(t, invitation_id)
        page = f'{config.console_origin()}/team'
        link = next((url for url in mail['urls'] if url == page or url.startswith((page + '?', page + '/'))), None)
        if link:
            t.secret(link)
        t.check(mail['mail_state'] not in ('failed', 'cancelled'), f'the invitation mail is {mail["mail_state"]}')
        t.check(mail['recipient_sha256'] == teams.address_hash(address),
                'the invitation mail is not addressed to the invited address')
        t.equal(mail['subject'], 'Paperboat team invitation', 'the subject of the invitation mail')
        t.equal(mail['team_id'], team, 'the team of the invitation')
        t.check(mail['text_names_team'], 'the text of the invitation mail does not name the team')
        t.check(link, 'the invitation mail has no link to the console Team page')

    if t.broken('invitation-revoked'):
        owner.data('POST', f'/teams/{team}/invitations/{invitation_id}/cancel',
                   {'operation_id': f'operation_{secrets.token_hex(16)}', 'expected_generation': generation()})

    with t.step('the invitee signs up from the mail, joins and sees the team'):
        with accounts.signup_slot(t, member.runner):
            teams.accept(t, member, team, link=link)
        status, _ = member.api('GET', f'/teams/{team}')
        t.equal(status, 200, 'the member reading the team')

    with t.step('the owner shares the machine with the team'):
        common.pb_json(t, machine, 'team', 'machine', 'share', team, machine.machine_id,
                       '--generation', str(generation()), '--json', timeout=120)
        common.pb_json(t, machine, 'team', 'machine', 'grant', team, machine.machine_id, '--all-members',
                       '--capability', 'terminal', '--active', '--generation', str(generation()), '--json',
                       timeout=120)

    with t.step('the invitee opens a terminal on the shared machine'):
        member.browser(t, name='member-terminal').run(
            'g23_terminal', args={'slug': team, 'machineId': machine.machine_id, 'machineName': machine.name,
                                  'windows': machine.is_windows, 'tag': t.tag}, timeout=420)
