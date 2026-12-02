"""G-37: terminal sessions (replay, rename, close, delete, sharing) and managed SSH (doctor, -L/-A forwarding, refusals,
revocation, another OS user), by running the device-smoke checks unchanged against this cell's own account and hosts.

Nothing of the smoke logic is rewritten: e2e/fixtures/smoke_wrap.py runs each script and the row maps its result to one
step. Python checks run on the signed-in client machine; the ssh_*.sh checks run from the controller against the client's
Linux host, which starts two throwaway containers (the target with OpenSSH and a second OS user `bob`, the client) on it."""
from pathlib import Path

from e2e.core import platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.fixtures import build, smoke_wrap as wrap, teams
from e2e.suites.golden import common, g13_ssh, sshsetup

FORWARDING = ('port-forward-plain', 'agent-forward-plain', 'no-x11-plain', 'no-x11-pb')
OTHER_USER = ('setup-user-pb', 'setup-user-plain', 'bob-key-plain', 'bob-agent-pb', 'bob-agent-plain',
              'bob-password-plain', 'bob-password-pb', 'bob-wrong-password-is-sshd')
MISSING_BUILD = Path('/nonexistent/pb-linux-build')


def local_binary(t, client):
    """The build under test for the client's CPU, as a file on the controller (the shell checks copy it to the host)."""
    if t.broken('build-missing'):
        return MISSING_BUILD
    uname = client.sh('uname -sm', timeout=30).ok().stdout.strip()
    name = client.BINARIES.get(uname)
    if not name:
        raise V.SetupError(f'no build for {uname}')
    return Path(build.manifest()).parent / name


def python_check(t, client, tree, script, args, check, env=None):
    # a target taken offline makes these hang: fail a step long before the row's own timeout
    found, result = wrap.run_python(client, tree, script, args, env=env, timeout=300 if t.broken('target-offline') else 900)
    wrap.judge(t, found, result.output)
    t.equal(found['check'], check, f'{script} receipt check id')


def shell_check(t, client, script, check, expected=(), extra=()):
    try:
        found, output = wrap.run_shell(script, client.host.alias, local_binary(t, client), extra=extra)
    except wrap.subprocess.TimeoutExpired as late:
        raise V.CheckFailed(f'{script} did not finish in {late.timeout:.0f} s; its containers are removed in cleanup') from late
    wrap.judge(t, found, output, expected)
    t.equal(found['check'], check, f'{script} receipt check id')


@golden('G-37', title='Sessions and managed SSH: replay, rename, close, share; doctor, forwarding, refusals, revoke, other user',
        platforms=(P.LINUX,),
        asserts=['a terminal session keeps its shell: renamed, closed and deleted by its exact id, and a reattach replays '
                 'the output (session_lifecycle.py manage, replay)',
                 'the owner of a paid team (owner only) shares the live session into it with an all-members grant, as '
                 'viewer and as interactive, sees the participants and the shared catalog, and unsharing leaves no '
                 'active grant while the terminal survives; no member joins (session_sharing_lifecycle.py)',
                 '`pb ssh doctor` reports a ready setup and names the missing OpenSSH client with the fix '
                 '(ssh_doctor_lifecycle.py)',
                 'ssh -L reaches the target, the agent is forwarded, and no X11 display is set, plain and through pb '
                 '(ssh_forwarding.sh)',
                 'a stopped sshd, a paused machine and a stopped Paperboat service are each refused with pb\'s own '
                 'explanation (ssh_refusals.sh)',
                 'revoking a client ends its open pb ssh and plain ssh sessions within 15 s and says so '
                 '(ssh_live_revoke.sh cli)',
                 'another OS user on the target gets in with their own key, agent and password through pb ssh and plain '
                 'ssh, and a wrong password is sshd\'s own refusal (ssh_other_user.sh)'],
        timeout=3500, needs=['account', 'devices:2', 'browser'],
        breaks={'target-offline': 'the target machine is taken offline before the first connection',
                'build-missing': 'the shell checks are given a build file that does not exist'})
def run(t):
    account = t.account()
    (client, target), = common.pairs(t, account)
    sshsetup.ensure_sshd(t, target)
    with t.setup('the container image the ssh checks start machines from, on the client host'):
        wrap.ensure_image(t, client.host)
    if t.broken('target-offline'):
        target.go_offline()
    tree = []

    def staged():
        if not tree:
            with t.setup('the smoke tree on the client'):
                tree.append(wrap.stage(t, client))
        return tree[0]

    with t.step('pb ssh first connect'):
        g13_ssh.first_connect(t, client, target)
    with t.step('session rename, close and delete keep the shell and its exact id', independent=True):
        python_check(t, client, staged(), 'session_lifecycle.py', [target.name, '--check', 'manage'], 'session-manage')
    with t.step('a reattach replays the output of the same shell', independent=True):
        python_check(t, client, staged(), 'session_lifecycle.py', [target.name, '--check', 'replay'], 'session-replay')
    with t.step('pb ssh doctor: ready setup, missing OpenSSH named with the fix', independent=True):
        python_check(t, client, staged(), 'ssh_doctor_lifecycle.py', [target.name], 'ssh-doctor')
    with t.step('the owner shares a live session with a team, then unshares', independent=True):
        team = teams.slug(t)
        order = common.pb_json(t, client, 'team', 'create', team, '--seats', '2', '--interval', 'month',
                               '--accept-terms', '--no-wait', '--json', timeout=150)
        t.check(str(order.get('checkout_url', '')).startswith('https://checkout.stripe.com/'),
                f'pb team create gave no Stripe Checkout: {sorted(order)}')
        team_id = teams.create(t, account, name=team, seats=2, checkout_url=order['checkout_url'], strict=True)
        python_check(t, client, staged(), 'session_sharing_lifecycle.py', [client.name, '--team', team_id],
                     'session-sharing-owner')
    with t.step('ssh -L and agent forwarding work, no X11 is set (plain and pb)', independent=True):
        shell_check(t, client, 'ssh_forwarding.sh', 'ssh-forwarding', FORWARDING)
    with t.step('a stopped sshd, a paused machine and a stopped service are refused in pb\'s words', independent=True):
        shell_check(t, client, 'ssh_refusals.sh', 'ssh-refusals')
    with t.step('another OS user gets in with their own key, agent and password', independent=True):
        shell_check(t, client, 'ssh_other_user.sh', 'ssh-other-user', OTHER_USER)
    with t.step('revoking a client ends its open ssh sessions and says so', independent=True):
        shell_check(t, client, 'ssh_live_revoke.sh', 'ssh-live-revoke', extra=('cli',))
