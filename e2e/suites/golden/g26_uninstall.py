"""G-26: pb uninstall leaves nothing running or installed, the account drops the machine, and a reinstall works."""
import time

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import build, devices, uninstall, uninstall_inbox
from e2e.suites.golden import common, lifecycle


def residue(device):
    """What of pb is still on the machine (the container driver's host-side check is not this)."""
    return device.installed_leftovers() if device.os == 'container' else device.leftovers()


@golden('G-26', title='pb uninstall removes service, binary, state and processes; reinstall works', platforms=P.HOSTS,
        asserts=['pb uninstall exits 0 and its receipt says uninstalled with the inbox preserved and the server record handled',
                 'afterwards: no pb binary, no Paperboat state directory, no service or unit, no pb process',
                 'the file the row put in the Inbox is kept byte for byte, and pb uninstall says where it kept the Inbox',
                 f'the account shows the machine Offline or removed within {lifecycle.CLEAN_OFFLINE_BOUND} s of pb uninstall returning',
                 'installing and pairing again works: the machine is Online and exec works from another machine'],
        timeout=1800, needs=['account', 'devices:2'],
        breaks={'binary-left': 'the installed pb binary is still there after the uninstall'})
def run(t):
    account = t.account()
    peer = t.machine(account, 'peer', platform=P.LINUX)
    with t.setup('pb login on the peer'):
        common.sign_in(t, peer, account)
    device = t.machine(account, 'machine')
    name = device.name
    with t.setup('a file of the user in the inbox'):
        inbox = inbox_directory(t, device)
        t.check(inbox, 'pb inbox path names no directory')
        sentinel = device.path(inbox, f'g26-keep-{t.tag}.txt')
        mkdir = (f"New-Item -ItemType Directory -Force -Path '{inbox}' | Out-Null" if device.is_windows
                 else f'mkdir -p "{inbox}"')
        device.sh(mkdir).ok()
        device.write(sentinel, f'kept {t.tag}\n'.encode())
        digest = device.sha256(sentinel)
        t.cleanup(lambda: device.sh((f"Remove-Item -Force -ErrorAction SilentlyContinue '{sentinel}'" if device.is_windows
                                     else f'rm -f "{sentinel}"')), 'remove the inbox sentinel')
        keep_binary = None
        if 'binary-left' == t._broken:
            keep_binary = installed_path(device)
            device.sh(f'cp "{keep_binary}" "$HOME/.pb-e2e-binary-copy"' if not device.is_windows else
                      f"Copy-Item '{keep_binary}' \"$env:USERPROFILE\\pb-e2e-copy.exe\"").ok()

    with t.step('pb uninstall'):
        inbox_before = uninstall_inbox.read(device)
        t.check(any(name.endswith(f'/g26-keep-{t.tag}.txt') for name in uninstall_inbox.user_files(inbox_before)),
                f'the file put in {inbox} is not under ~/Paperboat/Inbox, where the harness reads')
        result = device.uninstall()
        stopped_at = time.monotonic()
        t.equal(result.code, 0, f'pb uninstall exit ({result.output[-1500:]})')
        receipt = common.payload(common.document(result.stdout))
        if receipt.get('state') != 'pending':  # Windows finishes in a helper; the driver waited for it
            t.equal(receipt.get('uninstalled'), True, f'receipt uninstalled ({receipt})')
        t.equal(receipt.get('inbox_preserved'), True, 'receipt inbox_preserved')
        t.check(receipt.get('server_record_removed') is not False,
                f'the receipt says the server record was not removed: {receipt.get("server_record_notice")}')

    with t.step('the account no longer shows it Online', independent=True):
        def gone():
            item = devices.find_machine(account, name)
            assert item is None or item.get('online') is False, f'{name} online={item.get("online")}'
            return True
        lifecycle.clean_offline(t, stopped_at, {'account': gone})

    if t.broken('binary-left'):
        if device.is_windows:
            device.sh(f"New-Item -ItemType Directory -Force -Path (Split-Path '{keep_binary}') | Out-Null; "
                      f"Copy-Item \"$env:USERPROFILE\\pb-e2e-copy.exe\" '{keep_binary}'").ok()
        else:
            root = '' if device.os == 'container' else 'sudo -n '  # the system pb is root's; a stock box is root already
            device.sh(f'{root}mv "$HOME/.pb-e2e-binary-copy" "{keep_binary}"').ok()

    with t.step('nothing of pb is left'):
        def clean():
            left = residue(device)
            assert not left, f'left behind: {left}'
            return True
        t.wait_until(clean, 60, f'no pb binary, state, service or process on {device.label}', interval=5)

    with t.step('the Inbox that holds a file is kept unchanged and uninstall says where', independent=True):
        inbox_after = uninstall_inbox.read(device)
        kept = uninstall_inbox.said_kept([result.output, device.uninstall_status or ''])
        uninstall.keep(t, 'inbox-g26.log', uninstall_inbox.report(inbox_before, inbox_after, kept))
        wrong = uninstall_inbox.judge(inbox_before, inbox_after, kept)
        t.check(not wrong, '; '.join(wrong))
        t.check(device.exists(sentinel) and device.sha256(sentinel) == digest, 'the inbox file is gone or changed')

    with t.step('reinstall and pair again'):
        again = t.unique('g26re')
        done = device.install_build(build.manifest())
        t.equal(done.code, 0, f'reinstall exit ({done.output[-1500:]})')
        paired = device.pair(again, t.secret(account.enrollment_token()))
        t.equal(paired.code, 0, f'pair after reinstall ({paired.output[-1500:]})')
        lifecycle.wait_online(t, account, again)
        lifecycle.hostd_up(t, device)
        if device.os != 'container':
            lifecycle.clean_doctor(t, device, 'pb doctor after the reinstall', timeout=180)

        def reachable():
            reply = peer.pb('exec', again, '--timeout', '30s', '--', *device.echo('reinstalled'), timeout=60)
            assert reply.code == 0 and 'reinstalled' in reply.stdout, reply.output[-600:]
            return True
        t.wait_until(reachable, 90, 'exec to the reinstalled machine', interval=5)


def installed_path(device):
    if device.is_windows:
        return device.exe()
    if device.os == 'container':
        return device.installed_binary()
    return device.pb_path


def inbox_directory(t, device):
    """Where this machine's inbox is, as pb itself says."""
    return common.pb_json(t, device, 'inbox', 'path', '--json', timeout=90).get('path', '')
