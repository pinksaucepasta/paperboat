"""G-64: a minimum supported version (the update floor) blocks an old official build with a clear message;
custom builds are unaffected (F14-07).

Ported from the deleted device-smoke update_floor.py to the configured test environment: the operator API
(e2e/fixtures/operator_api.py, the run's configured API) sets and clears the client-update-policy floor;
the official machine runs the previous published release (the published installer, as G-25 installs it) and
the floor is the newest published release above it; the custom machine runs the build under test as a dev build: a run of the published release compiles one of the
same commit in the background for this row (need `dev-build`, build.start_dev); an official-format build is
refused as a custom machine before anything changes. The floor is cleared in a cleanup registered before it is set, so a failed cell
never leaves the test environment floored. The floor's reason is shown to users in the refusal, so it names
this row.
"""
import re

from e2e.core import config, platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.fixtures import build, devices, operator_api as O
from e2e.suites.golden import common, lifecycle

FLOOR_BOUND = 180  # the old row's wait for the refusal (and for recovery after clearing)
OFFICIAL_VERSION = r'\d+\.\d+\.\d+\.\d+'


def release_key(version):
    """The sort key of an official version (four numeric parts); a dev build does not parse."""
    parts = str(version).split('.')
    if len(parts) != 4 or not all(part.isdigit() for part in parts):
        raise ValueError(f'{version!r} is not an official four-part version')
    return tuple(int(part) for part in parts)


def floor_refusal_ok(text, floor):
    """The clear refusal: what is required, that this version is no longer supported, and what to run."""
    text = text or ''
    return (f'Update required: Paperboat {floor} or newer' in text and 'no longer supported' in text
            and '`pb update`' in text)


def refused(device, floor, *args):
    result = device.pb(*args, timeout=90)
    return result.code != 0 and floor_refusal_ok(result.stdout + result.stderr, floor)


def works(device, *args):
    return device.pb(*args, timeout=90).code == 0


def doctor_overall(device):
    """`pb doctor --json`'s overall health (doctor exits non-zero itself when degraded; the JSON still prints)."""
    result = device.pb('doctor', '--json', timeout=120)
    try:
        data = common.payload(common.document(result.stdout or result.stderr or '{}'))
    except Exception:
        return None
    return data.get('overall') if isinstance(data, dict) else None


@golden('G-64', title='Update floor: an old official build is refused in words, update/auth keep working, a dev build is unaffected',
        platforms=(P.LINUX,),
        asserts=['no floor is set before the row (else it refuses to disturb the environment), and the floor is the '
                 'newest published release, above the official machine\'s previous release',
                 'with the floor set, the official build\'s machine list, session list and exec are refused with '
                 '"Update required: Paperboat <floor> or newer", "no longer supported" and `pb update`, within 180 s',
                 'its update status, update check and auth status still work under the floor (the way out)',
                 'the dev (custom) build works and its doctor health is unchanged under the floor',
                 'the floor is cleared (also on failure, by cleanup) and the official build works again at its '
                 'unchanged version within 180 s'],
        timeout=2400, needs=['account', 'devices:2', 'published-release', 'dev-build'],
        breaks={'floor-not-set': 'the floor is never set, so the official build is never refused and the refusal '
                                 'step fails within its bound'},
        proof_pending='not run live yet: sets the configured environment\'s update floor; coordinator runs it')
