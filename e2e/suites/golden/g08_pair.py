"""G-08: a one-shot enrollment token pairs one machine under the given name, and only once."""
import json
import re

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import build, product_checks
from e2e.suites.golden import lifecycle

REFUSAL = re.compile(r'(?i)already (been )?(used|claimed)')


@golden('G-08', title='pair with a one-shot token; a reused token is refused', platforms=P.HOSTS,
        asserts=['the console Add machine dialog shows a command with a one-shot token', 'pb pair --enrollment-token-file (containers: PAPERBOAT_ENROLLMENT_CREDENTIAL with pb daemon --foreground) '
                 'pairs with a token from Add machine', 'the account sees exactly that machine Online under the given name',
                 'the same token on a second machine is refused with a message that says it was already used, within 5 min, '
                 'and adds no machine',
                 'the Add machine dialog refuses a name another machine has while it is typed (no command, the error names it)',
                 'without a token pb login prints the browser approval link and enrolls nothing',
                 'a typed machine name that is taken is refused, saying it is already in the account and naming the fix '
                 '(pb pair --name or pb machine revoke); containers: the one-paste pair (pb pair --enrollment-token-file) '
                 'of a machine whose host name is taken enrolls it under the next free suffix (<name>-<n>) with its daemon running'],
        timeout=900, needs=['account', 'devices:2', 'browser'],
        breaks={'token-spent': 'another machine uses the token before this one pairs'})
def run(t):
    account = t.account()
    name = t.unique('g08')
    second_name = t.unique('g08two')
    console = t.browser(account, 'console')

    def installed(role, wanted, platform=None):
        machine = t.device(role, platform=platform)
        with t.setup(f'install the build under test on the {role} machine'):
            t.note('install', 'build')
            if machine.os == 'container':
                machine.hostname = wanted
            machine.install_build(build.manifest()).ok()
        return machine

    # macOS and Windows runners are scarce: the second machine that reuses their token is a Linux one. It is ready
    # before the machine under test is claimed (a Mac is claimed last).
    second = installed('second', second_name, P.LINUX if t.platform in (P.MACOS, P.WINDOWS) else t.platform)
    device = installed('target', name)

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
        lifecycle.hostd_up(t, device)

    with t.step('the reused token is refused'):
        reused = second.pair(second_name, token)
        t.check(reused.code != 0, f'a spent token paired a second machine: {reused.output[-800:]}')
        t.check(reused.code != 124, f'the spent token was neither accepted nor refused in time: {reused.output[-1500:]}')
        t.check(REFUSAL.search(reused.output),
                f'the refusal does not say the token was already used: {reused.output[-1500:]!r}')
        names = [m.get('alias') for m in account.machines()]
        t.equal(sorted(names), [name], 'machines of the account after the refusal')

    with t.step('Console: Add machine refuses a taken name as it is typed', independent=True):
        shown = console.run('console_add_machine', args={'shell': shell, 'takenName': name}, timeout=240)
        t.check(not product_checks.dialog_problems(shown, name), '; '.join(product_checks.dialog_problems(shown, name)))

    with t.step('without a token pb login prints the approval link and enrolls nothing', independent=True):
        before = {m.get('id') for m in account.machines()}
        # SIGINT after 20 s makes pb cancel the pending sign-in itself (nothing stays pending on this machine or the
        # server); `second` is installed but never signed in, so nothing is signed out either
        done = second.sh(f'timeout -s INT 20 {second.pb_path} login --no-browser --json', timeout=120)
        found = re.search(r'"approval_url"\s*:\s*("(?:[^"\\]|\\.)*")', done.output)
        t.check(found, f'pb login printed no approval link (exit {done.code}): {re.sub(r"https?://[^\s\"]+", "<link>", done.output)[-600:]!r}')
        link = t.secret(json.loads(found[1]))
        problems = product_checks.approval_link_problems(link)
        t.check(not problems, '; '.join(problems))
        t.equal(product_checks.added_machines(account, before), [], 'machines enrolled by an unapproved pb login')

    with t.step('a taken machine name: typed is refused naming the fix, host-derived gets the next suffix', independent=True):
        before = {m.get('id') for m in account.machines()}
        fresh = t.secret(account.enrollment_token())
        if second.os == 'container':
            second.set_hostname(name)  # a clone of the image: its host name is the target's name
            done = product_checks.one_paste_pair(second, fresh)
            t.equal(done.code, 0, f'one-paste pair of a machine whose host name is taken ({done.output[-1500:]})')
            added = product_checks.added_machines(account, before)
            t.equal(len(added), 1, f'machines added by the one-paste pair: {[m.get("alias") for m in added]}')
            created = added[0]
            t.cleanup(lambda: account.api('DELETE', f'/machines/{created["id"]}'), f'remove machine {created.get("alias")}')
            problems = product_checks.suffix_problems(name, created.get('alias'))
            t.check(not problems, '; '.join(problems))
            lifecycle.wait_online(t, account, created['alias'])
            lifecycle.hostd_up(t, second)
        else:
            refused = second.pair(name, fresh)  # --name is a typed name: the target holds it
            problems = product_checks.name_refusal_problems(refused.code, refused.output)
            t.check(not problems, '; '.join(problems))
            t.equal(product_checks.added_machines(account, before), [], 'machines added by the refused pair')
