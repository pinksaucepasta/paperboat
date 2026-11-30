"""G-08: a one-shot enrollment token pairs one machine under the given name, and only once."""
import re

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import build
from e2e.suites.golden import lifecycle

REFUSAL = re.compile(r'(?i)already (been )?(used|claimed)')


@golden('G-08', title='pair with a one-shot token; a reused token is refused', platforms=P.HOSTS,
        asserts=['the console Add machine dialog shows a command with a one-shot token', 'pb pair --enrollment-token-file (containers: PAPERBOAT_ENROLLMENT_CREDENTIAL with pb daemon --foreground) '
                 'pairs with a token from Add machine', 'the account sees exactly that machine Online under the given name',
                 'the same token on a second machine is refused with a message that says it was already used, within 5 min, '
                 'and adds no machine'],
        timeout=900, needs=['account', 'devices:2', 'browser'],
        breaks={'token-spent': 'another machine uses the token before this one pairs'})
def run(t):
    account = t.account()
    name = t.unique('g08')
    device = t.device('target')
    # macOS and Windows runners are scarce: the second machine that reuses their token is a Linux one.
    second_platform = P.LINUX if t.platform in (P.MACOS, P.WINDOWS) else t.platform
    second = t.device('second', platform=second_platform)
    second_name = t.unique('g08two')
    with t.setup('install the build under test on both machines'):
        t.note('install', 'build')
        for machine, wanted in ((device, name), (second, second_name)):
            if machine.os == 'container':
                machine.hostname = wanted
            machine.install_build(build.manifest()).ok()
        console = t.browser(account, 'console')

    with t.step('Console: Add machine hands out a one-shot token'):
        shell = 'powershell' if device.is_windows else 'posix'
        token = t.secret(console.run('console_add_machine', args={'shell': shell}, timeout=240)['token'])

    if t.broken('token-spent'):
        second.pair(second_name, token).ok()

    with t.step('pair with the one-shot token'):
        result = device.pair(name, token)
        t.equal(result.code, 0, f'pairing exit ({result.output[-1500:]})')

    with t.step('Online under the given name', independent=True):
        item = lifecycle.wait_online(t, account, name)
        if device.os != 'container':
            t.equal(item.get('id'), device.machine_id, 'the listed machine is the one pb pair returned')

    with t.step('the reused token is refused'):
        reused = second.pair(second_name, token)
        t.check(reused.code != 0, f'a spent token paired a second machine: {reused.output[-800:]}')
        t.check(reused.code != 124, f'the spent token was neither accepted nor refused in time: {reused.output[-1500:]}')
        t.check(REFUSAL.search(reused.output),
                f'the refusal does not say the token was already used: {reused.output[-1500:]!r}')
        names = [m.get('alias') for m in account.machines()]
        t.equal(sorted(names), [name], 'machines of the account after the refusal')
