"""G-07: a stock container without systemd becomes a Paperboat machine that survives a restart."""
import contextlib
import re
import shlex
import types

from e2e.core import config, platforms as P
from e2e.core.meta import golden
from e2e.fixtures import build, devices
from e2e.suites.golden import common, daemon_start, g13_ssh, lifecycle, sshsetup

SIZE = 1 << 20
USER = 'pbuser'
RUN_UID = 4711  # `docker run --user`: no account in the image has it
BARE = f'{RUN_UID}:{RUN_UID}'
FOREIGN_UID = 4242  # nobody in either container: what the sabotage gives the inbox to
ROOT_RUNTIME = '/var/lib/paperboat/user/runtime'  # statedir.RuntimeDir() in the system layout root's foreground
# supervisor runs: the machine registration and runtime identity live here (cli/internal/hostruntime/statedir)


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
        asserts=['installing in the stock image, with a build copied in, pb pair without a token names '
                 '--enrollment-token',
                 'pb daemon --foreground with the one-shot token enrolls and serves',
                 'the account sees the machine Online', 'pb exec from another machine returns output and exit code 7',
                 'pb send from another machine puts the same bytes in the inbox',
                 'after docker restart, pb daemon --foreground without a token serves again as the same machine, '
                 'and exec works',
                 'pb ssh from another machine into the stock container returns output and exit code 37, through the '
                 'sshd pb daemon --foreground sets up; after docker restart it does so with the host identity trusted '
                 'before',
                 'pb daemon start in the stock container, without systemd, starts the daemon detached and the machine comes '
                 'back Online; run again it says the daemon already runs and leaves the same host child process',
                 'non-root: an ordinary user who may sudo can install the one system pb (the published installer, without a '
                 'terminal, names pb login); '
                 'pb login run by that user, approved in the browser, alone makes the account list the machine Online; '
                 'pb exec and pb ssh work from the user to another machine, and from that machine to the user\'s, as '
                 'that user',
                 'non-root: in a fresh `docker run --user` container, pb daemon --foreground run by that user with the '
                 'one-shot token brings the machine Online',
                 'stock container, as root: pb send run from inside the container by two separate docker execs puts the '
                 'same bytes in the inbox both times, served both times by the same host child process of root\'s own '
                 'foreground daemon; '
                 'root\'s pb inbox path works and the inbox belongs to root',
                 '--user container: pb inbox path and pb send work as the container\'s user',
                 '--user container, its user id without an account: a page on another machine opens at its 127.100 address, '
                 'and at its https name in a command Paperboat runs there; another user id in the container is refused and '
                 'pb doctor names it; pb exec from the other machine answers as that user id; pb doctor says why pb ssh '
                 'cannot reach it'],
        timeout=3000, needs=['account', 'devices:4'],  # long enough for every part to run when several fail
        breaks={'state-lost': 'the daemon state in /var/lib/paperboat/user/runtime is gone after the restart',
                'service-send-altered': 'stock container: the file root sent is changed in the receiving inbox',
                'send-daemon-killed': 'stock container: the daemon that served the first send is killed before the second',
                'ssh-daemon-stopped': 'stock container: the daemon is stopped when pb ssh first connects',
                'root-inbox-foreign': 'stock container: a third user owns the inbox when root asks for its path',
                'userrun-origin-stopped': '--user container: the page on the other machine is stopped before it is opened',
                'userrun-caller-own': '--user container: the user id to be refused is the one Paperboat runs as',
                'userrun-inbox-foreign': '--user container: a third user owns the inbox its own user asks about'})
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

    if not devices.published():
        # a build is copied in: without a token pb pair asks for one, and names the flag that takes it
        with t.step('the install: pb pair without a token names --enrollment-token', independent=True):
            hint = box.pb('pair', timeout=90).output
            t.check('--enrollment-token' in hint, f'pb pair without a token does not name --enrollment-token: {hint[-1500:]!r}')

    with checked(t, 'pb daemon --foreground enrolls and the machine comes online') as online:
        started = box.pair(name, t.secret(account.enrollment_token()))
        t.equal(started.code, 0, f'pb daemon --foreground ({started.output[-2000:]})')
        machine_id = lifecycle.wait_online(t, account, name).get('id')
        box.name, box.machine_id = name, machine_id
        lifecycle.host_up(t, box)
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

    # the sshd is the one pb daemon --foreground sets up in the stock image: nothing here installs or starts one
    with t.step('pb ssh', independent=True):
        sabotaged = t.broken('ssh-daemon-stopped')
        if sabotaged:
            box.daemon_stop()
        try:
            ssh_works(t, peer, box)
        finally:
            if sabotaged:
                box.daemon_start()  # only this step is sabotaged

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

    stock_cli(t, peer, box)

    with checked(t, 'state survives docker restart') as restarted:
        box.restart_container()
        if t.broken('state-lost'):
            box.sh(f'rm -rf {ROOT_RUNTIME}').ok()
        again = box.start_daemon(timeout=120)
        t.equal(again.code, 0, f'pb daemon --foreground after the restart, without a token ({again.output[-2000:]})')
        item = lifecycle.wait_online(t, account, name)
        t.equal(item.get('id'), machine_id, 'the same machine after the restart')
        lifecycle.host_up(t, box)

    if restarted.passed:
        with t.step('the account lists the same machines after the restart', independent=True):
            # the non-root part has added nothing yet
            t.equal(sorted(m.get('alias') for m in account.machines()), sorted([name, peer.name]),
                    'machines of the account after the restart')
        with t.step('pb exec after the restart', independent=True):
            exec_works('pb exec after the restart')
        with t.step('pb ssh after the restart', independent=True):
            ssh_still_works(t, peer, box)
    else:
        not_run(t, 'root_after_restart', 'the machine list and pb exec after the restart: the daemon did not come back')

    if sending.passed:
        with t.step('the received file survives the restart', independent=True):
            t.check(box.exists(arrived) and box.sha256(arrived) == digest, 'the received file did not survive the restart')
    else:
        not_run(t, 'root_file_after_restart', 'no file was received to look for after the restart')

    if restarted.passed:
        # last of the root part: it stops the foreground daemon the harness started and leaves a detached one
        with t.step('pb daemon start (no systemd) starts the daemon detached, and a second one changes nothing', independent=True):
            daemon_start.check(t, account, box, name)


