"""G-07: a stock container without systemd becomes a Paperboat machine that survives a restart."""
import re

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import devices
from e2e.suites.golden import common, lifecycle

SIZE = 1 << 20


@golden('G-07', title='stock container, no systemd: foreground daemon, exec, send, docker restart',
        platforms=P.CONTAINERS,
        asserts=['installing in the stock image ends in the instruction to run pb daemon --foreground with '
                 'PAPERBOAT_ENROLLMENT_CREDENTIAL', 'pb daemon --foreground with the one-shot token enrolls and serves',
                 'the account sees the machine Online', 'pb exec from another machine returns output and exit code 7',
                 'pb send from another machine puts the same bytes in the inbox',
                 'after docker restart, pb daemon --foreground without a token serves again as the same machine, '
                 'and exec works'],
        timeout=1200, needs=['account', 'devices:2'],
        breaks={'state-lost': 'the daemon state in /var/lib/paperboat is gone after the restart'})
def run(t):
    account = t.account()
    peer = t.machine(account, 'peer', platform=P.LINUX)
    box = t.device('box')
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
