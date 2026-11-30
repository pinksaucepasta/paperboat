"""G-14: pb scp, pb sftp and pb rsync move files both ways with identical bytes and honest exit codes."""
import os

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.suites.golden import common, sshsetup

UNICODE = 'λ船.txt'


def files(t):
    """Relative path -> content of the tree every tool carries."""
    return {'data.bin': os.urandom(1 << 20), 'nested/' + UNICODE: f'exact Unicode λ船 {t.tag}\n'.encode() * 64,
            'empty': b''}


def make_tree(device, root, content):
    for folder in (root, device.path(root, 'nested')):
        if device.is_windows:
            device.sh(f'New-Item -ItemType Directory -Force -Path {common.quoted(device, folder)} | Out-Null').ok()
        else:
            device.sh(f'mkdir -p {common.quoted(device, folder)}').ok()
    for name, data in content.items():
        device.write(device.path(root, *name.split('/')), data)
    return {name: device.sha256(device.path(root, *name.split('/'))) for name in content}


def same_tree(t, device, root, want, what):
    for name, digest in want.items():
        path = device.path(root, *name.split('/'))
        t.check(device.exists(path), f'{what}: {name} is missing')
        t.equal(device.sha256(path), digest, f'{what}: sha256 of {name}')


def tool(t, client, *args, expect=0):
    result = client.pb(*args, timeout=240)
    if expect is not None:
        t.equal(result.code, expect, f'pb {args[0]} exit code ({(result.stderr or result.stdout)[-700:]})')
    return result


@golden('G-14', title='pb scp up and down, pb sftp list and get, pb rsync a directory: bytes and exit codes',
        platforms=P.HOSTS,
        asserts=['pb scp -r uploads and downloads a tree with identical sha256 (binary, Unicode name, empty file)',
                 'pb sftp lists the uploaded files and gets one with identical sha256',
                 'pb rsync copies a directory both ways with identical sha256 (rsync is not part of Windows)',
                 'a transfer of a missing file exits non-zero for every tool'],
        timeout=1200, needs=['account', 'devices:2'],
        breaks={'remote-changed': 'the uploaded file is changed on the target before it is downloaded'})
def run(t):
    account = t.account()
    directions = common.pairs(t, account)
    for client, target in directions:
        sshsetup.ensure_sshd(t, target)
        sshsetup.ensure_client_tools(t, client)

    for client, target in directions:
        label = f'{client.platform} -> {target.platform}'
        remote = t.unique('files')
        content = files(t)
        with t.setup(f'a tree on the client and a directory on the target ({label})'):
            local = client.path(client.workdir, remote)
            want = make_tree(client, local, content)

        def ready():
            result = client.pb('ssh', target.name, '--', f'mkdir {remote}', timeout=90)
            assert result.code == 0, f'exit {result.code}: {(result.stderr or result.stdout)[-500:]}'
            return True
        with t.step(f'managed ssh answers ({label})'):
            t.wait_until(ready, 180, f'pb ssh {target.name}', interval=5)
        remove = f'rmdir /s /q {remote}' if target.is_windows else f'rm -rf {remote}'
        t.cleanup(lambda client=client, target=target, remove=remove:
                  client.pb('ssh', target.name, '--', remove, timeout=60).ok(), f'remote directory {remote}')
        name = target.name

        with t.step(f'pb scp up and down ({label})'):
            tool(t, client, 'scp', '-r', local, f'{name}:{remote}/scp')
            if t.broken('remote-changed'):
                change = (f'echo x>>{remote}\\scp\\data.bin' if target.is_windows
                          else f'printf x >> {remote}/scp/data.bin')
                client.pb('ssh', target.name, '--', change, timeout=60).ok()
            back = client.path(client.workdir, remote + '-scp-back')
            tool(t, client, 'scp', '-r', f'{name}:{remote}/scp', back)
            same_tree(t, client, back, want, 'scp round trip')
            tool_missing = client.pb('scp', f'{name}:{remote}/no-such-file', client.path(client.workdir, 'x'), timeout=120)
            t.check(tool_missing.code != 0, 'pb scp of a missing file exited 0')

        with t.step(f'pb sftp list and get ({label})'):
            batch = client.path(client.workdir, remote + '.sftp')
            fetched = client.path(client.workdir, remote + '-sftp.bin')
            client.write(batch, (f'ls -1 {remote}/scp\nget {remote}/scp/data.bin '
                                 f'"{fetched.replace(chr(92), "/")}"\n').encode())
            listing = tool(t, client, 'sftp', '-b', batch, name)
            for entry in ('data.bin', 'empty', 'nested'):
                t.check(entry in listing.stdout, f'sftp ls does not show {entry}: {listing.stdout[-600:]}')
            t.equal(client.sha256(fetched), want['data.bin'], 'sftp get sha256')
            client.write(batch, f'get {remote}/no-such-file\n'.encode())
            t.check(client.pb('sftp', '-b', batch, name, timeout=120).code != 0,
                    'pb sftp of a missing file exited 0')

        if client.is_windows or target.is_windows:
            t.note(f'rsync {label}', 'not run: Windows has no rsync')
            continue
        with t.step(f'pb rsync a directory both ways ({label})'):
            tool(t, client, 'rsync', '-a', local + '/', f'{name}:{remote}/rsync/')
            back = client.path(client.workdir, remote + '-rsync-back')
            tool(t, client, 'rsync', '-a', f'{name}:{remote}/rsync/', back + '/')
            same_tree(t, client, back, want, 'rsync round trip')
            t.check(client.pb('rsync', '-a', f'{name}:{remote}/no-such-file', back + '/', timeout=120).code != 0,
                    'pb rsync of a missing file exited 0')
