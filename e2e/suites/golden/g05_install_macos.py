"""G-05: install on a GUI-session Mac, set it up, and launchd runs a healthy daemon."""
import re
import shlex

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import build, one_pb
from e2e.platforms.linux import manifest_version
from e2e.suites.golden import common, daemon_start, lifecycle


def short_host_name(hostname):
    """What pb setup names a computer by default: the first DNS label of its host name."""
    return hostname.strip().split('.')[0]


# the daemon is a system job with no login keychain, so on macOS the sign-in is an owner-only file (cli ProfileStoreFor)
# in the login user's part of the machine state (statedir.ConfigDir: <Base>/user/config/credentials)
SIGN_IN_MODES = ('d="/Library/Application Support/Paperboat/user/config/credentials/secrets"; '
                 'ls "$d"/*.secret >/dev/null 2>&1 || exit 4; stat -f %Lp "$d" "$d"/*.secret | sort -u')

# --- crafted /etc/pf.conf cases: darwinValidatePolicy refusals, darwinInstallHook, darwinEnsureRdrHook ---
# The guard reads the live kernel ruleset through /sbin/pfctl (protection_darwin.go), so each case writes a
# real crafted pf.conf on this throwaway Mac and loads it. Every crafted text is the stock snapshot with
# exactly one line changed; it is parse-checked with `pfctl -n` before anything loads it, and the snapshot
# is restored byte-for-byte (and reloaded) by a cleanup registered before the first craft.
PF_CONF = '/etc/pf.conf'
GUARD_FAILURE_FILE = '/Library/Application Support/Paperboat/machineguard-control/start-failure.txt'


def crafted_pf(original, kind):
    """The stock pf.conf with exactly the one change `kind` names; a missing line to change is a row bug.

    In the file the anchor lines carry no `all` (pfctl prints them with one), so either form is dropped."""
    if kind == 'skip-lo0':
        return 'set skip on lo0\n' + original
    drop = {'anchorless': 'anchor "com.apple/*"', 'no-rdr': 'rdr-anchor "com.apple/*"'}[kind]
    lines = original.splitlines()
    kept = [line for line in lines if ' '.join(line.split()) not in (drop, drop + ' all')]
    if len(kept) == len(lines):
        raise ValueError(f'{PF_CONF} has no {drop!r} line for the {kind!r} craft')
    return '\n'.join(kept) + '\n'


def first_filter_anchor(rules):
    """The first root filter rule `pfctl -sr` prints beyond scrub rules (darwinInsertHook puts its anchor there)."""
    for line in rules.splitlines():
        text = ' '.join(line.split())
        if text and not text.startswith('scrub'):
            return text
    return ''


def guard_anchor_name(anchors):
    """The guard's full anchor name from `pfctl -a com.apple -s Anchors` child names ('' when absent)."""
    for line in anchors.splitlines():
        name = line.strip()
        if 'paperboat' in name.lower():
            return name if name.startswith('com.apple/') else 'com.apple/' + name
    return ''


def has_rule(text, rule):
    return any(' '.join(line.split()) == rule for line in text.splitlines())


def _pfctl(device, *args, timeout=60):
    return device.sh('sudo -n /sbin/pfctl ' + ' '.join(args), timeout=timeout)


def _pfctl_text(device, *args):
    result = _pfctl(device, *args)
    return result.stdout if result.code == 0 else ''


def _restart_service(device):
    # While the guard refuses to start, `pb service restart` may not answer cleanly; the waits judge.
    device.pb('service', 'restart', timeout=180)


def _guard_failure(device):
    result = device.sh(f'cat {shlex.quote(GUARD_FAILURE_FILE)}', timeout=30)
    return result.stdout.strip() if result.code == 0 else ''


def _load_crafted(t, device, original, kind):
    """Parse-check, install and load the crafted pf.conf; return the sha256 of the loaded file."""
    path = f'{device.workdir}/pf.conf.{kind}'
    device.write(path, crafted_pf(original, kind).encode())
    checked = _pfctl(device, '-nf', shlex.quote(path))
    t.equal(checked.code, 0, f'pfctl -n accepts the crafted {kind} pf.conf ({(checked.stdout + checked.stderr)[-500:]})')
    device.sh(f'sudo -n cp {shlex.quote(path)} {PF_CONF}', timeout=60).ok()
    loaded = _pfctl(device, '-f', PF_CONF, timeout=120)
    t.equal(loaded.code, 0, f'pfctl loads the crafted {kind} pf.conf ({(loaded.stdout + loaded.stderr)[-500:]})')
    return device.sha256(PF_CONF)


