"""G-07: a stock container without systemd becomes a Paperboat machine that survives a restart."""
import contextlib
import json
import re
import shlex
import types

from e2e.core import config, platforms as P
from e2e.core.meta import golden
from e2e.fixtures import build, devices
from e2e.suites.golden import common, g13_ssh, lifecycle, sshsetup

SIZE = 1 << 20
USER = 'pbuser'
RUN_UID = 4711  # `docker run --user`
FOREIGN_UID = 4242  # nobody in either container: what the sabotage gives the inbox to
# the product's refusals of root, word for word (cli/cmd/pb/container_root_guard_linux.go)
FOREGROUND_LOGIN_REFUSAL = (
    "This container's machine is already enrolled by its Paperboat service; pb send and pb inbox work without signing "
    'in. To sign in as a user, run pb as the service user, for example `docker exec -u {name} <container> pb login`.')
SERVICE_USER_REFUSAL = (
    "Paperboat's service on this machine runs as user {name} (uid {uid}), not root. Run pb as that user, for example "
    '`docker exec -u {name} <container> pb ...`.')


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
                 'non-root: in a fresh `docker run --user` container, pb daemon --foreground run by that user with the '
                 'one-shot token brings the machine Online',
                 'stock container, whose hostd drops to its own user: pb inbox path and pb send exec\'d as root work, '
                 'the inbox stays the daemon user\'s and the same bytes arrive; pb login as root is refused, saying '
                 'send and inbox work without signing in and how to sign in as the service user',
                 '--user container: pb inbox path and pb send work as the container\'s user; pb login, send and inbox '
                 'as root are each refused, naming the daemon\'s user and uid'],
        timeout=3000, needs=['account', 'devices:4'],  # long enough for every part to run when several fail
        breaks={'state-lost': 'the daemon state in /var/lib/paperboat is gone after the restart',
                'root-inbox-foreign': 'stock container: a third user owns the inbox when root asks for its path',
                'userrun-inbox-foreign': '--user container: a third user owns the inbox its own user asks about',
                'root-send-altered': 'stock container: the file root sent is changed in the receiving inbox',
                'root-login-accepted': 'stock container: no refusal (pb auth status runs in place of pb login)',
                'userrun-root-accepted': '--user container: no refusal (the daemon\'s user runs root\'s command)'})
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
    non_root_foreground(t, account, peer, foreground_box)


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

    cli_steps(t, peer, box, 'stock container', 'root-inbox-foreign', send_break='root-send-altered')
    root_login_refused(t, box)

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


def uid_of(box, path):
    done = box.sh(f'stat -c %u {shlex.quote(path)}', timeout=60)
    return done.stdout.strip() if done.code == 0 else 'unknown'


def daemon_user(box):
    """(hostd's uid, what hostd_state said)."""
    hostd = box.hostd_state()
    return uid_of(box, f'/proc/{hostd["pid"]}') if hostd['pid'] else 'unknown', hostd['detail']


def cli_steps(t, peer, box, where, inbox_break, user=None, send_break=None):
    """pb inbox path and pb send against a daemon that is not root, with no pb login first: as root (`docker exec`'s
    default, which the stock container's foreground daemon serves), or as `user`, the one the daemon runs as."""
    cli_uid = daemon_uid = 'unknown'
    who = 'as root, the daemon not root' if user is None else 'as the container user'

    def acting():
        return box.as_user(user) if user else contextlib.nullcontext()

    def inbox_path():
        """(result, the directory pb names: its answer, or the one its refusal is about)."""
        result = box.pb('inbox', 'path', '--json', timeout=90)
        if result.code == 0:
            return result, common.payload(common.document(result.stdout)).get('path', '')
        refused = re.search(r'Inbox folder (/[^"]*?) cannot be used', result.output)
        return result, refused[1] if refused else ''

    key = where.split()[0].strip('-')
    with t.step(f'{where}: pb inbox path {who}', independent=True), acting():
        cli_uid = box.sh('id -u', timeout=60).ok().stdout.strip()
        daemon_uid, detail = daemon_user(box)
        result, directory = inbox_path()
        if t.broken(inbox_break):
            t.check(directory, f'no inbox directory to sabotage: {result.output[-600:]}')
            box.sh(f'chown {FOREIGN_UID} {shlex.quote(directory)}', timeout=60, user='root' if user else None).ok()
            result, directory = inbox_path()
        owner = uid_of(box, directory) if directory else 'unknown'
        uids = f'CLI id -u={cli_uid}; hostd uid={daemon_uid}; inbox {directory or "(not named)"} stat -c %u={owner}'
        t.note(f'uids_{key}', uids)
        t.equal(cli_uid, daemon_uid if user else '0', f'the uid the CLI runs as ({uids})')
        t.check(daemon_uid not in ('0', 'unknown'), f'this step needs a daemon that is not root: {uids}; {detail}')
        t.equal(result.code, 0, f'pb inbox path {who} ({uids}): {result.output[-900:]}')
        t.check(directory.startswith('/'), f'pb inbox path names no directory ({uids})')
        t.equal(owner, daemon_uid, f'the inbox belongs to the daemon\'s user ({uids})')

    with t.step(f'{where}: pb send {who}', independent=True), acting():
        filename = f'{t.unique("g07cli")}.bin'
        source = box.path(box.workdir, filename)
        digest = common.random_file(box, source, SIZE)
        sent = box.pb('send', source, '--to', peer.name, '--json', timeout=300)
        t.equal(sent.code, 0, f'pb send {who} (CLI id -u={cli_uid}; hostd uid={daemon_uid}): {sent.output[-1500:]}')
        inbox = common.pb_json(t, peer, 'inbox', 'path', '--json', timeout=90).get('path', '')
        arrived = peer.path(inbox, filename)

        def delivered():
            assert peer.exists(arrived), f'{arrived} is not there'
            return True
        t.wait_until(delivered, 90, 'the sent file in the other machine\'s inbox', interval=3)
        if send_break and t.broken(send_break):
            peer.sh(f'echo changed >> {shlex.quote(arrived)}', timeout=60).ok()
        t.equal(peer.sha256(arrived), digest, 'sha256 of the sent file')


