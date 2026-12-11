"""G-26: pb uninstall leaves nothing running or installed, the account drops the machine, and a reinstall works."""
import json
import shlex
import time

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import build, devices, uninstall, uninstall_inbox
from e2e.platforms.macos import GUARD_ANCHOR, GUARD_STATE_DIR, OWN_PAC_URL
from e2e.suites.golden import common, lifecycle

ALIASES_JOURNAL = GUARD_STATE_DIR + '/aliases.json'
PF_TOKEN = GUARD_STATE_DIR + '/pf-enable-token'
# More than the guard's retire batch (64, protection_darwin.go darwinRetireBatch): 80 owned-but-inactive aliases,
# in the machine range the guard journal accepts, clear of the addresses a live lease can hold.
MAC_SEEDS = tuple(f'127.100.240.{last}' for last in range(1, 81))
MAC_SABOTAGE_ALIAS = '127.100.250.250'


def residue(device):
    """What of pb is still on the machine (the container driver's host-side check is not this)."""
    return device.installed_leftovers() if device.os == 'container' else device.leftovers()


@golden('G-26', title='pb uninstall removes service, binary, state and processes; reinstall works', platforms=P.HOSTS,
        asserts=['pb uninstall exits 0 and its receipt says uninstalled with the inbox preserved and the server record handled',
                 'afterwards: no pb binary, no Paperboat state directory, no service or unit, no pb process',
                 'the file the row put in the Inbox is kept byte for byte, and pb uninstall says where it kept the Inbox',
                 f'the account shows the machine Offline or removed within {lifecycle.CLEAN_OFFLINE_BOUND} s of pb uninstall returning',
                 'installing and pairing again works: the machine is Online and exec works from another machine',
                 'on macOS after pb uninstall: the system auto-proxy no longer points at Paperboat, the Paperboat PF anchor holds no rules and PF is disabled when the guard enabled it, no Paperboat root stays in the System keychain, no Paperboat lo0 alias remains, and a second pb uninstall is a clean no-op'],
        timeout=1800, needs=['account', 'devices:2'],
        breaks={'binary-left': 'the installed pb binary is still there after the uninstall',
                'macos-leftovers-left': 'a Paperboat lo0 alias, a rule in the Paperboat PF anchor and Paperboat\'s own PAC as the enabled system auto-proxy are planted after pb uninstall (macOS)'})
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

    mac_guard = macos_retire_drain(t, device) if device.os == 'macos' else {}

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

    if device.os == 'macos':
        macos_leave_leftovers(t, device)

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

    if device.os == 'macos':
        macos_purge_aftermath(t, device, mac_guard)

    with t.step('reinstall and pair again'):
        again = t.unique('g26re')
        done = device.install_build(build.manifest())
        t.equal(done.code, 0, f'reinstall exit ({done.output[-1500:]})')
        paired = device.pair(again, t.secret(account.enrollment_token()))
        t.equal(paired.code, 0, f'pair after reinstall ({paired.output[-1500:]})')
        lifecycle.wait_online(t, account, again)
        lifecycle.host_up(t, device)
        if device.os != 'container':
            lifecycle.clean_doctor(t, device, 'pb doctor after the reinstall', timeout=180)

        def reachable():
            reply = peer.pb('exec', again, '--timeout', '30s', '--', *device.echo('reinstalled'), timeout=60)
            assert reply.code == 0 and 'reinstalled' in reply.stdout, reply.output[-600:]
            return True
        t.wait_until(reachable, 90, 'exec to the reinstalled machine', interval=5)


def macos_retire_drain(t, device):
    """Seed more than one retire batch of owned-but-inactive lo0 aliases (journal + ifconfig), restart the daemon
    and watch the guard retire them all: one batch now, the rest by its background drain. Returns what
    macos_purge_aftermath needs from before the uninstall."""
    guard = {}
    seeds = ' '.join(MAC_SEEDS)
    with t.step('macOS: more than 64 retired loopback aliases drain in the background', independent=True):
        guard['pf_token'] = device.sh(f'test -f "{PF_TOKEN}" && echo yes || echo no', timeout=60).stdout.strip() == 'yes'
        t.cleanup(lambda: device.sh(f'for a in {seeds}; do sudo -n /sbin/ifconfig lo0 -alias "$a" 2>/dev/null; done; true',
                                    timeout=180),
                  'remove the seeded loopback aliases')
        added = device.sh(f'for a in {seeds}; do sudo -n /sbin/ifconfig lo0 alias "$a" netmask 255.255.255.255 || echo "seed-failed $a"; done; true',
                          timeout=300)
        t.check('seed-failed' not in added.output, f'seeding lo0 aliases failed: {added.output[-600:]}')
        journal = device.sh(f'sudo -n cat "{ALIASES_JOURNAL}"', timeout=60)
        device.sh(f'sudo -n tee "{ALIASES_JOURNAL}" >/dev/null', timeout=60,
                  input=merge_alias_journal(journal.stdout, MAC_SEEDS)).ok()
        device.daemon_restart()

        def drained():
            present = set(lo0_inet_addresses(device.sh('sudo -n /sbin/ifconfig lo0', timeout=60).stdout))
            left = [address for address in MAC_SEEDS if address in present]
            assert not left, f'{len(left)} seeded aliases still on lo0: {left[:5]}'
            journaled = journal_addresses(device.sh(f'sudo -n cat "{ALIASES_JOURNAL}"', timeout=60).stdout)
            kept = [address for address in MAC_SEEDS if address in journaled]
            assert not kept, f'{len(kept)} seeded aliases still in the guard journal: {kept[:5]}'
            return True
        t.wait_until(drained, 180, 'the guard retires every seeded alias', interval=5)
    return guard