def uid_of(box, path):
    done = box.sh(f'stat -c %u {shlex.quote(path)}', timeout=60)
    return done.stdout.strip() if done.code == 0 else 'unknown'


def daemon_user(box):
    """(the host child's uid, what host_state said)."""
    host = box.host_state()
    return uid_of(box, f'/proc/{host["pid"]}') if host['pid'] else 'unknown', host['detail']


def acting(box, user):
    """docker exec's default (root) when `user` is None, else that account."""
    return box.as_user(user) if user else contextlib.nullcontext()


def inbox_step(t, box, where, who, inbox_break, user=None):
    """pb inbox path, run by root (`user` None) or by the user the daemon runs as: the daemon is that same user, and the
    inbox belongs to it."""
    def inbox_path():
        """(result, the directory pb names: its answer, or the one its refusal is about)."""
        result = box.pb('inbox', 'path', '--json', timeout=90)
        if result.code == 0:
            return result, common.payload(common.document(result.stdout)).get('path', '')
        named = re.search(r'Inbox folder (/[^"]*?) cannot be used', result.output)
        return result, named[1] if named else ''

    def give(directory, uid):
        box.sh(f'chown {uid} {shlex.quote(directory)}', timeout=60, user='root' if user else None).ok()

    with t.step(f'{where}: pb inbox path {who}', independent=True), acting(box, user):
        cli_uid = box.sh('id -u', timeout=60).ok().stdout.strip()
        daemon_uid, detail = daemon_user(box)
        result, directory = inbox_path()
        was = ''
        if t.broken(inbox_break):
            t.check(directory, f'no inbox directory to sabotage: {result.output[-600:]}')
            was, named = uid_of(box, directory), directory
            give(named, FOREIGN_UID)
            result, directory = inbox_path()
        try:
            owner = uid_of(box, directory) if directory else 'unknown'
            uids = f'CLI id -u={cli_uid}; host child uid={daemon_uid}; inbox {directory or "(not named)"} stat -c %u={owner}'
            t.note(f'uids_{where.split()[0].strip("-")}_{user or "root"}', uids)
            t.equal(cli_uid, daemon_uid if user else '0', f'the uid the CLI runs as ({uids})')
            t.check(daemon_uid != 'unknown', f'no host child process to name the user of: {uids}; {detail}')
            t.equal(daemon_uid, cli_uid, f'the daemon runs as the CLI\'s own user ({uids})')
            t.equal(result.code, 0, f'pb inbox path {who} ({uids}): {result.output[-900:]}')
            t.check(directory.startswith('/'), f'pb inbox path names no directory ({uids})')
            t.equal(owner, daemon_uid, f'the inbox belongs to the daemon\'s user ({uids})')
        finally:
            if was.isdigit():
                give(named, was)  # only this step is sabotaged


