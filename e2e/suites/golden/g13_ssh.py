"""G-13: pb ssh and plain ssh reach a machine; a new host identity is shown and trusted exactly once."""
import re

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.suites.golden import common, sshsetup

PENDING = re.compile(r'pb ssh trust-host (\S+) --fingerprint ([^\s`"\']+)')
KEY_BOUND = 180  # the restarted host runtime reports the new key; keys reach the target after trust
# the managed fragment's line per machine (cli/internal/managedssh: formatOwnedOpenSSH)
MANAGED_MATCH = re.compile(r'Match host (\S+) user "([^"]*)" exec \S.*')


def managed_login(config, name):
    """(user, host) for machine `name`: the first user of the fragment's `Match host <host> user "<user>[,...]"`
    line whose host is the machine's. None without a readable line."""
    for line in config.splitlines():
        found = MANAGED_MATCH.fullmatch(line.strip())
        if found and (found[1] == name or found[1].split('.')[0] == name):
            user = found[2].split(',')[0]
            return (user, found[1]) if user and user == user.strip() else None
    return None


def remote_ssh(client, target, command, timeout=90):
    return client.pb('ssh', target.name, '--', command, timeout=timeout)


def exact(t, client, target, marker):
    """Exact stdout and exit code through pb ssh. Windows OpenSSH runs the command in cmd.exe."""
    command = f'echo {marker}& exit /b 37' if target.is_windows else f'echo {marker}; exit 37'
    result = remote_ssh(client, target, command)
    t.equal(result.code, 37, f'pb ssh exit code ({(result.stderr or result.stdout)[-600:]})')
    t.equal(result.stdout.replace('\r\n', '\n').strip(), marker, 'pb ssh stdout')


def first_connect(t, client, target):
    """Wait until pb ssh works. A host identity that must be trusted first is shown, and trusted here."""
    def answer():
        result = remote_ssh(client, target, 'exit 0')
        pending = PENDING.search(result.stdout + result.stderr)
        if pending:
            return ('pending', pending[2])
        assert result.code == 0, f'exit {result.code}: {(result.stderr or result.stdout)[-500:]}'
        return ('trusted', '')
    state, fingerprint = t.wait_until(answer, KEY_BOUND, f'pb ssh {target.name} to answer', interval=5)
    t.note(f'first_connect_{target.platform}', state)
    if state == 'pending':
        trust(t, client, target, fingerprint)


def trust(t, client, target, fingerprint):
    wrong = client.pb('ssh', 'trust-host', target.name, '--fingerprint', 'SHA256:' + 'A' * 43, '--json', timeout=90)
    t.check(wrong.code != 0, 'trust-host accepted a fingerprint that is not the pending one')
    right = common.pb_json(t, client, 'ssh', 'trust-host', target.name, '--fingerprint', fingerprint, '--json', timeout=90)
    t.equal(right.get('trusted'), True, 'trust-host trusted')


def rotate_host_key(t, target):
    """The target's SSH host key changes, as after an OS reinstall."""
    if target.platform in P.CONTAINERS:
        script = ('rm -f /etc/ssh/ssh_host_*_key /etc/ssh/ssh_host_*_key.pub && ssh-keygen -A >/dev/null && '
                  'kill "$(cat /run/sshd.pid)" && sleep 1 && "$(command -v sshd || echo /usr/sbin/sshd)"')
        target.sh(script, timeout=90).ok()
    else:
        reload = ('true' if target.platform == P.MACOS else  # Remote Login starts sshd per connection
                  '(sudo -n systemctl reload ssh || sudo -n systemctl reload sshd)')
        target.sh('sudo -n sh -c \'rm -f /etc/ssh/ssh_host_*_key /etc/ssh/ssh_host_*_key.pub && ssh-keygen -A\' '
                  f'>/dev/null && {reload}', timeout=90).ok()
    target.daemon_restart()


@golden('G-13', title='pb ssh shell, plain ssh through the managed target, host identity trusted once', platforms=P.HOSTS,
        asserts=['`pb ssh <m> -- cmd` returns the exact output and exit code 37',
                 '`pb ssh <m>` opens an interactive shell that exits 0',
                 'plain `ssh <user>@<managed host>`, with the user pb\'s managed config names for that host, runs a '
                 'command on the machine without any prompt',
                 'a changed host identity is refused and named with its fingerprint; a wrong fingerprint is refused; '
                 'trusting the right one once is enough for the next connections (not run against a Windows target)'],
        timeout=1200, needs=['account', 'devices:2'],
        breaks={'daemon-stopped': "the target is taken offline before the first command"})
