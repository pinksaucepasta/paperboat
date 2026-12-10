"""G-39's SSO sign-in and Require SSO on Linux. tools/device-smoke/sso_windows.py drives a Windows device and a controller
browser, so it cannot run here; this is its sequence (F19-03, F19-04) on one Linux device with the cell's own browser
runner approving each `pb login`. Same steps, same expectations: the exit code of `pb login` as the SSO user, `pb team get`
as that user, then a real non-SSO member refused with team_sso_required while Require SSO is on, working when exempt and
once it is off again. The owner's side is an isolated profile signed in with a 1-day API token of the smoke team's owner."""
import json
import re
import shlex
import time
import urllib.error
import urllib.request

from e2e.core import config
from e2e.suites.golden import common

APPROVAL = r'"approval_url"\s*:\s*("(?:[^"\\]|\\.)*")'
CONFIRM = re.compile(r'--confirm (\S+)')
REFUSED = 'team_sso_required'
LOGIN_BOUND = 600


def login_as(t, device, account):
    """`pb login --no-browser --json` on the device, approved in `account`'s console session. The device's CLI session is
    replaced. -> the process's result (the exit code is the sign-in's)."""
    # a computer already signed in only says so; --change-account asks for the approval again
    process = device.spawn_pb('login', '--change-account', '--no-browser', '--json')
    match = process.expect(APPROVAL, 90)
    account.approve_cli_login(t.secret(json.loads(match[1])))
    return process.wait(LOGIN_BOUND)


class Profile:
    """An isolated pb profile next to the device's own: its own config, credentials and XDG directories."""

    def __init__(self, t, device, name):
        self.t, self.device = t, device
        self.root = f'{device.workdir}/{name}'
        self.pb = '/usr/local/bin/pb'
        self.environment = ' '.join(f'{key}={shlex.quote(f"{self.root}/{child}")}' for key, child in (
            ('HOME', 'home'), ('XDG_CONFIG_HOME', 'config'), ('XDG_DATA_HOME', 'data'), ('XDG_STATE_HOME', 'state'),
            ('XDG_CACHE_HOME', 'cache')))
        self.config = f'{self.root}/config.json'

    def create(self):
        server = common.pb_json(self.t, self.device, 'config', 'show', '--json', timeout=60)['server_url']
        self.device.sh('umask 077; mkdir -p ' + ' '.join(shlex.quote(f'{self.root}/{child}') for child in (
            'home', 'config', 'data', 'state', 'cache', 'credentials')), timeout=60).ok()
        value = {'server_url': server, 'auth': {'allow_file_fallback': True,
                                                'profile_dir': f'{self.root}/credentials'}}
        self.device.write(self.config, json.dumps(value).encode())
        self.t.cleanup(lambda: self.device.sh(f'rm -rf {shlex.quote(self.root)}', timeout=60), f'profile {self.root}')

    def run(self, *args, input=None, timeout=120):
        words = ' '.join(shlex.quote(str(word)) for word in args)
        return self.device.sh(f'env {self.environment} {shlex.quote(self.pb)} --config {shlex.quote(self.config)} '
                              f'{words}', timeout=timeout, input=input)

    def json(self, *args, timeout=120):
        done = self.run(*args, '--json', timeout=timeout)
        try:
            value = json.loads(done.stdout)
        except ValueError:
            return {}
        return value.get('data', value) if isinstance(value, dict) else value

    def wrapper(self):
        """A pb stand-in in the profile: an executable that runs pb in this profile, for a script that takes --pb."""
        path = f'{self.root}/pb'
        self.device.write(path, (f'#!/bin/sh\nexec env {self.environment} {shlex.quote(self.pb)} '
                                 f'--config {shlex.quote(self.config)} "$@"\n').encode())
        self.device.sh(f'chmod 700 {shlex.quote(path)}', timeout=60).ok()
        return path


