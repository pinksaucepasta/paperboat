"""G-07: a stock container without systemd becomes a Paperboat machine that survives a restart."""
import re

from e2e.core import config, platforms as P
from e2e.core.meta import golden
from e2e.fixtures import build, devices
from e2e.suites.golden import common, lifecycle

SIZE = 1 << 20
USER = 'pbuser'
RUNTIME_REFUSAL = 'cannot be run by the Paperboat runtime user'


@golden('G-07', title='stock container, no systemd: foreground daemon, exec, send, docker restart',
        platforms=P.CONTAINERS,
        asserts=['installing in the stock image ends in the instruction to run pb daemon --foreground with '
                 'PAPERBOAT_ENROLLMENT_CREDENTIAL', 'pb daemon --foreground with the one-shot token enrolls and serves',
                 'the account sees the machine Online', 'pb exec from another machine returns output and exit code 7',
                 'pb send from another machine puts the same bytes in the inbox',
                 'after docker restart, pb daemon --foreground without a token serves again as the same machine, '
                 'and exec works',
                 'non-root: an ordinary user can install; pb daemon --foreground run by that user is refused at once '
                 'saying it must start as root; started as root from the user install it either serves or says how to '
                 'fix it, and following that instruction brings the machine Online'],
        timeout=1500, needs=['account', 'devices:3'],
        breaks={'state-lost': 'the daemon state in /var/lib/paperboat is gone after the restart'})
def run(t):
    account = t.account()
    peer = t.machine(account, 'peer', platform=P.LINUX)
    box = t.device('box')
    user_box = t.device('userbox')
    name = t.unique('g07')
    with t.setup('name the container'):
        box.hostname = name
        if not devices.published():
            t.note('install', 'build')

    with t.step('install in the stock image and the foreground instruction'):
        if devices.published():
            done = devices.install(t, box)
            t.equal(done.code, 0, f'the published one-liner exit ({done.output[-1500:]})')
            hint = done.output
        else:
            done = devices.install(t, box)
            t.equal(done.code, 0, f'pb install exit ({done.output[-1500:]})')
            hint = box.pb('pair', timeout=90).output  # the build is copied in: pb itself prints the instruction
        t.check('PAPERBOAT_ENROLLMENT_CREDENTIAL=' in hint and re.search(r'daemon\s+--foreground', hint),
                f'no instruction to run pb daemon --foreground with the credential: {hint[-1500:]!r}')

    with t.step('pb daemon --foreground enrolls and the machine comes online'):
        started = box.pair(name, t.secret(account.enrollment_token()))
        t.equal(started.code, 0, f'pb daemon --foreground ({started.output[-2000:]})')
        machine_id = lifecycle.wait_online(t, account, name).get('id')
        box.name, box.machine_id = name, machine_id

    with t.setup('sign in the other machine'):
        common.sign_in(t, peer, account)

    def exec_works(label):
        def reply():
            result = peer.pb('exec', name, '--timeout', '60s', '--', 'sh', '-c', 'echo hi; exit 7', timeout=120)
            assert result.code == 7 and result.stdout.strip() == 'hi', f'exit {result.code}: {result.output[-800:]}'
            return True
        t.wait_until(reply, 90, label, interval=5)

    with t.step('pb exec'):
        exec_works('pb exec: hi and exit 7')

    with t.step('pb send'):
        filename = f'{t.unique("g07file")}.bin'
        source = peer.path(peer.workdir, filename)
        digest = common.random_file(peer, source, SIZE)
        sent = peer.pb('send', source, '--to', name, '--json', timeout=300)
        t.equal(sent.code, 0, f'pb send exit ({sent.output[-1500:]})')
        inbox = common.pb_json(t, box, 'inbox', 'path', '--json', timeout=90).get('path', '')
        t.check(inbox.startswith('/'), 'pb inbox path names no directory')
        arrived = box.path(inbox, filename)

        def delivered():
            assert box.exists(arrived), (f'{arrived} is not there; files of that name: '
                                         + box.sh(f'find / -name "{filename}" -not -path "/proc/*" 2>/dev/null').stdout[-500:])
            return True
        t.wait_until(delivered, 90, 'the sent file in the inbox', interval=3)
        t.equal(box.sha256(arrived), digest, 'sha256 of the received file')

    with t.step('state survives docker restart'):
        box.restart_container()
        if t.broken('state-lost'):
            box.sh('rm -rf /var/lib/paperboat').ok()
        again = box.start_daemon(timeout=120)
        t.equal(again.code, 0, f'pb daemon --foreground after the restart, without a token ({again.output[-2000:]})')
        item = lifecycle.wait_online(t, account, name)
        t.equal(item.get('id'), machine_id, 'the same machine after the restart')
        t.equal(sorted(m.get('alias') for m in account.machines()), sorted([name, peer.name]),
                'machines of the account after the restart')
        exec_works('pb exec after the restart')
        t.check(box.exists(arrived) and box.sha256(arrived) == digest, 'the received file did not survive the restart')

    non_root(t, account, user_box)


def non_root(t, account, box):
    """What an ordinary user in a stock container gets. The daemon itself never runs as that user: pb requires
    --foreground to start as root and runs the service as its own unprivileged runtime user."""
    name = t.unique('g07user')
    with t.setup('name the second container'):
        box.hostname = name

    with t.step('non-root: an ordinary user installs'):
        if devices.published():
            done = box.install_published(config.install_url(), user=USER)
        else:
            done = box.install_build_as_user(build.manifest(), USER)
        t.equal(done.code, 0, f'install as an ordinary user ({done.output[-1500:]})')
        binary = box.sh(f'ls /home/{USER}/.local/bin/pb', timeout=60)
        t.equal(binary.code, 0, f'pb is not in the user\'s ~/.local/bin: {done.output[-800:]}')
        user_pb = binary.stdout.strip()

    token = t.secret(account.enrollment_token())
    with t.step('non-root: pb daemon --foreground as the user is refused with the reason'):
        refused = box.sh(f'timeout -k 5 60 {user_pb} daemon --foreground', timeout=90,
                         env={'PAPERBOAT_ENROLLMENT_CREDENTIAL': token}, user=USER)
        t.check(refused.code not in (0, 124), f'neither refused nor serving in time: exit {refused.code}')
        t.check(re.search(r'(?i)\broot\b', refused.output), f'the refusal does not say it needs root: {refused.output[-800:]!r}')

    with t.step('non-root: started as root from the user install, following what pb says'):
        box.pb_path = user_pb
        started = box.pair(name, token)
        if started.code != 0:
            t.check(RUNTIME_REFUSAL in started.output, f'pb daemon --foreground: {started.output[-1500:]}')
            fix = re.search(r'install -m 0755 (\S+) (/usr/local/bin/pb)', started.output)
            t.check(fix, f'the refusal names no command that fixes it: {started.output[-800:]!r}')
            t.equal(fix.group(1), user_pb, 'the file the suggested fix copies')
            box.sh(f'install -m 0755 {user_pb} {fix.group(2)}', timeout=60).ok()
            box.pb_path = fix.group(2)
            t.note('non_root_path', 'refused from the user home, the suggested install -m 0755 fixed it')
            started = box.pair(name, token)
            t.equal(started.code, 0, f'pb daemon --foreground after the suggested fix ({started.output[-1500:]})')
        else:
            t.note('non_root_path', 'served straight from the user home')
        lifecycle.wait_online(t, account, name)