def run(t):
    account = t.account()
    official = t.device('official')  # claimed first: the host budget walks this body with no processes allowed
    name = t.unique('g64')
    custom = t.machine(account, 'custom')
    with t.setup('the operator API and the published releases'):
        operator = O.Operator(config.api_url(), O.credential_path())
        try:
            operator.login()
            policy = operator.policy()
        except O.Refused as problem:
            raise V.SetupError(f'the operator API of the configured test environment refused the update-floor '
                               f'row ({problem}); check the credential file and E2E_OPERATOR_CRED') from None
        if policy.get('minimum_version'):
            raise V.SetupError('the configured test environment already has a client update floor '
                               f'({policy["minimum_version"]}); clear it before running G-64')
        latest = build.check_published(t)
        previous = build.release_before(latest)
        t.note('update_floor_from_to', f'{previous} -> floor {latest}')
    with t.setup(f'install release {previous} with the published installer and pair it'):
        if official.os == 'container':
            official.hostname = name
            devices.published_install(t, official, config.install_url(), environment={'PB_VERSION': previous}).ok()
        else:
            devices.published_install(t, official, config.install_url(), environment={'PB_VERSION': previous},
                                      options='--no-setup').ok()
            official.pair(name, t.secret(account.enrollment_token())).ok()
        online = devices.wait_online(t, account, name)
        official.machine_id = official.machine_id or online.get('id', '')
        t.equal(lifecycle.installed_version(t, official), previous, 'installed official release')
    with t.setup('the custom machine runs a dev (custom) build'):
        custom_version = lifecycle.installed_version(t, custom)
        if re.fullmatch(OFFICIAL_VERSION, custom_version or ''):
            raise V.SetupError(f'the custom machine runs official version {custom_version}; G-64 needs a dev build '
                               'there (the run compiles one for it: see "dev build:" in progress.log)')
        t.note('custom_version', custom_version)
        baseline = doctor_overall(custom)
    floor = latest
    if not release_key(floor) > release_key(previous):
        raise V.SetupError(f'the floor {floor} is not above the official build {previous}')

    cleared = []

    def clear_floor():
        if not cleared:
            operator.set_floor('', '')
            cleared.append(True)

    t.cleanup(clear_floor, 'clear the client update floor')
    with t.step('before the floor both machines work'):
        t.check(works(official, 'machine', 'list', '--json'), 'the official build does not work before the floor')
        t.check(works(custom, 'machine', 'list', '--json'), 'the custom build does not work before the floor')
    if not t.broken('floor-not-set'):
        with t.step(f'the floor is set to {floor}'):
            try:
                operator.set_floor(floor, f'G-64 golden check {t.tag}')
            except O.Refused as problem:
                t.check(False, f'setting the floor failed: {problem}')
    with t.step('the official build is refused with the update-required message', independent=True):
        def refused_now():
            assert refused(official, floor, 'machine', 'list', '--json'), 'machine list still works under the floor'
            return True
        t.wait_until(refused_now, FLOOR_BOUND, 'the official build to be refused under the floor', interval=5)
        for command in (('machine', 'list', '--json'), ('session', 'list', '--json'),
                        ('exec', custom.name, '--', 'true')):
            t.check(refused(official, floor, *command),
                    f'`pb {" ".join(command[:2])}` was not refused with the update-required message under the floor')
    with t.step('update status, update check and auth status still work on the official build', independent=True):
        for command in (('update', 'status', '--json'), ('update', 'check', '--json'), ('auth', 'status', '--json')):
            t.check(works(official, *command), f'`pb {" ".join(command[:2])}` must keep working under the floor '
                                               '(it is how the machine recovers)')
    with t.step('the custom build is unaffected', independent=True):
        t.check(works(custom, 'machine', 'list', '--json'), 'the custom build was refused under the floor')
        t.equal(doctor_overall(custom), baseline, 'the custom build\'s doctor health under the floor')
    with t.step('the floor is cleared and the official build works again', independent=True):
        try:
            clear_floor()
        except O.Refused as problem:
            t.check(False, f'clearing the floor failed: {problem}')
        t.equal(operator.policy().get('minimum_version'), '', 'the floor after clearing')
        t.wait_until(lambda: works(official, 'machine', 'list', '--json'), FLOOR_BOUND,
                     'the official build to work again after the floor is cleared', interval=5)
        t.equal(lifecycle.installed_version(t, official), previous, 'the official build\'s version after the floor')