def admin_profile(t, device, token, name='sso-admin'):
    """A profile on `device` signed in with a 1-day API token of the SSO team's owner (the operator)."""
    admin = Profile(t, device, name)
    admin.create()
    signed = admin.run('login', '--api-token', '-', input=token + '\n')
    t.check(signed.code == 0, f'the owner profile signs in with its token (exit {signed.code}; {signed.stderr[-200:]})')
    return admin


def join_team(t, admin, team, member, member_device, cleanup=True):
    """The cell's `member` account joins the fixture team: invited by the owner (`admin`), accepted with `pb team accept`
    on its own machine. -> leave(), which takes it out again (or cancels the invitation); registered as a cleanup unless
    `cleanup` is False (the caller runs it, e.g. under the team's lock)."""
    generation = admin.json('team', 'get', team, timeout=90).get('generation')
    invite = admin.json('team', 'invite', team, member.email, '--generation', str(generation), timeout=90)
    invitation = invite.get('invitation_id') if isinstance(invite, dict) else None
    t.check(invitation, f'pb team invite {team} gave no invitation id: {invite}')

    def leave():
        state = admin.json('team', 'get', team, timeout=90)
        if any(m.get('account_id') == member.account_id and m.get('active') for m in state.get('members', [])):
            admin.run('team', 'remove', team, member.account_id, '--generation', str(state.get('generation')), '--json',
                      timeout=90)
        else:
            admin.run('team', 'cancel-invite', team, invitation, '--generation', str(state.get('generation')), timeout=90)
    if cleanup:
        t.cleanup(leave, f'{member.role} leaves {team}')
    accepted = member_device.pb('team', 'accept', invitation, timeout=90)
    t.check(accepted.code == 0, f'pb team accept on {member_device.label}: exit {accepted.code} {accepted.stderr[-200:]}')
    return leave


def refused(result):
    return result.code == 1 and REFUSED in f'{result.stdout}{result.stderr}'


def team_get(t, device, team):
    return device.pb('team', 'get', team, '--json', timeout=90)


def sso_login(t, device, sso_user, team, jit_wait=90):
    """F19-03: the SSO user signs in; the exit code is read from the process itself. With JIT on, the sign-in queues the
    user's membership, so the team read is retried for `jit_wait` seconds."""
    done = login_as(t, device, sso_user)
    t.equal(done.code, 0, 'pb login as the SSO user: exit code')
    status = common.pb_json(t, device, 'auth', 'status', '--json')
    t.check(status.get('signed_in') is True, f'auth status after the SSO login: {status}')
    deadline = time.monotonic() + jit_wait
    got = team_get(t, device, team)
    while got.code != 0 and time.monotonic() < deadline:
        time.sleep(5)
        got = team_get(t, device, team)
    t.equal(got.code, 0, f'pb team get as the SSO user (exit; {got.stderr[-200:]})')