@golden('G-05', title='macOS: install, pb setup, launchd agent, stored sign-in, doctor clean', platforms=(P.MACOS,),
        asserts=['pb install places pb and reports the build under test',
                 'pb login keeps the sign-in in files only its owner can read (the daemon has no login keychain), without blocking on a prompt',
                 'pb setup names the computer after its shortened host name (no domain part)',
                 'the paperboatd launchd job is loaded with a running process', 'pb service status says running',
                 'pb doctor is healthy with every check passing', 'the account sees the machine Online',
                 'one pb per computer (F23-01): the operator and root use it; a second OS user without administrator rights '
                 'is refused with who to ask, with no second install, enrollment or machine record, no hang or crash',
                 'pb daemon start brings a stopped daemon back Online with its host child running, and run again says it already runs and leaves the same host child process',
                 'a crafted /etc/pf.conf that skips lo0 is refused: the guard start failure (and pb doctor) names the skip, '
                 'the live root rules gain no Paperboat anchor, and the stock pf.conf is restored byte-for-byte afterwards',
                 'an anchorless pf.conf (the Apple anchor line removed) gets the Paperboat anchor hooked first in the live '
                 'root rules, the file itself untouched, and a further service restart leaves those rules unchanged',
                 'a pf.conf with no rdr-anchor gets the Paperboat rdr-anchor appended to the live translation rules'],
        timeout=2100, needs=['account', 'devices:1'],
        breaks={'service-stopped': 'the daemon service is stopped after setup',
                'pf-not-crafted': 'the crafted pf.conf files are never written or loaded, so the stock ruleset needs no hook and no refusal happens'})
