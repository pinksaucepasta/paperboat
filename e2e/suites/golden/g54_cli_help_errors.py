"""G-54: the CLI's help matches the published reference, and its refusals name what failed and the next step.

PL-73: the machine's own `pb --json` lists every command, `pb <command> --help --json` lists its flags; both are compared with
the reference pages of the commit the pb under test was built from (cli/docs/cli/pb_*.md at the build manifest's commit, never the
harness checkout, which may be another commit). Every mismatch is listed.
PL-74: the common refusals (signed out, unknown machine, offline machine, a workspace the account is not in, a bad name, a bad
flag, a bad subcommand) run in text and with --json; each says what failed and what to do next, JSON has a code, and nothing
shows a raw Go error or a bare server error. A plan limit is not reachable on a throwaway Free account (limits of 100+)."""
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import build, smoke_g54 as g54
from e2e.suites.golden import common, lifecycle

NOPE = 'pbg54-no-such-machine'
BAD_FLAG = 'pbg54-no-such-flag'
ISOLATED = ('d=$(mktemp -d) && HOME=$d XDG_CONFIG_HOME=$d/c XDG_DATA_HOME=$d/d XDG_STATE_HOME=$d/s '
            '{pb} {args} </dev/null; code=$?; rm -rf "$d"; exit $code')
SIGN_IN_WORDS = ('sign in', 'sign-in', 'signed in', 'pb login')


def refusals(target):
    """(label, pb args, words of what failed, signed out?) for every refusal the row provokes."""
    return [
        ('signed out: machine list', ['machine', 'list'], SIGN_IN_WORDS, True),
        ('signed out: exec', ['exec', NOPE, '--', 'true'], SIGN_IN_WORDS, True),
        ('unknown machine: exec', ['exec', NOPE, '--', 'true'], ('no machine', 'not found'), False),
        ('unknown machine: rename', ['machine', 'rename', NOPE, 'pbg54-new-name'], ('no machine', 'not found'), False),
        ('offline machine: exec', ['exec', target, '--', 'true'], ('offline',), False),
        ('not your workspace', ['--workspace', 'pbg54-not-a-member', 'machine', 'list'], ('workspace',), False),
        ('bad machine name', ['machine', 'rename', target, 'Bad Name!'], ('name',), False),
        ('bad flag', ['exec', target, '--' + BAD_FLAG, '--', 'true'], (BAD_FLAG,), False),  # PL-74: names the flag
        ('bad subcommand', ['machine', 'pbg54zz'], ('pbg54zz',), False),
    ]


def run_refusal(device, args, signed_out, json_mode, server=None):
    words = ([] if server is None else ['--server', server]) + g54.with_json(args, json_mode)
    if not signed_out:
        return device.pb(*words, timeout=120)
    quoted = ' '.join(f"'{word}'" for word in words)
    return device.sh(ISOLATED.format(pb=device.pb_path, args=quoted), timeout=120)


def judge(t, client, label, args, wants, signed_out, server):
    problems = []
    for json_mode in (False, True):
        result = run_refusal(client, args, signed_out, json_mode, None if signed_out else server)
        problems += g54.refusal_problems(f'{label} {"--json" if json_mode else "text"}', result, json_mode, wants)
    t.check(not problems, '\n'.join(problems))


def restore(t, account, target):
    target.daemon_start()
    lifecycle.wait_online(t, account, target.name)


@golden('G-54', title='CLI help matches the reference pages; refusals name the step and the fix, never a raw Go error',
        platforms=(P.LINUX,),
        asserts=['every command of `pb --json` has a reference page and every page is a command (group pages need a child)',
                 'the flags of `pb <command> --help --json` are exactly the flags of its reference page, for every command',
                 'signed out, unknown machine, offline machine, a workspace not joined, a bad machine name, a bad flag and a bad '
                 'subcommand are each refused, in text and with --json, with a message that names what failed and a next step',
                 'every --json refusal carries an error code, and no output holds a raw Go error (dial tcp, context deadline '
                 'exceeded, unexpected EOF, %!, panic:, goroutine) or a bare 500 / Internal Server Error'],
        timeout=1800, needs=['account', 'devices:2'],
        breaks={'stale-docs': 'the reference lacks a flag of one command and describes a command the CLI has not got',
                'server-unreachable': 'the signed-in refusals run against an address nothing answers on'})
def run(t):
    account = t.account()
    client = t.machine(account, 'client', platform=P.LINUX)
    target = t.machine(account, 'target', platform=P.LINUX)
    with t.setup('pb login on the client'):
        common.sign_in(t, client, account)
    server = 'https://127.0.0.1:9' if t.broken('server-unreachable') else None
    name = target.name

    with t.step('every command and flag of the CLI is in the reference and the reverse', independent=True):
        commands = g54.catalog(common.document(client.pb('--json', timeout=60).ok().stdout))
        pages = g54.reference_pages(build.info()['commit'])
        if t.broken('stale-docs'):
            pages = dict(pages)
            pages['pb frobnicate'] = set()
            pages['pb exec'] = pages['pb exec'] - {'timeout'}
        dump = client.sh(g54.help_script(commands, client.pb_path), timeout=900).ok().stdout
        problems = g54.compare(pages, commands, g54.parse_help_dump(dump))
        t.note('commands_compared', f'{len(commands)} commands, {len(pages)} pages')
        t.check(not problems, f'{len(problems)} mismatches:\n' + '\n'.join(problems))

    for label, args, wants, signed_out in refusals(name):
        if label.startswith('offline'):
            continue
        with t.step(f'{label}: text and --json', independent=True):
            judge(t, client, label, args, wants, signed_out, server)

    # last: the one destructive step stops the target's daemon; the cleanup starts it again and waits for Online
    label, args, wants, signed_out = next(row for row in refusals(name) if row[0].startswith('offline'))
    with t.step('the target machine is offline'):
        t.cleanup(lambda: restore(t, account, target), 'start the target daemon again')  # before the stop: a half stop is undone too
        target.daemon_stop()
        lifecycle.wait_offline(t, account, name)
    with t.step(f'{label}: text and --json', independent=True):
        judge(t, client, label, args, wants, signed_out, server)
    t.note('plan_limit', 'not reachable: a throwaway Free account has machine and preview limits of 100 or more')