def send_file(t, peer, box, run_send, who):
    """A file made in the box is sent to another machine by `run_send(*pb arguments)`. -> (its name, its hash)."""
    filename = f'{t.unique("g07cli")}.bin'
    source = box.path(box.workdir, filename)
    digest = common.random_file(box, source, SIZE)
    sent = run_send('send', source, '--to', peer.name, '--json')
    t.equal(sent.code, 0, f'pb send {who}: {sent.output[-1500:]}')
    return filename, digest


def arrives(t, peer, filename, digest, altered=None):
    """The same bytes are in the other machine's inbox. Sabotage `altered`: the file is changed where it arrived."""
    inbox = common.pb_json(t, peer, 'inbox', 'path', '--json', timeout=90).get('path', '')
    arrived = peer.path(inbox, filename)

    def delivered():
        assert peer.exists(arrived), f'{arrived} is not there'
        return True
    t.wait_until(delivered, 90, 'the sent file in the other machine\'s inbox', interval=3)
    if altered and t.broken(altered):
        peer.sh(f'echo changed >> {shlex.quote(arrived)}', timeout=60).ok()
    t.equal(peer.sha256(arrived), digest, 'sha256 of the sent file')


def send_step(t, peer, box, where, who, user, altered=None, before=None, once_sent=None):
    """pb send to another machine, run by `user` (None: root, as a docker exec of its own): the same bytes arrive.
    `before` runs first; `once_sent` runs after the send, before its bytes are judged."""
    with t.step(f'{where}: pb send {who}', independent=True):
        if before:
            before()

        def run_send(*arguments):
            result = box.pb(*arguments, timeout=300)
            if once_sent:
                once_sent()
            return result
        with acting(box, user):
            filename, digest = send_file(t, peer, box, run_send, who)
        arrives(t, peer, filename, digest, altered=altered)


# What serves root's pb send in the stock container is the host child of root's foreground supervisor: `pb daemon
# --foreground` is paperboatd, the one service, and the local daemon runs only inside its host child, `pb daemon
# __host`, serving the work socket (cli/internal/daemoncmd/paperboatd_command.go, host_child.go). One line per such
# process of a uid: its pid and its start time (/proc/<pid>/stat field 22, counted after the command's closing
# parenthesis, which may hold spaces). argv[1] to argv[3] are compared (sed -n "2,4p", as ContainerDevice.HOST), so
# the host child's `worker` child, with a fourth argument, never matches, and neither does the shell running this.
SEND_DAEMONS = ('for p in /proc/[0-9]*; do '
                '[ "$(tr "\\0" "\\n" < "$p/cmdline" 2>/dev/null | sed -n "2,4p" | tr "\\n" " ")" = "daemon __host " ] '
                '|| continue; [ "$(stat -c %u "$p" 2>/dev/null)" = {uid} ] || continue; '
                'echo "${{p#/proc/}} $(sed "s/.*) //" "$p/stat" 2>/dev/null | cut -d" " -f20)"; done; true')


def send_daemons(box, uid=0):
    """[(pid, start time)] of the `pb daemon __host` host-child processes of `uid`: root's own, by default."""
    listed = box.sh(SEND_DAEMONS.format(uid=uid), timeout=60).ok().stdout.split('\n')
    return [tuple(int(word) for word in line.split()) for line in listed if len(line.split()) == 2]


def the_send_daemon(t, box, when):
    found = send_daemons(box)
    t.check(len(found) == 1, f'{when}: want one `pb daemon __host` process of root, (pid, start): {found}')
    return found[0]


