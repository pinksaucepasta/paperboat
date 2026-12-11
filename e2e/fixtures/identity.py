"""G-39's SSO sign-in and Require SSO on Linux. tools/device-smoke/sso_windows.py drives a Windows device and a controller
browser, so it cannot run here; this is its sequence (F19-03, F19-04) on one Linux device with the cell's own browser
runner approving each `pb login`. Same steps, same expectations: the exit code of `pb login` as the SSO user, `pb team get`
as that user, then a real non-SSO member refused with team_sso_required while Require SSO is on, working when exempt and
once it is off again. The owner's side is an isolated profile signed in with a 1-day API token of the smoke team's owner."""
import json
import os
import re
import shlex
import subprocess
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path

from e2e.core import config, verdict as V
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


# The server polls WorkOS events every 5s (WorkOSEventPoll, server/internal/config/business.go; teamidentity
# Interval), but a SCIM change waits for WorkOS to emit the event and one batched reconcile on top of that poll:
# live F19-06 completions took 7-52s (CHECKLIST), so the bound is 90s, the same as the JIT wait in sso_login.
DIRECTORY_SYNC_BOUND = 90
SCIM_DIR = Path('~/test-scim')  # DIR/endpoint + DIR/token of scim_idp.py; read there, never here


def _scim(t, domain, *args, runner=None):
    """One scim_idp.py command on the controller -> (exit, output). `runner` (tests) replaces the subprocess."""
    if runner is not None:
        return runner(*args)
    directory = Path(os.environ.get('PB_SCIM_DIR') or SCIM_DIR).expanduser()
    missing = [str(directory / name) for name in ('endpoint', 'token') if not (directory / name).is_file()]
    if missing:
        raise V.SetupError(f'the SCIM directory fixture is not readable: {", ".join(missing)}')
    done = subprocess.run([sys.executable, str(config.DEVICE_SMOKE / 'scim_idp.py'), '--dir', str(directory),
                           '--domain', domain, *args], capture_output=True, text=True, timeout=120,
                          stdin=subprocess.DEVNULL)
    out = t.redact(f'{done.stdout}\n{done.stderr}')
    t.log(f'scim_idp {" ".join(args)} exit={done.returncode}: {out.strip()[-300:]}')
    return done.returncode, out


def _scim_ok(t, domain, *args, runner=None):
    code, out = _scim(t, domain, *args, runner=runner)
    words = out.split()
    t.check(code == 0 and words and words[-1] in ('200', '201', '204'),
            f'scim_idp {" ".join(args)}: exit {code}: {out.strip()[-300:]}')


def directory_provisioning(t, admin, team, clear_map=False, scim=None, bound=DIRECTORY_SYNC_BOUND):
    """F19-05/06 on the SSO team under its lock, with a throwaway directory user that has no Paperboat account:
    eng -> member and finance -> billing (`pb team scim map`, as found restored after), the user joins finance and
    is held as an invitation with role billing (one team.directory_invited event); leaving finance drops the
    mapped role (member by default, or no invitation when only mapped groups provision), rejoining restores it;
    suspending the directory user cancels the held invitation within the sync bound, owner still a member.
    `clear_map` is the sabotage: finance is left unmapped, so the user must not get billing and the first wait fails."""
    username = t.unique('g39scim')
    email = None

    def delete_user():
        try:
            _scim(t, domain, 'delete', username, runner=scim)
        except Exception:  # noqa: BLE001 - cleanup: the finally below already deleted it on the normal path
            pass

    status = admin.json('team', 'scim', 'status', team, timeout=90)
    directory = status.get('directory') or {}
    groups = {g['name']: g for g in directory.get('groups') or []}
    t.check('eng' in groups and 'finance' in groups,
            f'the directory of {team} has no eng/finance group: {sorted(groups)}')
    original = {name: groups[name].get('role') or '' for name in ('eng', 'finance')}
    mapped_only = bool(directory.get('mapped_only'))
    domains = (admin.json('team', 'sso', 'status', team, timeout=90).get('sso') or {}).get('domains') or []
    domain = next((d['domain'] for d in domains if d.get('state') == 'verified' and d.get('domain')), None) \
        or next((d['domain'] for d in domains if d.get('domain')), None)
    t.check(domain, f'the SSO team {team} has no verified domain for the directory user')
    email = f'{username}@{domain}'
    t.cleanup(delete_user, f'delete the throwaway directory user {username}')

    def set_map(group, role):
        admin.json('team', 'scim', 'map', team, group, role or 'none', timeout=90)
        now = {g['name']: g.get('role') or '' for g in
               (admin.json('team', 'scim', 'status', team, timeout=90).get('directory') or {}).get('groups') or []}
        t.equal(now.get(group), role, f'the {group} group role in pb team scim status')

    def held():
        got = admin.json('team', 'invitations', team, '--all', timeout=90)
        items = got.get('items') if isinstance(got, dict) else got
        return next((i for i in items or [] if (i.get('email') or '').lower() == email.lower()), None)

    def held_role():
        item = held()
        return item.get('role') if item else None

    def invited_events():
        page = admin.json('team', 'activity', team, '--action', 'team.directory_invited', '--limit', '200', timeout=90)
        return {e['id']: e for e in page.get('items') or []}

    try:
        set_map('eng', 'member')
        set_map('finance', '' if clear_map else 'billing')
        before = invited_events()
        _scim_ok(t, domain, 'user-add', username, 'finance', runner=scim)
        t.wait_until(lambda: held_role() == 'billing', bound,
                     f'a finance directory user held as an invitation with role billing on {team}')
        made = [e for key, e in invited_events().items() if key not in before]
        t.equal(len(made), 1, f'one team.directory_invited event for the directory user, got {len(made)}')
        t.equal((made[0].get('details') or {}).get('role'), 'billing', 'the team.directory_invited event role')
        _scim_ok(t, domain, 'group-remove', username, 'finance', runner=scim)
        if mapped_only:
            t.wait_until(lambda: held() is None, bound,
                         f'the held invitation of a user who left every mapped group on {team}')
        else:
            t.wait_until(lambda: held_role() == 'member', bound,
                         f'the role of a user who left finance falls back to member on {team}')
        _scim_ok(t, domain, 'user-add', username, 'finance', runner=scim)
        t.wait_until(lambda: held_role() == 'billing', bound,
                     f'a user back in finance held with role billing again on {team}')
        _scim_ok(t, domain, 'suspend', username, runner=scim)
        t.wait_until(lambda: held() is None, bound,
                     f'the held invitation of a suspended directory user on {team} (F19-06)')
        state = admin.json('team', 'get', team, timeout=90)
        owner = state.get('owner_account')
        t.check(any(m.get('account_id') == owner and m.get('active') for m in state.get('members') or []),
                f'the owner is still a member of {team} after directory deprovisioning')
    finally:
        for name in ('eng', 'finance'):
            try:
                admin.json('team', 'scim', 'map', team, name, original[name] or 'none', timeout=90)
            except Exception:  # noqa: BLE001 - the restore must not mask the step's own verdict
                pass
        delete_user()
