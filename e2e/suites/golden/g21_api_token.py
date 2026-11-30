"""G-21: pb api-token create shows the token once, signs a second machine in, and revoke ends it at once."""
import re

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.suites.golden import common

REFUSED = re.compile(r'(?i)unauthenticated|authentication.required|no longer valid|revoked|not signed in')


def create(t, machine, name):
    """Returns the secret from `pb api-token create --json`, registered before anything else can log it."""
    result = machine.pb('api-token', 'create', name, '--expires', '1d', '--json', timeout=90)
    found = re.search(r'"(?:secret|token)"\s*:\s*"([^"]{20,})"', result.stdout)
    if found:
        t.secret(found[1])
    t.check(result.code == 0, f'pb api-token create exit {result.code}: {result.stderr[-600:]}')
    t.check(found, 'pb api-token create --json carries no token secret')
    return found[1]


@golden('G-21', title='pb api-token: shown once, signs in a second machine, revoke ends it at once', platforms=P.HOSTS,
        asserts=['`pb api-token create` returns the token once; `pb api-token list` never shows it',
                 '`pb login --api-token -` on a second machine signs it in to the same account',
                 'after `pb api-token revoke` the very next command with it is refused, and a new sign-in too'],
        timeout=900, needs=['account', 'devices:2'],
        breaks={'not-revoked': 'the token is not revoked before the revoked-token checks'})
def run(t):
    account = t.account()
    if t.platform in (P.MACOS, P.WINDOWS):
        creator = t.machine(account, 'creator', platform=P.LINUX)  # the platform is the second machine
    else:
        creator = t.machine(account, 'creator')
    with t.setup('sign the creator in'):
        common.sign_in(t, creator, account)
    consumer = t.device('consumer')
    with t.setup('install pb on the second machine'):
        from e2e.fixtures import build
        consumer.install_build(build.manifest()).ok()
    name = t.unique('tok')

    with t.step('create shows the token once'):
        token = create(t, creator, name)
        t.cleanup(lambda: creator.pb('api-token', 'revoke', name, '--yes', timeout=60), f'api token {name}')
        listed = creator.pb('api-token', 'list', '--json', timeout=60)
        t.equal(listed.code, 0, 'pb api-token list exit')
        t.check(name in listed.stdout, 'the new token is not listed')
        t.check(token not in listed.stdout + listed.stderr, 'pb api-token list shows the secret')

    with t.step('pb login --api-token - on a second machine'):
        done = consumer.pb('login', '--api-token', '-', '--json', input=token + '\n', timeout=120)
        t.equal(done.code, 0, f'pb login exit ({done.stderr[-600:]})')
        t.check(token not in done.stdout + done.stderr, 'pb login printed the token')
        status = common.pb_json(t, consumer, 'auth', 'status', '--json')
        t.equal(status.get('signed_in'), True, 'signed_in')
        machines = common.pb_json(t, consumer, 'machine', 'list', '--all', '--json', timeout=90)
        t.check(creator.name in [item.get('alias') for item in machines.get('machines') or []],
                'the token sign-in does not see the account\'s machine')

    with t.step('revoke ends it at once'):
        if not t.broken('not-revoked'):
            revoked = creator.pb('api-token', 'revoke', name, '--yes', timeout=90)
            t.equal(revoked.code, 0, f'revoke exit ({revoked.stderr[-600:]})')
        after = consumer.pb('machine', 'list', '--all', '--json', timeout=90)
        text = after.stdout + after.stderr
        t.check(after.code != 0, 'the first command after revoke still works with the revoked token')
        t.check(REFUSED.search(text), f'the refusal does not say the token is no longer valid: {text[-600:]!r}')

    with t.step('a new sign-in with the revoked token is refused'):
        consumer.pb('auth', 'logout', timeout=60)
        again = consumer.pb('login', '--api-token', '-', '--json', input=token + '\n', timeout=120)
        t.check(again.code != 0, 'signing in with a revoked token succeeded')
        t.check(token not in again.stdout + again.stderr, 'the refusal printed the token')