def same_send_daemon(t, box, first):
    """The daemon alive now is the very process that was alive after the first send: same pid and same start time, so a
    reused pid does not pass."""
    t.check(first, 'no daemon was recorded after the first send: nothing to compare with')
    now = send_daemons(box)
    t.check(now == [first], f'the daemon after the first send did not survive: it was (pid, start) {first}, and after '
                            f'the second send root has {now}')


def stock_cli(t, peer, box):
    """The stock container's root: its pb reads the inbox path and sends from inside the container, twice from separate
    docker execs, both times served by the same daemon process."""
    inbox_step(t, box, 'stock container', 'as root', 'root-inbox-foreign')
    first = []  # the daemon that is alive once the first send's exec has ended

    def remember():
        first.append(the_send_daemon(t, box, 'after the first send'))
        t.note('send_daemon', f'after the first send: pid {first[0][0]}, started at {first[0][1]}')

    def kill_it():
        if t.broken('send-daemon-killed'):
            t.check(first, 'no daemon was recorded after the first send: nothing to kill')
            pid = first[0][0]
            box.sh(f'kill -9 {pid} && i=0; while [ -d /proc/{pid} ] && [ "$(cut -d" " -f3 /proc/{pid}/stat)" != Z ] '
                   '&& [ "$i" -lt 50 ]; do sleep 0.1; i=$((i+1)); done', timeout=60).ok()

    send_step(t, peer, box, 'stock container', 'as root, from inside the container', None,
              altered='service-send-altered')
    with t.step('stock container: the daemon that served pb send outlives its docker exec', independent=True):
        remember()
    # a docker exec of its own, served by the same daemon: pb would start another if the first had not survived
    send_step(t, peer, box, 'stock container', 'as root, again from a new docker exec', None, before=kill_it,
              once_sent=lambda: same_send_daemon(t, box, first[0] if first else None))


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


def ssh_still_works(t, client, target):
    """pb ssh answers with the host identity the client already trusts: nothing is trusted here, so a host key that
    the restart changed fails."""
    marker = t.unique('ssh')

    def reply():
        answer = g13_ssh.remote_ssh(client, target, f'echo {marker}; exit 37')
        assert answer.code == 37 and marker in answer.stdout.split(), \
            f'exit {answer.code}: {(answer.stderr or answer.stdout)[-600:]}'
        return True
    t.wait_until(reply, g13_ssh.KEY_BOUND, 'pb ssh: the output and exit 37, trusting nothing new', interval=5)


def install_as_user(t, box):
    if devices.published():
        done = devices.published_install(t, box, config.install_url(), user=USER)  # no terminal: must not wait
    else:
        done = box.install_build_as_user(build.manifest(), USER)
    t.equal(done.code, 0, f'install as an ordinary user ({done.output[-1500:]})')
    path = f'/home/{USER}/.local/bin/pb'  # their own: nothing asks for an administrator
    binary = box.sh(f'ls {path}', timeout=60)
    t.equal(binary.code, 0, f'pb is not at {path}: {done.output[-800:]}')
    system = box.sh('test ! -e /usr/local/bin/pb', timeout=60)
    t.equal(system.code, 0, f'the install also put a pb in /usr/local/bin: {done.output[-800:]}')
    box.pb_path = binary.stdout.strip()
    return done


