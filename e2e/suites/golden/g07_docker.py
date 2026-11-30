"""G-07: a stock container without systemd becomes a Paperboat machine that survives a restart."""
import contextlib
import re
import types

from e2e.core import config, platforms as P
from e2e.core.meta import golden
from e2e.fixtures import build, devices
from e2e.suites.golden import common, g13_ssh, lifecycle, sshsetup

SIZE = 1 << 20
USER = 'pbuser'


@contextlib.contextmanager
def checked(t, what):
    """An independent step: its failure is recorded and the body goes on. `.passed` says afterwards whether what truly
    builds on it can run."""
    before = len(t.failed_steps)
    outcome = types.SimpleNamespace(passed=False)
    with t.step(what, independent=True):
        yield outcome
    outcome.passed = len(t.failed_steps) == before


def not_run(t, part, why):
    t.note(f'not_run_{part}', why)


@golden('G-07', title='stock container, no systemd: foreground daemon, exec, send, docker restart',
        platforms=P.CONTAINERS,
        asserts=['installing in the stock image ends in the instruction to run pb daemon --foreground with '
                 'PAPERBOAT_ENROLLMENT_CREDENTIAL', 'pb daemon --foreground with the one-shot token enrolls and serves',
                 'the account sees the machine Online', 'pb exec from another machine returns output and exit code 7',
                 'pb send from another machine puts the same bytes in the inbox',
                 'after docker restart, pb daemon --foreground without a token serves again as the same machine, '
                 'and exec works',
                 'non-root: an ordinary user can install (the published installer, without a terminal, says to run pb '
                 'login from a terminal); pb daemon --foreground run by that user is refused at once saying it must '
                 'start as root; pb login run by that user, approved in the browser, makes the account list the machine '
                 'Online; from another machine pb exec answers as that user and pb ssh works as that user; from the '
                 'user\'s side pb exec reaches the other machine'],
        timeout=2400, needs=['account', 'devices:3'],  # long enough for every part to run when several fail
        breaks={'state-lost': 'the daemon state in /var/lib/paperboat is gone after the restart'})
def run(t):
    account = t.account()
    peer = t.machine(account, 'peer', platform=P.LINUX)
    box = t.device('box')
    user_box = t.device('userbox')
    with t.setup('sign in the other machine'):
        common.sign_in(t, peer, account)
    # one run checks both: nothing of the non-root part builds on the root part
    root(t, account, peer, box)
    non_root(t, account, peer, user_box)


def root(t, account, peer, box):
    name = t.unique('g07')
    with t.setup('name the container'):
        box.hostname = name
        if not devices.published():
            t.note('install', 'build')

    with checked(t, 'install in the stock image') as installed:
        done = devices.install(t, box)
        what = 'the published one-liner exit' if devices.published() else 'pb install exit'
        t.equal(done.code, 0, f'{what} ({done.output[-1500:]})')
    if not installed.passed:
        return not_run(t, 'root', 'everything after the root install: it failed')

    with t.step('the install names the foreground instruction', independent=True):
        # a build is copied in, so pb itself prints the instruction
        hint = done.output if devices.published() else box.pb('pair', timeout=90).output
        t.check('PAPERBOAT_ENROLLMENT_CREDENTIAL=' in hint and re.search(r'daemon\s+--foreground', hint),
                f'no instruction to run pb daemon --foreground with the credential: {hint[-1500:]!r}')

    with checked(t, 'pb daemon --foreground enrolls and the machine comes online') as online:
        started = box.pair(name, t.secret(account.enrollment_token()))
        t.equal(started.code, 0, f'pb daemon --foreground ({started.output[-2000:]})')
        machine_id = lifecycle.wait_online(t, account, name).get('id')
        box.name, box.machine_id = name, machine_id
    if not online.passed:
        return not_run(t, 'root', 'root exec, send and docker restart: the machine never came online')

    def exec_works(label):
        def reply():
            result = peer.pb('exec', name, '--timeout', '60s', '--', 'sh', '-c', 'echo hi; exit 7', timeout=120)
            assert result.code == 7 and result.stdout.strip() == 'hi', f'exit {result.code}: {result.output[-800:]}'
            return True
        t.wait_until(reply, 90, label, interval=5)

    with t.step('pb exec', independent=True):
        exec_works('pb exec: hi and exit 7')

    with checked(t, 'pb send') as sending:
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

    with checked(t, 'state survives docker restart') as restarted:
        box.restart_container()
        if t.broken('state-lost'):
            box.sh('rm -rf /var/lib/paperboat').ok()
        again = box.start_daemon(timeout=120)
        t.equal(again.code, 0, f'pb daemon --foreground after the restart, without a token ({again.output[-2000:]})')
        item = lifecycle.wait_online(t, account, name)
        t.equal(item.get('id'), machine_id, 'the same machine after the restart')

    if restarted.passed:
        with t.step('the account lists the same machines after the restart', independent=True):
            # the non-root part has added nothing yet
            t.equal(sorted(m.get('alias') for m in account.machines()), sorted([name, peer.name]),
                    'machines of the account after the restart')
        with t.step('pb exec after the restart', independent=True):
            exec_works('pb exec after the restart')
    else:
        not_run(t, 'root_after_restart', 'the machine list and pb exec after the restart: the daemon did not come back')

    if sending.passed:
        with t.step('the received file survives the restart', independent=True):
            t.check(box.exists(arrived) and box.sha256(arrived) == digest, 'the received file did not survive the restart')
    else:
        not_run(t, 'root_file_after_restart', 'no file was received to look for after the restart')


