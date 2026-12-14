"""G-13: pb ssh and plain ssh reach a machine; a new host identity is shown and trusted exactly once."""
import base64
from pathlib import Path
import re
import secrets
import subprocess
import tempfile

from e2e.core import platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.fixtures import packed, product_checks
from e2e.suites.golden import common, sshsetup

# pb names itself as invoked: `pb ssh trust-host ...`, or on Windows `'C:\...\pb.exe' ssh trust-host ...`
PENDING = re.compile(r'(?:pb|pb\.exe\') ssh trust-host (\S+) --fingerprint ([^\s`"\']+)')
# the key is published when the host runtime sees the file change, else at its 5 minute fallback (a Mac does not see an
# in-place replacement), then the server names the clone and the daemons refresh
SHARED_BOUND = 480
KEY_BOUND = 180  # the restarted host runtime reports the new key; keys reach the target after trust
# the managed fragment's line per machine (cli/internal/managedssh: formatOwnedOpenSSH); on Linux and macOS a
# `!exec "printenv PAPERBOAT_SSH_CERTIFICATE_READY_..."` guard comes before the exec
MANAGED_MATCH = re.compile(r'Match host (\S+) user "([^"]*)" !?exec \S.*')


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
        packed.forget_host_key(target)
    target.daemon_restart()


def new_host_key():
    """An ed25519 sshd host key made on the controller and thrown away there: (private, public) text."""
    with tempfile.TemporaryDirectory() as folder:
        key = Path(folder, 'key')
        done = subprocess.run(['ssh-keygen', '-q', '-t', 'ed25519', '-N', '', '-C', 'pbe2e', '-f', str(key)],
                              capture_output=True, text=True, timeout=60, check=False, stdin=subprocess.DEVNULL)
        if done.returncode:
            raise V.SetupError(f'ssh-keygen could not make a host key: {done.stderr[-300:]}')
        return key.read_text(), Path(f'{key}.pub').read_text()


def set_host_key(t, device, private, public):
    """The same ed25519 host key as another machine's, in this one's sshd (a cloned image), then its runtime reports it.
    Restoring it (fresh keys, rotate_host_key) is registered first."""
    t.cleanup(lambda: rotate_host_key(t, device), f'fresh sshd host keys on {device.label}')
    sudo = '' if device.platform in P.CONTAINERS else 'sudo -n '
    reload = ('kill -HUP "$(cat /run/sshd.pid)"' if device.platform in P.CONTAINERS else
              'true' if device.platform == P.MACOS else '(sudo -n systemctl reload ssh || sudo -n systemctl reload sshd)')
    tmp = f'/tmp/pbe2e-hostkey-{secrets.token_hex(4)}'
    device.write(tmp, private.encode())
    device.write(tmp + '.pub', public.encode())
    device.sh(f'{sudo}install -m 600 -o root {tmp} /etc/ssh/ssh_host_ed25519_key && '
              f'{sudo}install -m 644 -o root {tmp}.pub /etc/ssh/ssh_host_ed25519_key.pub; '
              f'code=$?; rm -f {tmp} {tmp}.pub; [ $code = 0 ] && {reload}', timeout=90).ok()
    packed.forget_host_key(device)
    device.daemon_restart()


def shared_keys_pair(directions):
    """The first direction whose two machines are both not Windows: what the shared-host-key step runs between."""
    return next(((client, target) for client, target in directions if not client.is_windows and not target.is_windows), None)


def snapshot(device):
    result = device.pb('status', '--json', timeout=90)
    return common.document(result.stdout) if result.code == 0 else {}


@golden('G-13', title='pb ssh shell, plain ssh through the managed target, host identity trusted once', platforms=P.HOSTS,
        asserts=['`pb ssh <m> -- cmd` returns the exact output and exit code 37',
                 '`pb ssh <m>` opens an interactive shell that exits 0',
                 'plain `ssh <user>@<managed host>`, with the user pb\'s managed config names for that host, runs a '
                 'command on the machine without any prompt',
                 'a changed host identity is refused and named with its fingerprint; a wrong fingerprint is refused; '
                 'trusting the right one once is enough for the next connections (not run against a Windows target)',
                 'two machines of the account whose sshd has the same host key are both reachable with pb ssh, and pb status '
                 'shows the plain host_keys_shared warning (shares its SSH host keys, pb ssh works, ssh-keygen -A); not run '
                 'where either machine is Windows'],
        timeout=1200, needs=['account', 'devices:2'],
        breaks={'daemon-stopped': "the target is taken offline before the first command"})
def run(t):
    account = t.account()
    directions = common.pairs(t, account)
    for client, target in directions:
        sshsetup.ensure_sshd(t, target)
        sshsetup.ensure_client_tools(t, client)
    shared = shared_keys_pair(directions)
    if shared:  # both ends are ssh servers and ssh clients in the last step
        sshsetup.ensure_sshd(t, shared[0])
        sshsetup.ensure_client_tools(t, shared[1])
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

    if not shared:
        t.note('shared_host_keys', 'not run: a Windows machine is one end of every direction')
        return
    client, target = shared
    with t.step(f'two machines with the same sshd host key: the warning is plain and pb ssh reaches both ({client.platform} <-> {target.platform})'):
        private, public = new_host_key()
        t.secret(private)
        t.secret(base64.b64encode(private.encode()).decode())
        for device in (target, client):
            set_host_key(t, device, private, public)

        def warned():
            for device in (client, target):
                problems = product_checks.shared_keys_problems(snapshot(device), [client.name, target.name])
                if not problems:
                    return True
            raise AssertionError('; '.join(problems))
        t.wait_until(warned, SHARED_BOUND, 'pb status to show the host_keys_shared warning on a machine', interval=10)
        for one, other in ((client, target), (target, client)):
            first_connect(t, one, other)
            exact(t, one, other, f'PB_SSH_{t.unique("s")}')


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
