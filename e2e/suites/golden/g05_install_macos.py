"""G-05: install on a GUI-session Mac, set it up, and launchd runs a healthy daemon."""
import re

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import build, one_pb
from e2e.platforms.linux import manifest_version
from e2e.suites.golden import common, daemon_start, lifecycle


def short_host_name(hostname):
    """What pb setup names a computer by default: the first DNS label of its host name."""
    return hostname.strip().split('.')[0]


# the daemon is a system job with no login keychain, so on macOS the sign-in is an owner-only file (cli ProfileStoreFor)
SIGN_IN_MODES = ('for b in "$HOME/Library/Application Support/paperboat" "$HOME/.config/paperboat"; do '
                 'd="$b/credentials/secrets"; ls "$d"/*.secret >/dev/null 2>&1 || continue; '
                 'stat -f %Lp "$d" "$d"/*.secret | sort -u; exit 0; done; exit 4')


@golden('G-05', title='macOS: install, pb setup, launchd agent, stored sign-in, doctor clean', platforms=(P.MACOS,),
        asserts=['pb install places pb and reports the build under test',
                 'pb login keeps the sign-in in files only its owner can read (the daemon has no login keychain), without blocking on a prompt',
                 'pb setup names the computer after its shortened host name (no domain part)',
                 'the paperboatd launchd job is loaded with a running process', 'pb service status says running',
                 'pb doctor is healthy with every check passing', 'the account sees the machine Online',
                 'one pb per computer (F23-01): the operator and root use it; a second OS user without administrator rights '
                 'is refused with who to ask, with no second install, enrollment or machine record, no hang or crash',
                 'pb daemon start brings a stopped daemon back Online with its host child running, and run again says it already runs and leaves the same host child process'],
        timeout=1500, needs=['account', 'devices:1'],
        breaks={'service-stopped': 'the daemon service is stopped after setup'})
def run(t):
    account = t.account()
    device = t.device('machine')
    with t.setup('copy the build under test to the Mac'):
        staged = device.stage_build(build.manifest())
        version = manifest_version(build.manifest())
        t.note('install', 'build')
        t.cleanup(lambda: device.sh(f'rm -f {staged}'), 'remove the copied build')

    with t.step('pb install'):
        result = device.sh(f'{staged} install --json', timeout=900)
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