def non_root(t, account, peer, box):
    """What an ordinary user in a stock container gets: their own install and, as the installer says, `pb login` from a
    terminal (`pb pair` changes nothing without systemd, and `pb daemon --foreground` is root's way only)."""
    name = t.unique('g07user')
    with t.setup('name the second container'):
        box.hostname = name

    with checked(t, 'non-root: an ordinary user installs') as installed:
        if devices.published():
            done = devices.published_install(t, box, config.install_url(), user=USER)  # no terminal: must not wait
        else:
            done = box.install_build_as_user(build.manifest(), USER)
        t.equal(done.code, 0, f'install as an ordinary user ({done.output[-1500:]})')
        binary = box.sh(f'ls /home/{USER}/.local/bin/pb', timeout=60)
        t.equal(binary.code, 0, f'pb is not in the user\'s ~/.local/bin: {done.output[-800:]}')
        user_pb = binary.stdout.strip()
    if not installed.passed:
        return not_run(t, 'non_root', 'everything after the non-root install: it failed')

    if devices.published():
        with t.step('non-root: the installer, without a terminal, says to run pb login', independent=True):
            t.check(re.search(r'pb login\b', done.output),
                    f'the installer does not tell a user without a terminal to run pb login: {done.output[-1500:]!r}')

    before = {m.get('id') for m in account.machines()}
    token = t.secret(account.enrollment_token())
    with t.step('non-root: pb daemon --foreground as the user is refused with the reason', independent=True):
        refused = box.sh(f'timeout -k 5 60 {user_pb} daemon --foreground', timeout=90,
                         env={'PAPERBOAT_ENROLLMENT_CREDENTIAL': token}, user=USER)
        t.check(refused.code not in (0, 124), f'neither refused nor serving in time: exit {refused.code}')
        t.check(re.search(r'(?i)\broot\b', refused.output), f'the refusal does not say it needs root: {refused.output[-800:]!r}')

    sshsetup.ensure_sshd(t, box)  # a stock image serves no SSH: what any machine reachable by pb ssh has
    box.pb_path = user_pb
    with box.as_user(USER):
        with checked(t, 'non-root: pb login as the user, approved in the browser, signs them in') as signed_in:
            common.sign_in(t, box, account)
        if not signed_in.passed:
            return not_run(t, 'non_root', 'the non-root machine Online, exec both ways and ssh: pb login failed')

        with checked(t, 'non-root: the account lists the user\'s machine Online') as listed:
            def added():
                new = [m for m in account.machines() if m.get('id') not in before]
                assert any(m.get('online') is True for m in new), \
                    f'machines added by the sign-in: {[(m.get("alias"), m.get("online"), m.get("state")) for m in new]}'
                return next(m for m in new if m.get('online') is True)
            item = t.wait_until(added, devices.ONLINE_TIMEOUT, 'a new Online machine after pb login', interval=3)
            box.name, box.machine_id = item.get('alias') or item.get('name'), item.get('id')

        with t.step('non-root: pb exec from the user reaches another machine of the account', independent=True):
            def reply():
                result = box.pb('exec', peer.name, '--timeout', '60s', '--', 'sh', '-c', 'echo hi; exit 7', timeout=120)
                assert result.code == 7 and result.stdout.strip() == 'hi', f'exit {result.code}: {result.output[-800:]}'
                return True
            t.wait_until(reply, 90, 'pb exec from the ordinary user: hi and exit 7', interval=5)

        if not listed.passed:
            return not_run(t, 'non_root_inbound', 'pb exec and pb ssh to the user\'s machine: it is not listed Online')

        with t.step('non-root: pb exec from another machine answers as the user', independent=True):
            def as_the_user():
                result = peer.pb('exec', box.name, '--timeout', '60s', '--', 'sh', '-c', 'id -un; exit 7', timeout=120)
                assert result.code == 7 and result.stdout.strip() == USER, f'exit {result.code}: {result.output[-800:]}'
                return True
            t.wait_until(as_the_user, 90, 'pb exec to the user\'s machine: the user\'s name and exit 7', interval=5)

        # last: its known refusal on a non-root machine without systemd takes the longest wait
        with t.step('non-root: pb ssh from another machine works as the user', independent=True):
            g13_ssh.first_connect(t, peer, box)
            answer = g13_ssh.remote_ssh(peer, box, 'id -un; exit 37')
            t.equal(answer.code, 37, f'pb ssh exit code ({(answer.stderr or answer.stdout)[-600:]})')
            t.equal(answer.stdout.strip(), USER, 'the account pb ssh runs as')