def run(t):
    account = t.account()
    directions = common.pairs(t, account)
    for client, target in directions:
        sshsetup.ensure_sshd(t, target)
        sshsetup.ensure_client_tools(t, client)
    if t.broken('daemon-stopped'):
        directions[0][1].go_offline()

    for client, target in directions:
        label = f'{client.platform} -> {target.platform}'
        with t.step(f'pb ssh first connect ({label})'):
            first_connect(t, client, target)
        with t.step(f'pb ssh output and exit code ({label})'):
            exact(t, client, target, f'PB_SSH_{t.unique("m")}')
        with t.step(f'interactive pb ssh ({label})', independent=True):
            shell = client.spawn_pb('ssh', target.name, pty=True)
            token = t.unique('i').replace('-', '')
            if target.is_windows:
                shell.expect(r'>', 90)
                t.pause(2, 'ConPTY must draw the prompt before it accepts input')
                shell.send(f'echo PB_^INTERACTIVE_{token}\r')
            else:
                t.pause(3, 'the remote shell prompt has no fixed text')
                shell.send(f"printf 'PB_%s_%s\\n' INTERACTIVE {token}\r")
            shell.expect(f'PB_INTERACTIVE_{token}', 90)
            shell.send('exit 0\r')
            t.equal(shell.wait(60).code, 0, 'interactive shell exit code')
        with t.step(f'plain ssh through the managed target ({label})', independent=True):
            plain_ssh(t, client, target)

    for client, target in directions:
        if target.is_windows:
            t.note('host_key_rotation', 'not run against a Windows target')
            continue
        label = f'{client.platform} -> {target.platform}'
        with t.step(f'a changed host identity is shown and must be trusted ({label})'):
            rotate_host_key(t, target)

            def named():
                result = remote_ssh(client, target, 'exit 0')
                pending = PENDING.search(result.stdout + result.stderr)
                assert pending, f'exit {result.code}: {(result.stderr or result.stdout)[-500:]}'
                t.check(result.code != 0, 'pb ssh connected although the host identity is untrusted')
                return pending[2]
            fingerprint = t.wait_until(named, KEY_BOUND, 'pb ssh to refuse and name the new host identity', interval=5)
        with t.step(f'trusted once ({label})'):
            trust(t, client, target, fingerprint)
            t.wait_until(lambda: remote_ssh(client, target, 'exit 0').code == 0, 60,
                         'pb ssh to work after trust-host', interval=3)
            exact(t, client, target, f'PB_SSH_{t.unique("a")}')
            exact(t, client, target, f'PB_SSH_{t.unique("b")}')


def plain_ssh(t, client, target):
    """`ssh <user>@<alias>` (CHECKLIST F5-04, F5-11): pb's managed OpenSSH config on the client names the machine's
    host and the account to sign in as; plain ssh then needs nothing else. Without the user, OpenSSH would send the
    client's own account name, so there is no fallback to a bare host."""
    read = ('Get-Content "$env:USERPROFILE\\.ssh\\paperboat_config"' if client.is_windows
            else 'cat "$HOME/.ssh/paperboat_config"')

    def login():
        result = client.sh(read, timeout=30)
        assert result.code == 0, 'no managed ssh config yet'
        found = managed_login(result.stdout, target.name)
        hosts = [line.split()[1:3] for line in result.stdout.splitlines() if line.startswith(('Host ', 'Match '))]
        assert found, f'the managed ssh config has no readable `Match host ... user "..."` line for {target.name}: {hosts}'
        return found
    user, alias = t.wait_until(login, 90, 'the managed ssh config to name the target and its user', interval=3)
    destination = f'{user}@{alias}'
    marker = f'PB_PLAIN_{t.unique("p")}'
    result = client.sh(f'ssh -o BatchMode=yes -o ConnectTimeout=30 {common.quoted(client, destination)} echo {marker}',
                       timeout=90)
    t.equal(result.code, 0, f'plain ssh {destination} exit code ({result.stderr[-600:]})')
    t.equal(result.stdout.strip(), marker, 'plain ssh output')