def run(t):
    account = t.account()
    device = t.device('machine')
    with t.setup('copy the build under test to the Mac'):
        staged = device.stage_build(build.manifest())
        version = manifest_version(build.manifest())
        t.note('install', 'build')
        t.cleanup(lambda: device.sh(f'rm -f {staged}'), 'remove the copied build')

    with t.step('pb install'):
        # No terminal over ssh for pb's administrator prompt: run the elevated command, as the macOS driver's
        # uninstall does (the pool user's passwordless sudo; the prompt itself is G-33's, at a real terminal).
        result = device.sh(f'sudo -n -- {staged} install --json', timeout=900)
        t.equal(result.code, 0, f'pb install exit ({result.output[-1500:]})')
        device.installed()  # from here cleanup holds `pb uninstall` to account
        receipt = common.payload(common.document(result.stdout))
        executable = receipt.get('executable', '')
        t.check(executable.startswith('/') and device.exists(executable), f'no installed executable: {receipt}')
        t.equal(receipt.get('version'), version, 'installed version')
        lifecycle.expect_version(t, device, version)

    with t.step('pb login and where the sign-in is kept'):
        common.sign_in(t, device, account)  # bounded: a keychain prompt nobody answers fails here
        found = device.sh(SIGN_IN_MODES, timeout=60)  # names and modes only: the secret itself is never read
        t.equal(found.code, 0, 'the sign-in is stored under the credential directory')
        t.equal(sorted(found.stdout.split()), ['600', '700'], 'modes of the sign-in directory and its files')

    with t.step('pb setup with the shortened host name'):
        hostname = device.sh('hostname', timeout=60).ok().stdout.strip()
        data = common.pb_json(t, device, 'setup', '--json', timeout=600)
        machine = data.get('machine') or {}
        alias = machine.get('alias', '')
        t.note('hostname_and_alias', f'{hostname} -> {alias}')
        t.check('.' not in alias, f'the machine name {alias!r} still has a domain part (host name {hostname!r})')
        normal = lambda value: re.sub(r'[^a-z0-9]+', '-', value.lower()).strip('-')
        t.check(normal(short_host_name(hostname)).startswith(normal(alias)) and alias,
                f'machine name {alias!r} is not the short form of the host name {hostname!r}')
        device.name, device.machine_id = alias, machine.get('id', '')

    if t.broken('service-stopped'):
        device.daemon_stop()

    with t.step('launchd agent loaded and running'):
        lifecycle.service_running(t, device)
        state = device.service_manager_state()
        t.check(state.get('pid', '').isdigit(), f'launchd has no running {device.AGENT} in the system domain: {state}')
        t.note('launchd_domain', state.get('domain', ''))

    with t.step('pb doctor clean', independent=True):
        lifecycle.clean_doctor(t, device)

    with t.step('Online in the account'):
        item = lifecycle.wait_online(t, account, device.name)
        t.equal(item.get('id'), device.machine_id, 'the listed machine is the one pb setup returned')

    with t.step('one pb per computer: a second user without administrator rights is refused', independent=True):
        one_pb.one_pb_per_computer(t, account, device)

    with t.step('pb daemon start starts the stopped daemon, and a second one changes nothing'):
        daemon_start.check(t, account, device, device.name)

    # --- crafted pf.conf: the guard re-applies its policy on every service restart (Serve's applyRules) ---
    with t.step('snapshot the stock pf.conf'):
        snapshot = f'{device.workdir}/pf.conf.stock'
        device.sh(f'sudo -n cp {PF_CONF} {shlex.quote(snapshot)}', timeout=60).ok()
        stock_sha = device.sha256(PF_CONF)
        t.equal(device.sha256(snapshot), stock_sha, 'the pf.conf snapshot matches the stock file')
        original = device.sh(f'cat {PF_CONF}', timeout=60).ok().stdout
        t.note('pf_conf_sha256', stock_sha)

        def restore_pf():
            device.sh(f'sudo -n cp {shlex.quote(snapshot)} {PF_CONF}', timeout=60).ok()
            restored = device.sha256(PF_CONF)
            if restored != stock_sha:
                raise RuntimeError(f'restored {PF_CONF} sha256 {restored} != snapshot {stock_sha}')
            _pfctl(device, '-f', PF_CONF, timeout=120).ok()
            _restart_service(device)
            lifecycle.clean_doctor(t, device, 'pb doctor after restoring pf.conf', timeout=300)

        # registered before the first craft: every exit path restores the stock file byte-for-byte
        t.cleanup(restore_pf, 'restore /etc/pf.conf byte-for-byte, reload PF, restart into a clean doctor')
        anchor = guard_anchor_name(_pfctl_text(device, '-a', 'com.apple', '-s', 'Anchors'))
        t.check(anchor, 'no Paperboat anchor among the com.apple children')
        t.note('pf_guard_anchor', anchor)

    with t.step('a pf.conf that skips lo0 is refused by name', independent=True):
        if not t.broken('pf-not-crafted'):
            _load_crafted(t, device, original, 'skip-lo0')
        _restart_service(device)

        def refused():
            text = _guard_failure(device)
            assert 'skip on lo0' in text, f'guard start failure says {text!r}'
            return True

        t.wait_until(refused, 120, 'the guard start failure names the lo0 skip', interval=5)
        interfaces = _pfctl(device, '-v', '-s', 'Interfaces', '-i', 'lo0').ok().stdout
        t.check('(skip)' in interfaces, f'pf does not skip lo0 as loaded: {interfaces!r}')

        def doctor_names():
            try:
                report, _ = lifecycle.doctor(device, timeout=60)
                check = next((c for c in report.get('checks', []) if c.get('code') == 'machine_guard_version'), {})
                summary = check.get('summary', '')
            except Exception as problem:  # doctor itself unreachable while the guard retries: keep waiting
                raise AssertionError(str(problem))
            assert 'skip on lo0' in summary, f'machine_guard_version says {summary!r}'
            return True

        t.wait_until(doctor_names, 120, 'pb doctor names the lo0 skip refusal', interval=5)
        rules = _pfctl(device, '-sr').ok().stdout
        t.check(f'anchor "{anchor}" all' not in rules, 'the refused apply put the guard anchor in the live root rules anyway')

    with t.step('an anchorless pf.conf gets the guard anchor hooked first', independent=True):
        crafted_sha = _load_crafted(t, device, original, 'anchorless') if not t.broken('pf-not-crafted') else None
        _restart_service(device)

        def hooked():
            first = first_filter_anchor(_pfctl_text(device, '-sr'))
            assert first == f'anchor "{anchor}" all', f'first root rule is {first!r}'
            return True

        t.wait_until(hooked, 180, 'the guard anchor first in the live root rules', interval=5)
        if crafted_sha is not None:
            t.equal(device.sha256(PF_CONF), crafted_sha, 'the anchorless pf.conf file the product left untouched')
        t.wait_until(lambda: not _guard_failure(device), 60, 'the guard start failure cleared', interval=5)
        before = _pfctl_text(device, '-sr')
        _restart_service(device)
        lifecycle.clean_doctor(t, device, 'pb doctor after the hooked restart', timeout=300)
        t.equal(_pfctl_text(device, '-sr'), before, 'the live root rules across a restart with the hook already in')

    with t.step('a pf.conf with no rdr-anchor gets the guard rdr anchor', independent=True):
        if not t.broken('pf-not-crafted'):
            _load_crafted(t, device, original, 'no-rdr')
        _restart_service(device)

        def routed():
            nat = _pfctl_text(device, '-s', 'nat')
            assert has_rule(nat, f'rdr-anchor "{anchor}" all'), f'translation rules: {nat[:300]!r}'
            return True

        t.wait_until(routed, 180, 'the guard rdr-anchor in the live translation rules', interval=5)
        t.wait_until(lambda: not _guard_failure(device), 60, 'the guard start failure cleared', interval=5)
