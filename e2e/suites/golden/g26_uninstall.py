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
                 'on macOS after pb uninstall: the system auto-proxy no longer points at Paperboat, the Paperboat PF anchor holds no rules and PF is disabled when the guard enabled it, no Paperboat root stays in the System keychain, no Paperboat lo0 alias remains, and a second pb uninstall is a clean no-op',
                 'windows: pb uninstall removes the Paperboat root it installed and keeps foreign roots, including one whose CN is the Paperboat root CN',
                 'windows: a corrupt retained guard root or a still-running machine guard refuses pb uninstall and keeps its state; a non-elevated pb uninstall changes nothing',
                 'windows: pb uninstall still sweeps the Paperboat root when the guard certificate state was deleted, and a second pb uninstall after uninstall is a clean no-op'],
        timeout=1800, needs=['account', 'devices:2'],
        breaks={'binary-left': 'the installed pb binary is still there after the uninstall',
                'macos-leftovers-left': 'a Paperboat lo0 alias, a rule in the Paperboat PF anchor and Paperboat\'s own PAC as the enabled system auto-proxy are planted after pb uninstall (macOS)',
                'cert-left': 'a copy of the Paperboat root is put back in the LocalMachine Root store after pb uninstall'})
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
    win = windows_trust_fixtures(t, device)
    windows_non_elevated_refusal(t, device, win)
    windows_corrupt_root_retained(t, device, win)
    windows_guard_lock_refusal(t, device, win)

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
    windows_trust_after_uninstall(t, device, win)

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

    windows_orphan_sweep_and_second_purge(t, device)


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
        # The first uninstall's command, elevated as pb prints it: over ssh there is no terminal for its prompt.
        second = device.sh(f'sudo -n -- "{staged}" uninstall --confirmation "UNINSTALL PAPERBOAT" --hostname "$(hostname)" --json',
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


# ---- Windows machine-guard purge branches (cli/internal/machineguard/purge_windows.go). The steps below are
# Windows-only and return at once elsewhere. The guard keeps its state in GUARD_STATE; the roots it installed
# are the LocalMachine\Root certificates whose subject is the Paperboat local root (CN and O, as
# uninstall_roots.go reads them back), and the domain selection is browser-domains.json in that directory.

GUARD_STATE = r'C:\ProgramData\Paperboat\MachineGuard'
GUARD_CERTS = GUARD_STATE + r'\certificates'
GUARD_LOCK = GUARD_STATE + r'\lock'

GUARD_LOCK_HOLDER = r'''
try {
  $stream = [IO.File]::Open($args[0], [IO.FileMode]::OpenOrCreate, [IO.FileAccess]::ReadWrite, [IO.FileShare]::ReadWrite)
  [IO.File]::WriteAllText($args[1], 'opened')
} catch {
  [IO.File]::WriteAllText($args[1], "failed: $($_.Exception.Message)")
  exit 1
}
$locked = $false
while (-not $locked -and -not (Test-Path -LiteralPath $args[3])) {
  try { $stream.Lock(0, 1); $locked = $true } catch { Start-Sleep -Milliseconds 20 }
}
if ($locked) {
  [IO.File]::WriteAllText($args[2], 'locked')
  while (-not (Test-Path -LiteralPath $args[3])) { Start-Sleep -Milliseconds 100 }
  try { $stream.Unlock(0, 1) } catch {}
}
$stream.Close()
'''


def _own_root_subject(subject):
    """A subject of a root the guard installed (its CN and O, uninstall_roots.go:90). A foreign root that only
    copies the CN is not one: removeLocalRootsBySubject must leave it alone."""
    return 'Paperboat Local Root CA' in subject and 'Paperboat Local Development CA' in subject


def _remove_cert_quiet(device, store, thumbprint):
    try:
        device.remove_local_certificate(store, thumbprint)
    except Exception:
        pass


def windows_trust_fixtures(t, device):
    """Before any uninstall attempt: what the guard installed (its root thumbprints and one root's DER) and two
    foreign roots in LocalMachine\\Root - one whose CN is the Paperboat root CN, one with another CN. Removing
    each foreign root by thumbprint is registered BEFORE it is imported, so it comes out on every exit path."""
    if not device.is_windows:
        return {}
    with t.setup('windows trust fixtures'):
        certs = device.certificates_in('Root')
        own = [(thumb, subject) for thumb, subject in certs if _own_root_subject(subject)]
        t.check(own, 'no Paperboat local root in LocalMachine\\Root before the Windows trust fixtures')
        if not own:  # unreachable with a real t (the check raised); the harness's fake t does not raise
            return {'own': [], 'own_subjects': set(), 'own_der': '', 'same_thumb': '', 'other_thumb': ''}
        own_der = device.export_local_certificate('Root', own[0][0])
        t.note('windows_guard_selection_before',
               'present' if device.exists(GUARD_STATE + r'\browser-domains.json') else 'absent')
        same_thumb, same_der = device.make_root_certificate('CN=Paperboat Local Root CA')
        t.cleanup(lambda thumb=same_thumb: _remove_cert_quiet(device, 'Root', thumb),
                  'remove the g26 foreign root with the Paperboat CN')
        device.import_local_root(same_der)
        other_thumb, other_der = device.make_root_certificate(f'CN=PBE2E Foreign Root CA {t.tag}, O=PBE2E Foreign CA')
        t.cleanup(lambda thumb=other_thumb: _remove_cert_quiet(device, 'Root', thumb),
                  'remove the g26 foreign root with another CN')
        device.import_local_root(other_der)
        present = {thumb for thumb, _ in device.certificates_in('Root')}
        t.check(same_thumb in present and other_thumb in present,
                f'the foreign roots did not land in LocalMachine\\Root: same-CN in store={same_thumb in present}, '
                f'other-CN in store={other_thumb in present}')
    return {'own': [thumb for thumb, _ in own], 'own_subjects': {subject for _, subject in own},
            'own_der': own_der, 'same_thumb': same_thumb, 'other_thumb': other_thumb}


def windows_non_elevated_refusal(t, device, win):
    """`pb uninstall` under a non-elevated (LUA) token, from a least-privilege scheduled task: it must be refused
    and change nothing. (machineguard.Purge's own elevation check sits behind this refusal on the CLI path.)"""
    if not device.is_windows:
        return
    from e2e.platforms.windows import ps_quote
    name = f'pbe2e-g26-{t.tag}'
    out_file = device.path(device.workdir, f'g26-lua-{t.tag}.txt')
    script_file = device.path(device.workdir, f'g26-lua-{t.tag}.ps1')

    def drop_task():
        for script in (f'schtasks.exe /Delete /TN {ps_quote(name)} /F',
                       f'Remove-Item -Force -ErrorAction SilentlyContinue {ps_quote(out_file)}'):
            try:
                device.sh(script, timeout=60)
            except Exception:
                pass

    t.cleanup(drop_task, 'delete the g26 non-elevated uninstall task')
    failures, code, text = [], None, ''
    try:
        device.write(script_file, (f"& {ps_quote(installed_path(device))} uninstall --yes --json 2>&1 | "
                                   f"Out-File -FilePath {ps_quote(out_file)} -Encoding utf8\n"
                                   'exit $LASTEXITCODE\n').encode())
        made = device.sh(f"$when = (Get-Date).AddMinutes(10).ToString('HH:mm'); "
                         f"$tr = 'powershell.exe -NoProfile -ExecutionPolicy Bypass -File {script_file}'; "
                         f'schtasks.exe /Create /TN {ps_quote(name)} /TR $tr /SC ONCE /ST $when /RL LIMITED /F',
                         timeout=120)
        if made.code:
            raise AssertionError(f'creating the non-elevated task exited {made.code}: {made.output[-400:]}')
        ran = device.sh(f'schtasks.exe /Run /TN {ps_quote(name)}', timeout=120)
        if ran.code:
            raise AssertionError(f'running the non-elevated task exited {ran.code}: {ran.output[-400:]}')

        def done():
            query = device.sh(f'schtasks.exe /Query /TN {ps_quote(name)} /V /FO LIST', timeout=60)
            if query.code:
                raise AssertionError(f'schtasks /Query exited {query.code}: {query.output[-300:]}')
            fields = {}
            for line in query.stdout.splitlines():
                if ':' in line:
                    key, value = line.split(':', 1)
                    fields[key.strip()] = value.strip()
            if fields.get('Status') == 'Running' or fields.get('Last Run Result') in \
                    ('', '267011', '267008', '267009', '266243'):
                raise AssertionError(f'task status={fields.get("Status")!r} result={fields.get("Last Run Result")!r}')
            if not device.exists(out_file):
                raise AssertionError('the non-elevated uninstall has written no output yet')
            body = device.read(out_file).decode('utf-8', 'replace')
            if not body.strip():
                raise AssertionError('the non-elevated uninstall output is empty')
            return fields.get('Last Run Result'), body

        code, text = t.wait_until(done, 240, 'the non-elevated pb uninstall finishes', interval=3)
    except Exception as problem:
        failures.append(str(problem)[:500])
    finally:
        drop_task()
    if code is not None:
        try:
            if int(code) == 0:
                failures.append('the non-elevated pb uninstall exited 0')
        except ValueError:
            failures.append(f'the non-elevated task reported no exit code: {code!r}')
        if 'administrator' not in text.lower():
            failures.append(f'the non-elevated pb uninstall did not refuse as an administrator operation: {text[-500:]}')
        present = {thumb for thumb, _ in device.certificates_in('Root')}
        if win and not set(win['own']).issubset(present):
            failures.append('the non-elevated pb uninstall removed the Paperboat root')
        if not device.exists(GUARD_STATE):
            failures.append('the non-elevated pb uninstall removed the machine guard state')
        if not device.exists(installed_path(device)):
            failures.append('the non-elevated pb uninstall removed the pb binary')
    with t.step('windows: a non-elevated pb uninstall is refused and changes nothing', independent=True):
        t.check(not failures, '; '.join(failures))


def windows_corrupt_root_retained(t, device, win):
    """cleanupGuardState with a corrupt retained root: pb uninstall must fail, keep the guard state (the corrupt
    file included) and the binary, and a retry after restoring the file must work (the main step below)."""
    if not device.is_windows:
        return
    from e2e.platforms.windows import ps_quote
    corrupt = b'pbe2e corrupt retained root\n'
    with t.step('windows: pb uninstall refuses with a corrupt retained guard root and keeps its state'):
        found = device.sh(f"Get-ChildItem -Recurse -File -Filter rootCA.pem -LiteralPath {ps_quote(GUARD_CERTS)} "
                          '-ErrorAction SilentlyContinue | ForEach-Object { $_.FullName }', timeout=120).ok().stdout
        files = [line.strip() for line in found.splitlines() if line.strip()]
        t.check(files, f'no retained rootCA.pem under {GUARD_CERTS} to corrupt')
        saved = {path: device.read(path) for path in files}

        def restore():
            for path, data in saved.items():
                try:
                    if device.exists(path.rsplit('\\', 1)[0]):
                        device.write(path, data)
                except Exception:
                    pass

        t.cleanup(restore, 'restore the g26 guard root state')
        for path in files:
            device.write(path, corrupt)
        result = device.uninstall()
        t.check(result.code != 0, f'pb uninstall exited 0 with a corrupt retained root: {result.output[-600:]}')
        t.check(device.exists(GUARD_STATE), 'the machine guard state was removed despite the corrupt retained root')
        t.check(device.exists(installed_path(device)), 'the pb binary was removed despite the corrupt retained root')
        t.check(device.read(files[0]) == corrupt,
                'the corrupt retained root was repaired or replaced instead of being preserved')
        restore()
        t.check(all(device.read(path) == data for path, data in saved.items()),
                'the retained guard root could not be restored after the failed uninstall')


def windows_guard_lock_refusal(t, device, win):
    """Purge while the guard still runs: a detached holder takes the guard's byte lock (the lock the running
    guard holds, lockStoppedGuard waits on), so pb uninstall must refuse and keep state and binary. The holder
    starts with a cleanup registered before it is launched, and is released at the end of the step."""
    if not device.is_windows:
        return
    from e2e.platforms.windows import ps_quote
    holder = device.path(device.workdir, f'g26-guardlock-{t.tag}.ps1')
    opened = device.path(device.workdir, f'g26-guardlock-{t.tag}.opened')
    ready = device.path(device.workdir, f'g26-guardlock-{t.tag}.ready')
    stop = device.path(device.workdir, f'g26-guardlock-{t.tag}.stop')
    held = {'pid': 0}

    def release():
        try:
            device.sh(f'New-Item -ItemType File -Force -Path {ps_quote(stop)} | Out-Null', timeout=60)
        except Exception:
            pass
        if held['pid']:
            try:
                device.sh(f"Stop-Process -Force -Id {held['pid']} -ErrorAction SilentlyContinue; exit 0", timeout=60)
            except Exception:
                pass

    t.cleanup(release, 'release the g26 machine-guard lock holder')
    device.write(holder, GUARD_LOCK_HOLDER.encode())
    line = (f'powershell.exe -NoProfile -ExecutionPolicy Bypass -File "{holder}" '
            f'"{GUARD_LOCK}" "{opened}" "{ready}" "{stop}"')
    out = device.sh(f'$r = Invoke-CimMethod -ClassName Win32_Process -MethodName Create -Arguments '
                    f'@{{ CommandLine = {ps_quote(line)}; CurrentDirectory = {ps_quote(device.workdir)} }}; $r.ProcessId',
                    timeout=120).ok().stdout
    pids = [word for word in out.replace('\r', ' ').split() if word.isdigit()]
    held['pid'] = int(pids[-1]) if pids else 0
    t.check(held['pid'] > 0, f'the guard-lock holder did not start: {out[-400:]}')

    def says(path, want):
        def probe():
            if not device.exists(path):
                raise AssertionError(f'{path} is not there yet')
            text = device.read(path).decode('utf-8', 'replace').strip()
            assert text == want, f'{path} says {text!r}, want {want!r}'
            return True
        return probe

    try:
        t.wait_until(says(opened, 'opened'), 60, 'the guard-lock holder opened the guard lock file', interval=2)
        t.wait_until(says(ready, 'locked'), 60, 'the guard-lock holder locked the guard lock file', interval=2)
        with t.step('windows: pb uninstall refuses while the machine guard still runs and keeps its state'):
            result = device.uninstall()
            t.check(result.code != 0, f'pb uninstall exited 0 while the guard lock was held: {result.output[-600:]}')
            t.check(device.exists(GUARD_STATE), 'the machine guard state was removed while the guard still ran')
            t.check(device.exists(installed_path(device)), 'the pb binary was removed while the guard still ran')
    finally:
        release()

        def gone():
            return device.sh(f"if (Get-Process -Id {held['pid']} -ErrorAction SilentlyContinue) {{ exit 1 }} "
                             'else { exit 0 }', timeout=60).code == 0

        try:
            t.wait_until(gone, 60, 'the guard-lock holder process is gone', interval=2)
        except Exception:
            pass  # the registered cleanup stops it again before the harness uninstalls


def windows_trust_after_uninstall(t, device, win):
    """After the main pb uninstall, with guard state present when it ran: the Paperboat root is gone from
    LocalMachine\\Root (removeWindowsRoot by exact certificate, cleanupGuardState) and so is the guard state,
    while both foreign roots survive - the CN-only one is the removeLocalRootsBySubject case. The foreign
    roots come out by thumbprint in the finally, before the leftovers step reads the store."""
    if not device.is_windows or not win:
        return
    failures, added = [], []
    try:
        if t.broken('cert-left'):
            added.append(device.import_local_root(win['own_der']))
        certs = device.certificates_in('Root')
        present = {thumb for thumb, _ in certs}
        left_own = [thumb for thumb, subject in certs if _own_root_subject(subject)]
        if left_own:
            failures.append(f'a Paperboat local root is still in LocalMachine\\Root after pb uninstall: {left_own}')
        if win['same_thumb'] not in present:
            failures.append('the foreign root with the Paperboat CN was removed by pb uninstall')
        if win['other_thumb'] not in present:
            failures.append('the foreign root with another CN was removed by pb uninstall')
        if device.exists(GUARD_STATE):
            failures.append('the machine guard state (certificates and domain selection) is still there after pb uninstall')
    finally:
        for thumb in [win['same_thumb'], win['other_thumb'], *added]:
            _remove_cert_quiet(device, 'Root', thumb)
    with t.step('windows trust after pb uninstall: own root gone, foreign roots kept', independent=True):
        t.check(not failures, '; '.join(failures))


def windows_orphan_sweep_and_second_purge(t, device):
    """After the reinstall: delete the guard's retained certificate state, then pb uninstall - the Paperboat
    root it installed is orphaned and removeGuardRoots' sweep must still take it. Then a second pb uninstall
    (the staged build, the installed binary being gone) is a clean, bounded no-op."""
    if not device.is_windows:
        return
    import json
    from e2e.platforms.windows import HELPER_LIMIT, ps_quote

    with t.step('windows: uninstall sweeps the Paperboat root whose guard certificate state was deleted',
                independent=True):
        failures = []
        own = [thumb for thumb, subject in device.certificates_in('Root') if _own_root_subject(subject)]
        if not own:
            failures.append('no Paperboat local root after the reinstall to orphan')
        deleted = device.sh(f'Remove-Item -Recurse -Force -LiteralPath {ps_quote(GUARD_CERTS)} -ErrorAction Stop',
                            timeout=180)
        if deleted.code or device.exists(GUARD_CERTS):
            failures.append(f'the guard certificate state would not delete: {deleted.output[-400:]}')
        else:
            result = device.uninstall()
            if result.code:
                failures.append(f'pb uninstall after deleting the guard certificates exited {result.code}: '
                                f'{result.output[-600:]}')
            remaining = [subject for _, subject in device.certificates_in('Root') if _own_root_subject(subject)]
            if remaining:
                failures.append(f'the orphaned Paperboat root was not swept from LocalMachine\\Root: {remaining}')
        t.check(not failures, '; '.join(failures))

    with t.step('windows: a second pb uninstall after uninstall is a clean bounded no-op', independent=True):
        failures, staged = [], None
        try:
            staged = device.stage_build(build.manifest())
            result = device.run_exe(staged, ['uninstall', '--yes', '--json'], timeout=600)
            if result.code:
                failures.append(f'the second pb uninstall exited {result.code}: {result.output[-800:]}')
            else:
                receipt = common.payload(common.document(result.stdout))
                if receipt.get('state') == 'pending':
                    status_path = receipt.get('completion_status_path', '')

                    def final():
                        read = device.sh(f'Get-Content -Raw -LiteralPath {ps_quote(status_path)}', timeout=120)
                        if read.code:
                            raise AssertionError(f'the second uninstall status exited {read.code}: {read.output[-300:]}')
                        try:
                            status = json.loads(read.stdout)
                        except ValueError as problem:
                            raise AssertionError(f'the second uninstall status is not JSON yet: {problem}')
                        assert status.get('state') in ('completed', 'failed', 'timed_out'), status
                        return status

                    status = t.wait_until(final, HELPER_LIMIT, 'the second uninstall helper finishes', interval=5)
                    if status.get('state') != 'completed':
                        failures.append(f'the second uninstall helper ended {status.get("state")}: {status}')
                elif receipt.get('uninstalled') is not True:
                    failures.append(f'the second uninstall receipt says neither pending nor uninstalled: {receipt}')
            if device.exists(GUARD_STATE):
                failures.append('the machine guard state came back with the second uninstall')
            remaining = [subject for _, subject in device.certificates_in('Root') if _own_root_subject(subject)]
            if remaining:
                failures.append(f'a Paperboat local root is in LocalMachine\\Root after the second uninstall: {remaining}')
        finally:
            if staged:
                try:
                    device.sh(f'Remove-Item -Force -ErrorAction SilentlyContinue {ps_quote(staged)}', timeout=60)
                except Exception:
                    pass
        t.check(not failures, '; '.join(failures))
