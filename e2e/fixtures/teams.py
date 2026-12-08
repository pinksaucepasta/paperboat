"""A team for a cell: bought by the owner, joined by the member who was invited.

As a fixture the member accepts on the console's Team page. The invitation mail itself is asserted by G-23 only:
a test deployment with mail.record_only renders and records the mail and never sends it, so recorded_invitation()
reads that one invitation's outbox row through the read-only rehearsal SQL tool (on the controller). The address
never leaves the database: only its hash comes back.

On the live API a team is paid for (POST /v1/teams opens a Checkout, and an invitation needs a bought seat), so
the owner pays with the 4242 card in the Stripe sandbox; a Checkout that is not a test-mode session is refused
before anything is typed.

Cleanup: the member's account is deleted first (it leaves the team); deleting the owner, now the team's only
member, deletes the team and cancels its test subscription. That order is forced here whichever account the
test created first, because an account that owns a team with other members cannot be deleted.
"""
import hashlib
import json
from pathlib import Path
import re
import subprocess

from e2e.core import verdict as V
from e2e.fixtures import accounts

SQL_TOOL = Path.home() / 'bin' / 'pb-rehearsal-ro'
INVITATION_ID = re.compile(r'invitation_[0-9A-Za-z-]{8,80}')
# keyed by the invitation and its latest mail, so parallel cells can never read each other's
OUTBOX_QUERY = """select jsonb_build_object('mail_state', o.state, 'subject', o.payload->>'subject',
 'recipient_sha256', encode(sha256(convert_to(lower(o.payload->'to'->>0), 'UTF8')), 'hex'), 'team_id', i.team_id,
 'text_names_team', position('invited to join ' || i.team_id || ' on Paperboat' in coalesce(o.payload->>'text', '')) > 0,
 'urls', (select coalesce(jsonb_agg(u), '[]'::jsonb) from (select distinct m[1] u from regexp_matches(
 coalesce(o.payload->>'html', '') || chr(10) || coalesce(o.payload->>'text', ''), 'https?://[^[:space:]<>"]+', 'g') m) s))::text
 from paperboat.transactional_mail_outbox o join paperboat.team_invitations i using (invitation_id)
 where o.invitation_id = '{invitation}' and o.mail_id = i.latest_mail_id"""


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


def parse_outbox(stdout):
    """The one JSON line of OUTBOX_QUERY -> dict, or None while there is no row."""
    lines = [line for line in stdout.splitlines() if line.strip()]
    if not lines:
        return None
    try:
        row = json.loads(lines[0]) if len(lines) == 1 else None
    except ValueError:
        row = None
    if not isinstance(row, dict) or not isinstance(row.get('urls'), list):
        raise V.SetupError('the read-only SQL tool answered something other than one outbox row')
    return row


def recorded_invitation(t, invitation_id, timeout=60):
    """The outbox row of this invitation's latest mail (never printed or logged by this function)."""
    if not INVITATION_ID.fullmatch(invitation_id or ''):
        raise V.CheckFailed('the invitation has no usable invitation_id')
    if not SQL_TOOL.is_file():
        raise V.SetupError(f'{SQL_TOOL} is not on this controller')

    def read():
        try:
            done = subprocess.run([str(SQL_TOOL), 'sql', '-c', OUTBOX_QUERY.format(invitation=invitation_id)],
                                  capture_output=True, text=True, timeout=60, check=False, stdin=subprocess.DEVNULL)
        except subprocess.TimeoutExpired:
            raise V.SetupError('the read-only SQL tool did not answer within 60s') from None
        if done.returncode:
            raise V.SetupError(f'the read-only SQL tool exited {done.returncode}')
        return parse_outbox(done.stdout)

    return t.wait_until(read, timeout, 'the invitation mail is recorded in the outbox', interval=3)


def address_hash(address):
    return hashlib.sha256(address.lower().encode()).hexdigest()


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