def error_message(result):
    """`error.message` of the JSON document pb --json failed with, or None."""
    for line in f'{result.stdout}\n{result.stderr}'.splitlines():
        try:
            document = json.loads(line)
        except ValueError:
            continue
        if isinstance(document, dict) and document.get('ok') is False and isinstance(document.get('error'), dict):
            return document['error'].get('message')
    return None


def refusal_problem(result, want):
    """None when pb failed with exactly the message `want`, else what is wrong."""
    if result.code == 0:
        return f'must be refused, and exited 0: {result.output[-500:]}'
    got = error_message(result)
    if got != want:
        return f'the JSON error message is {got!r}, want {want!r}: {result.output[-500:]}'
    return None


def service_account(t, box):
    """(name, uid) of the account hostd runs as, which is not root."""
    uid, detail = daemon_user(box)
    t.check(uid not in ('0', 'unknown'), f'this step needs a daemon that is not root: {uid}; {detail}')
    name = box.sh(f"awk -F: '$3 == {int(uid)} {{print $1; exit}}' /etc/passwd", timeout=60).ok().stdout.strip()
    t.check(name, f'uid {uid} has no name in the container\'s /etc/passwd')
    return name, uid


def root_login_refused(t, box):
    """Nobody approves a sign-in here: the refusal has to come by itself."""
    with t.step('stock container: pb login as root is refused with the foreground message', independent=True):
        name, _uid = service_account(t, box)
        command = ('auth', 'status') if t.broken('root-login-accepted') else ('login', '--no-browser')
        problem = refusal_problem(box.pb(*command, '--json', timeout=60), FOREGROUND_LOGIN_REFUSAL.format(name=name))
        t.check(not problem, f'pb login as root: {problem}')


def root_refused(t, box, peer):
    with t.step('--user container: pb as root is refused, naming the daemon\'s user', independent=True):
        name, uid = service_account(t, box)
        want = SERVICE_USER_REFUSAL.format(name=name, uid=uid)
        source = box.path(box.workdir, f'{t.unique("g07refused")}.bin')
        common.random_file(box, source, 1024)
        actor = box.as_user(USER) if t.broken('userrun-root-accepted') else contextlib.nullcontext()
        problems = []
        with actor:
            for command in (('inbox', 'path'), ('send', source, '--to', peer.name), ('login', '--no-browser')):
                problem = refusal_problem(box.pb(*command, '--json', timeout=60), want)
                if problem:
                    problems.append(f'pb {command[0]} as root: {problem}')
        t.check(not problems, ' | '.join(problems))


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


def non_root_foreground(t, account, peer, box):
    """The other non-root way in: a fresh container started with `docker run --user`, whose user runs
    `pb daemon --foreground` (docker exec here, as the root part starts its daemon)."""
    with t.setup('name the third container'):
        box.hostname = t.unique('g07fg')
        box.run_uid = RUN_UID

    with checked(t, 'non-root: pb daemon --foreground as an ordinary user brings a fresh machine Online') as online:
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
    if not online.passed:
        return not_run(t, 'userrun_cli', 'the CLI as the container user, and root\'s refusal: no daemon online')
    cli_steps(t, peer, box, '--user container', 'userrun-inbox-foreign', user=USER)
    root_refused(t, box, peer)