def added_online(account, before):
    """The machine the account lists now that it did not list `before`, once it is Online."""
    new = [m for m in account.machines() if m.get('id') not in before]
    online = [m for m in new if m.get('online') is True]
    assert online, f'machines added: {[(m.get("alias"), m.get("online"), m.get("state")) for m in new]}'
    return online[0]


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
    """The other non-root way in: a fresh container started with `docker run --user`, whose user id
    has no account, as in Kubernetes, and runs `pb daemon --foreground` (docker exec here, as the root part starts its daemon)."""
    with t.setup('name the third container'):
        box.hostname = t.unique('g07fg')
        box.run_uid = RUN_UID

    with checked(t, 'non-root: pb daemon --foreground as an ordinary user brings a fresh machine Online') as online:
        if devices.published():
            done = devices.published_install(t, box, config.install_url(), user=BARE)
        else:
            done = box.install_build_as_uid(build.manifest(), BARE)
        t.equal(done.code, 0, f'install as a user id without an account ({done.output[-1500:]})')
        before = {m.get('id') for m in account.machines()}
        box.launch_user_foreground(BARE, t.secret(account.enrollment_token()))

        def serving():
            code = box.foreground_exit()
            assert code is None, f'pb daemon --foreground ended with {code}: {box.daemon_log(60)[-1500:]}'
            return added_online(account, before)
        item = t.wait_until(serving, devices.ONLINE_TIMEOUT, 'the foreground machine Online', interval=3)
        box.name, box.machine_id = item.get('alias') or item.get('name'), item.get('id')
        t.check(box.foreground_exit() is None, f'pb daemon --foreground stopped: {box.daemon_log(60)[-1500:]}')
        lifecycle.host_up(t, box)
    if not online.passed:
        return not_run(t, 'userrun_cli', 'the CLI as the container user: no daemon online')
    inbox_step(t, box, '--user container', 'as the container user', 'userrun-inbox-foreign', user=BARE)
    send_step(t, peer, box, '--user container', 'as the container user', BARE)
    local_access(t, peer, box)


def local_access(t, peer, box):
    """What a container without root has no firewall rules for: other machines' addresses and names, for its own user id
    alone."""
    body = t.unique('page')
    with t.setup('serve a page on the other machine'):
        port = peer.serve_http(body)
    if t.broken('userrun-origin-stopped'):
        peer.stop_http(port)

    def address():
        found = re.search(r'127\.100\.\d+\.\d+', box.pb('resolve', peer.name, timeout=60).output)
        assert found, 'pb resolve names no 127.100 address'
        return found[0]

    with box.as_user(BARE):
        with t.step('--user container: the other machine\'s page opens at its 127.100 address', independent=True):
            def opens():
                got = box.sh(f'curl -sS -m 10 http://{address()}:{port}/', timeout=60)
                assert got.stdout.strip() == body, f'exit {got.code}: {got.output[-400:]}'
                return True
            t.wait_until(opens, 90, 'the page at the 127.100 address', interval=3)

        with t.step('--user container: the page opens at its https name in a command Paperboat runs', independent=True):
            def named():
                domain = re.search(r'\*\.([a-z0-9.-]+) works', box.pb('trust', timeout=60).output)
                assert domain, 'pb trust does not say that https works in what Paperboat starts'
                url = f'https://{port}.{peer.name}.{domain[1]}/'
                got = box.pb('exec', box.name, '--', 'curl', '-sS', '-m', '10', url, timeout=90)
                assert got.stdout.strip() == body, f'exit {got.code}: {got.output[-400:]}'
                return True
            t.wait_until(named, 90, 'the page at the https name', interval=3)

        with t.step('--user container: another user id is refused, and pb doctor names it', independent=True):
            stranger = BARE if t.broken('userrun-caller-own') else f'{FOREIGN_UID}:{FOREIGN_UID}'
            got = box.sh(f'curl -sS -m 10 http://{address()}:{port}/', timeout=60, user=stranger)
            t.check(got.code != 0 and body not in got.output, f'user id {stranger} reached the other machine: {got.output[-400:]}')
            doctor = box.pb('doctor', timeout=90).output
            t.check(f'user id {FOREIGN_UID}' in doctor, f'pb doctor does not name the refused user id: {doctor[-1200:]}')

        with t.step('--user container: pb doctor says why pb ssh cannot reach it', independent=True):
            doctor = box.pb('doctor', timeout=90).output
            t.check(f'{RUN_UID} has none in /etc/passwd' in doctor, f'pb doctor does not name the missing account: {doctor[-1200:]}')

    with t.step('--user container: pb exec from the other machine answers as its user id', independent=True):
        def as_the_uid():
            result = peer.pb('exec', box.name, '--timeout', '60s', '--', 'id', '-u', timeout=120)
            assert result.code == 0 and result.stdout.strip() == str(RUN_UID), f'exit {result.code}: {result.output[-800:]}'
            return True
        t.wait_until(as_the_uid, 90, 'pb exec to the container: its user id', interval=5)
