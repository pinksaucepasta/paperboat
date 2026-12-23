"""A team for a cell: bought by the owner, joined by the member who was invited.

As a fixture the member accepts on the console's Team page. The invitation mail itself is asserted by G-23 only, in the
invitee's own disposable inbox.

On the live API a team is paid for (POST /v1/teams opens a Checkout, and an invitation needs a bought seat), so
the owner pays with the 4242 card in the Stripe sandbox; a Checkout that is not a test-mode session is refused
before anything is typed.

Cleanup: the member's account is deleted first (it leaves the team); deleting the owner, now the team's only
member, deletes the team and cancels its test subscription. That order is forced here whichever account the
test created first, because an account that owns a team with other members cannot be deleted.
"""
from e2e.core import verdict as V
from e2e.fixtures import accounts


class Team:
    def __init__(self, slug, owner, member):
        self.slug = slug
        self.id = slug
        self.owner, self.member = owner, member

    def __repr__(self):
        return f'Team({self.slug})'

    def state(self):
        """GET /api/v1/teams/{id} as the owner (generation, members, machines)."""
        return self.owner.data('GET', f'/teams/{self.id}')

    def generation(self):
        return self.state()['generation']


def slug(t):
    return t.unique('gpteam')


def create(t, owner, name=None, seats=2, invite=None, checkout_url=None, strict=False):
    """The owner buys the team in their browser (or pays `checkout_url` from `pb team create`), and invites
    `invite` (an address) when given. -> the team id. strict: any 5xx while doing it fails."""
    name = name or slug(t)
    result = owner.browser(t, name='team-owner').run(
        'team_create', args={'slug': name, 'seats': seats, 'checkoutUrl': checkout_url, 'email': invite,
                             'strict': strict}, timeout=480)
    t.note('team', result['team_id'])
    if result.get('server_errors'):
        t.note('team_setup_server_errors', '; '.join(result['server_errors']))
    return result['team_id']


def accept(t, member, team_id, link=None):
    """The member joins and sees the team. With link (the one the invitation mail carries), through it: an account
    that does not exist yet (accounts.pending + account_inbox) signs up from it, and its session and address become
    the account's. Without it, a signed-in member accepts on the console's Team page, where that link points."""
    session = member.browser(t, name='team-member') if member.email else t.browser(name='invitee')
    try:
        result = session.run('team_accept', args={'identity': member.identity_path, 'slug': team_id, 'link': link},
                             timeout=600)
    except V.SetupError as error:
        if accounts.MAIL_LOST in str(error):  # the invitation is bound to this address: no fresh inbox to move to
            t.note(f'mail_lost_{member.role}', 'the invitee\'s sign-up code never reached the inbox')
        raise
    if result.get('code_resent'):
        t.note(f'signup_code_resent_{member.role}', 'the first verification code never arrived; one resend was used')
    if result.get('password_resubmitted'):
        t.note(f'signup_password_resubmitted_{member.role}', 'the hosted password step did not advance; submitted once more')
    if result.get('signed_up'):
        member.learned(result)
        member.adopt_session(session)
    return session


def leave_first(t, member):
    """Delete `member` before any account cleanup that is already registered."""
    t.cleanup(member.delete, f'delete the team member account {member.role} (before its team owner)')


def leaves_before(t, member, owner):
    """Make sure `member` is deleted before `owner`. An account's own deletion usually already does (the member was
    created later). Registering one now would delete the member before the machines claimed since are released, and
    take its machines off the server before cleanup has checked `pb uninstall` on them."""
    if not t.runs_before(member.delete, owner.delete):
        leave_first(t, member)


def create_with_member(t, owner_account, member_account, seats=2):
    """Setup: a paid team owned by owner_account that member_account was invited to and joined. Two seats are then full:
    a row that invites a further address asks for three.
    -> Team with .id and .slug. In a grouped cell the first row to ask buys it and every later row gets the same."""
    return t.once(('team', owner_account.ref, member_account.ref) + (() if seats == 2 else (seats,)),
                  lambda cell: _create_with_member(cell, owner_account, member_account, seats))


def _create_with_member(t, owner_account, member_account, seats=2):
    if owner_account.runner is not member_account.runner:
        raise V.SetupError('both accounts of a team must live on the cell\'s one browser runner')
    with t.setup('a paid team with an invited member'):
        leaves_before(t, member_account, owner_account)
        team_id = create(t, owner_account, seats=seats, invite=member_account.email)
        accept(t, member_account, team_id)
        team = Team(team_id, owner_account, member_account)
        status, _ = member_account.api('GET', f'/teams/{team_id}')
        if status != 200:
            raise V.SetupError(f'the member cannot read team {team_id} after joining: {status}')
    return team
