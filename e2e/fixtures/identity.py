"""G-39's SSO sign-in and Require SSO on Linux. tools/device-smoke/sso_windows.py drives a Windows device and a controller
browser, so it cannot run here; this is its sequence (F19-03, F19-04) on one Linux device with the cell's own browser
runner approving each `pb login`. Same steps, same expectations: the exit code of `pb login` as the SSO user, `pb team get`
as that user, then a real non-SSO member refused with team_sso_required while Require SSO is on, working when exempt and
once it is off again. The owner's side is an isolated profile signed in with a 1-day API token of the smoke team's owner."""
import json
import re
import shlex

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


def refused(result):
    return result.code == 1 and REFUSED in f'{result.stdout}{result.stderr}'


def team_get(t, device, team):
    return device.pb('team', 'get', team, '--json', timeout=90)


def sso_login(t, device, sso_user, team):
    """F19-03: the SSO user signs in; the exit code is read from the process itself."""
    done = login_as(t, device, sso_user)
    t.equal(done.code, 0, 'pb login as the SSO user: exit code')
    status = common.pb_json(t, device, 'auth', 'status', '--json')
    t.check(status.get('signed_in') is True, f'auth status after the SSO login: {status}')
    got = team_get(t, device, team)
    t.equal(got.code, 0, f'pb team get as the SSO user (exit; {got.stderr[-200:]})')


def require_sso(t, device, member, owner_token, team, skip_enforce=False):
    """F19-04: Require SSO on the shared team turns a non-SSO member away, an exemption lets them in, and the team is
    left as it was (Require SSO off, nobody exempt)."""
    done = login_as(t, device, member)
    t.equal(done.code, 0, 'pb login as the non-SSO member: exit code')
    member_id = common.pb_json(t, device, 'auth', 'status', '--json')['account']['id']
    owner = Profile(t, device, 'sso-owner')
    owner.create()
    signed = owner.run('login', '--api-token', '-', input=owner_token + '\n')
    t.equal(signed.code, 0, f'the owner profile signs in with its token (exit; {signed.stderr[-200:]})')

    def restore():
        owner.run('team', 'sso', 'exempt', team, member_id, '--remove')
        owner.run('team', 'sso', 'enforce', team, 'off')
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