def require_sso(t, device, member, owner_token, team, skip_enforce=False, owner=None, restore_cleanup=True):
    """F19-04: Require SSO on the shared team turns a non-SSO member away, an exemption lets them in, and the team is
    left as it was (Require SSO off, nobody exempt). `owner`: a profile signed in as the team's owner already (else one
    is made from owner_token)."""
    done = login_as(t, device, member)
    t.equal(done.code, 0, 'pb login as the non-SSO member: exit code')
    member_id = common.pb_json(t, device, 'auth', 'status', '--json')['account']['id']
    if owner is None:
        owner = Profile(t, device, 'sso-owner')
        owner.create()
        signed = owner.run('login', '--api-token', '-', input=owner_token + '\n')
        t.equal(signed.code, 0, f'the owner profile signs in with its token (exit; {signed.stderr[-200:]})')

    def restore():
        owner.run('team', 'sso', 'exempt', team, member_id, '--remove')
        owner.run('team', 'sso', 'enforce', team, 'off')
    if restore_cleanup:  # else the caller restores the team (under its lock)
        t.cleanup(restore, f'Require SSO off and {member_id} not exempt on {team}')
    t.equal(team_get(t, device, team).code, 0, 'the member reads the team before Require SSO')
    if not skip_enforce:  # sabotage: Require SSO is never turned on, so the refusal below must fail the step
        review = owner.run('team', 'sso', 'enforce', team, 'on')
        code = CONFIRM.search(f'{review.stdout}{review.stderr}')
        t.equal(review.code, 2, 'Require SSO on shows the review and changes nothing (exit)')
        t.check(code, 'the Require SSO review printed no confirmation code')
        t.equal(owner.run('team', 'sso', 'enforce', team, 'on', '--confirm', code[1]).code, 0, 'Require SSO on --confirm')
    got = team_get(t, device, team)
    t.check(refused(got), f'the member is not refused while Require SSO is on: exit {got.code} {got.stderr[-200:]}')
    t.equal(owner.run('team', 'sso', 'exempt', team, member_id).code, 0, 'the owner exempts the member')
    t.equal(team_get(t, device, team).code, 0, 'an exempt member reads the team')
    t.equal(owner.run('team', 'sso', 'exempt', team, member_id, '--remove').code, 0, 'the owner removes the exemption')
    again = team_get(t, device, team)
    t.check(refused(again), f'the member is not refused again once the exemption is gone: exit {again.code}')
    t.equal(owner.run('team', 'sso', 'enforce', team, 'off').code, 0, 'Require SSO off')
    t.equal(team_get(t, device, team).code, 0, 'the member reads the team once Require SSO is off')


def put_directory(token, team, group_roles, opener=urllib.request.urlopen):
    """PUT the team's directory settings (the CLI refuses `owner` before the server sees it). -> the HTTP status."""
    request = urllib.request.Request(f'{config.api_url()}/v1/teams/{team}/identity/directory', method='PUT',
                                     data=json.dumps({'group_roles': group_roles}).encode(),
                                     headers={'Authorization': f'Bearer {token}', 'Content-Type': 'application/json',
                                              'User-Agent': 'paperboat-e2e'})
    try:
        with opener(request, timeout=60) as response:
            return response.status
    except urllib.error.HTTPError as problem:
        return problem.code


def directory_group_audit(t, admin, token, team, put=put_directory):
    """F19-14 audit of the group-role map, on the SSO team under its lock: one PUT that changes a group's role writes
    exactly one team.directory_group_role event {group_id, role}, the same PUT again writes none, and `owner` is HTTP 400.
    The group is put back as found."""
    groups = (admin.json('team', 'scim', 'status', team, timeout=90).get('directory') or {}).get('groups') or []
    t.check(groups, f'the directory of {team} has no group to map')
    group = sorted(groups, key=lambda g: g['name'])[0]
    original = group.get('role') or ''
    target = 'auditor' if original != 'auditor' else 'member'

    def events():
        page = admin.json('team', 'activity', team, '--action', 'team.directory_group_role', '--limit', '200', timeout=90)
        return {e['id']: e for e in page.get('items') or []}

    def put_and_new(role):
        before = events()
        status = put(token, team, {group['id']: role})
        t.equal(status, 200, f'PUT directory settings {group["name"]} -> {role or "none"} (HTTP status)')
        after = events()
        return [e for key, e in after.items() if key not in before]
    try:
        made = put_and_new(target)
        t.equal(len(made), 1, f'one team.directory_group_role event for a changed mapping, got {len(made)}')
        details = made[0].get('details') or {}
        t.check(details.get('group_id') == group['id'] and details.get('role') == target,
                f'the event names the group and role: {details}')
        again = put_and_new(target)
        t.equal(len(again), 0, f'an unchanged mapping wrote {len(again)} team.directory_group_role events')
        t.equal(put(token, team, {group['id']: 'owner'}), 400, 'mapping a group to owner (HTTP status)')
    finally:
        put(token, team, {group['id']: original})
