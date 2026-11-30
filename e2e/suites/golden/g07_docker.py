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
                 'non-root: an ordinary user can install (the published installer, without a terminal, names pb login); '
                 'pb login run by that user, approved in the browser, alone makes the account list the machine Online; '
                 'pb exec and pb ssh work from the user to another machine, and from that machine to the user\'s, as '
                 'that user',
                 'non-root: in a fresh container, pb daemon --foreground run by an ordinary user with the one-shot token '
                 'brings the machine Online'],
        timeout=3000, needs=['account', 'devices:4'],  # long enough for every part to run when several fail
        breaks={'state-lost': 'the daemon state in /var/lib/paperboat is gone after the restart'})
def run(t):
    account = t.account()
    peer = t.machine(account, 'peer', platform=P.LINUX)
    box = t.device('box')
    user_box = t.device('userbox')
    foreground_box = t.device('userfg')
    with t.setup('sign in the other machine'):
        common.sign_in(t, peer, account)
    # one run checks all three: no part builds on another
    root(t, account, peer, box)
    non_root(t, account, peer, user_box)
    non_root_foreground(t, account, foreground_box)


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
        lifecycle.hostd_up(t, box)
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
        lifecycle.hostd_up(t, box)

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


def install_as_user(t, box):
    if devices.published():
        done = devices.published_install(t, box, config.install_url(), user=USER)  # no terminal: must not wait
    else:
        done = box.install_build_as_user(build.manifest(), USER)
    t.equal(done.code, 0, f'install as an ordinary user ({done.output[-1500:]})')
    binary = box.sh(f'ls /home/{USER}/.local/bin/pb', timeout=60)
    t.equal(binary.code, 0, f'pb is not in the user\'s ~/.local/bin: {done.output[-800:]}')
    box.pb_path = binary.stdout.strip()
    return done


def added_online(account, before):
    """The machine the account lists now that it did not list `before`, once it is Online."""
    new = [m for m in account.machines() if m.get('id') not in before]
    online = [m for m in new if m.get('online') is True]
    assert online, f'machines added: {[(m.get("alias"), m.get("online"), m.get("state")) for m in new]}'
    return online[0]


def ssh_works(t, client, target, user=None):
    """pb ssh from client to target returns the command's output and exit code (and runs as `user` when given)."""
    g13_ssh.first_connect(t, client, target)
    marker = t.unique('ssh')
    answer = g13_ssh.remote_ssh(client, target, f'echo {marker}; id -un; exit 37')
    t.equal(answer.code, 37, f'pb ssh exit code ({(answer.stderr or answer.stdout)[-600:]})')
    lines = answer.stdout.split()
    t.check(marker in lines, f'pb ssh output: {answer.stdout[-600:]!r}')
    if user:
        t.equal(lines[-1], user, 'the account pb ssh runs as')


def non_root(t, account, peer, box):
    """What an ordinary user in a stock container without systemd gets from their own install: `pb login` alone makes
    the machine one of theirs, reachable and able to reach."""
    name = t.unique('g07user')
    with t.setup('name the second container'):
        box.hostname = name

    with checked(t, 'non-root: an ordinary user installs') as installed:
        done = install_as_user(t, box)
    if not installed.passed:
        return not_run(t, 'non_root', 'everything after the non-root install: it failed')

    if devices.published():
        with t.step('non-root: the installer, without a terminal, says to run pb login', independent=True):
            t.check(re.search(r'pb login\b', done.output),
                    f'the installer does not tell a user without a terminal to run pb login: {done.output[-1500:]!r}')

    sshsetup.ensure_sshd(t, box)  # a stock image has neither: what any machine pb ssh reaches, or runs from, has
    sshsetup.ensure_client_tools(t, box)
    before = {m.get('id') for m in account.machines()}
    with box.as_user(USER):
        with checked(t, 'non-root: pb login as the user, approved in the browser, signs them in') as signed_in:
            common.sign_in(t, box, account)
        if not signed_in.passed:
            return not_run(t, 'non_root', 'the non-root machine Online, and exec and ssh both ways: pb login failed')

        with checked(t, 'non-root: pb login alone brings the machine Online') as listed:
            item = t.wait_until(lambda: added_online(account, before), devices.ONLINE_TIMEOUT,
                                'a new Online machine after pb login', interval=3)
            box.name, box.machine_id = item.get('alias') or item.get('name'), item.get('id')

        with t.step('non-root: pb exec from the user reaches another machine of the account', independent=True):
            def reply():
                result = box.pb('exec', peer.name, '--timeout', '60s', '--', 'sh', '-c', 'echo hi; exit 7', timeout=120)
                assert result.code == 7 and result.stdout.strip() == 'hi', f'exit {result.code}: {result.output[-800:]}'
                return True
            t.wait_until(reply, 90, 'pb exec from the ordinary user: hi and exit 7', interval=5)

        with t.step('non-root: pb ssh from the user reaches another machine of the account', independent=True):
            ssh_works(t, box, peer)

        if not listed.passed:
            return not_run(t, 'non_root_inbound', 'pb exec and pb ssh to the user\'s machine: it is not listed Online')

        with t.step('non-root: pb exec from another machine answers as the user', independent=True):
            def as_the_user():
                result = peer.pb('exec', box.name, '--timeout', '60s', '--', 'sh', '-c', 'id -un; exit 7', timeout=120)
                assert result.code == 7 and result.stdout.strip() == USER, f'exit {result.code}: {result.output[-800:]}'
                return True
            t.wait_until(as_the_user, 90, 'pb exec to the user\'s machine: the user\'s name and exit 7', interval=5)

        with t.step('non-root: pb ssh from another machine works as the user', independent=True):
            ssh_works(t, peer, box, user=USER)


def non_root_foreground(t, account, box):
    """The other non-root way in: a fresh container whose command is `pb daemon --foreground`, run by an ordinary user
    (docker exec -u here, as the root part starts its daemon)."""
    with t.setup('name the third container'):
        box.hostname = t.unique('g07fg')

    with t.step('non-root: pb daemon --foreground as an ordinary user brings a fresh machine Online', independent=True):
        install_as_user(t, box)
        before = {m.get('id') for m in account.machines()}
        box.launch_user_foreground(USER, t.secret(account.enrollment_token()))

        def serving():
            code = box.foreground_exit()
            assert code is None, f'pb daemon --foreground ended with {code}: {box.daemon_log(60)[-1500:]}'
            return added_online(account, before)
        item = t.wait_until(serving, devices.ONLINE_TIMEOUT, 'the foreground machine Online', interval=3)
        box.name, box.machine_id = item.get('alias') or item.get('name'), item.get('id')
        t.check(box.foreground_exit() is None, f'pb daemon --foreground stopped: {box.daemon_log(60)[-1500:]}')
        lifecycle.hostd_up(t, box)