def macos_leave_leftovers(t, device):
    """Sabotage for --break macos-leftovers-left (macOS): after pb uninstall, plant on lo0, in the PF anchor and
    as the system auto-proxy exactly what a broken machine-guard purge would leave."""
    if not t.broken('macos-leftovers-left'):
        return
    listing = device.sh('sudo -n /usr/sbin/networksetup -listallnetworkservices', timeout=60).ok().stdout
    service = first_network_service(listing)
    t.check(service, 'no network service to plant the system-proxy sabotage on')
    t.cleanup(lambda: device.sh(
        f'sudo -n /sbin/ifconfig lo0 -alias {MAC_SABOTAGE_ALIAS} 2>/dev/null; '
        f'sudo -n /sbin/pfctl -a {GUARD_ANCHOR} -F all; '
        f'sudo -n /usr/sbin/networksetup -setautoproxystate {shlex.quote(service)} off; true', timeout=180),
        'remove the planted macOS leftovers')
    device.sh(f'sudo -n /sbin/ifconfig lo0 alias {MAC_SABOTAGE_ALIAS} netmask 255.255.255.255', timeout=60).ok()
    device.sh(f'printf "block in quick all\\n" | sudo -n /sbin/pfctl -a {GUARD_ANCHOR} -f -', timeout=60).ok()
    device.sh(f'sudo -n /usr/sbin/networksetup -setautoproxyurl {shlex.quote(service)} {shlex.quote(OWN_PAC_URL)}; '
              f'sudo -n /usr/sbin/networksetup -setautoproxystate {shlex.quote(service)} on', timeout=60).ok()


def macos_purge_aftermath(t, device, guard):
    """After the first pb uninstall (and its leftovers check): the PF enable reference the guard held is
    released, the guard's state files are gone, and a second pb uninstall — run from a staged build, the
    installed one being gone — is a clean, bounded no-op."""
    with t.step('macOS: PF enable reference released and a second pb uninstall is a clean no-op'):
        if guard.get('pf_token'):
            info = device.sh('sudo -n /sbin/pfctl -s info', timeout=60).stdout
            t.check(pf_enabled(info) is False,
                    f'PF is still enabled after pb uninstall released the guard\'s enable reference: {info[-400:]}')
        staged = device.stage_build(build.manifest(), '/tmp/pb-new-g26second')
        t.cleanup(lambda: device.sh(f'rm -f "{staged}"', timeout=60), 'remove the staged pb of the second uninstall')
        second = device.sh(f'"{staged}" uninstall --confirmation "UNINSTALL PAPERBOAT" --hostname "$(hostname)" --json',
                           timeout=300)
        t.equal(second.code, 0, f'second pb uninstall exit ({second.output[-1500:]})')
        t.check('panic' not in second.output.lower(), f'second pb uninstall panicked: {second.output[-600:]}')

        def clean():
            left = residue(device)
            assert not left, f'left behind after the second uninstall: {left}'
            return True
        t.wait_until(clean, 60, f'still nothing of pb on {device.label} after the second uninstall', interval=5)
        files = device.sh(f'for f in "{ALIASES_JOURNAL}" "{PF_TOKEN}" "{GUARD_STATE_DIR}/system-proxy.json"; do '
                          f'test -e "$f" && echo "present $f"; done; true', timeout=60).stdout
        t.check('present' not in files, f'machine guard state files survived both uninstalls:\n{files}')


def first_network_service(listing):
    """The first service `networksetup -listallnetworkservices` names that a user can set a proxy on."""
    for line in listing.splitlines():
        name = line.strip()
        if name and not name.startswith('*') and not name.startswith('An asterisk'):
            return name
    return ''


def lo0_inet_addresses(ifconfig_text):
    """Every IPv4 address `ifconfig lo0` lists (the inet lines, as the guard reads them)."""
    return [fields[1] for line in ifconfig_text.splitlines()
            if len(fields := line.split()) >= 2 and fields[0] == 'inet']


def journal_addresses(text):
    """The addresses in a machine-guard alias journal's text; none when the journal is not there yet."""
    return set(json.loads(text)) if text.strip() else set()


def merge_alias_journal(text, seeds):
    """The alias journal text with every seed address owned: what the guard would have journaled for them."""
    journal = json.loads(text) if text.strip() else {}
    if not isinstance(journal, dict):
        raise ValueError('the machine guard alias journal is not an object')
    for address in seeds:
        journal[address] = True
    return json.dumps(journal, sort_keys=True)


def pf_enabled(info_text):
    """Whether `pfctl -s info` says PF is enabled (None when it says neither)."""
    if 'Status: Enabled' in info_text:
        return True
    if 'Status: Disabled' in info_text:
        return False
    return None


def installed_path(device):
    if device.is_windows:
        return device.exe()
    if device.os == 'container':
        return device.installed_binary()
    return device.pb_path


def inbox_directory(t, device):
    """Where this machine's inbox is, as pb itself says."""
    return common.pb_json(t, device, 'inbox', 'path', '--json', timeout=90).get('path', '')
