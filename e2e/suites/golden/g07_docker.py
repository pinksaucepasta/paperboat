"""G-07: a stock container without systemd becomes a Paperboat machine that survives a restart."""
import contextlib
import json
import re
import shlex
import types

from e2e.core import config, platforms as P
from e2e.core.meta import golden
from e2e.fixtures import build, devices
from e2e.suites.golden import common, daemon_start, g13_ssh, lifecycle, sshsetup

SIZE = 1 << 20
USER = 'pbuser'
SERVICE_USER = 'paperboat'  # what the stock container's hostd runs as
# The command a refusal of root prints, `docker exec <flags> <container> pb ...`. Only these flags are taken: they go
# onto a command line on the Docker host.
PRINTED_COMMAND = re.compile(r'`docker exec((?: -[it]+| -u [a-z0-9_-]+| -e HOME=[A-Za-z0-9_./-]+)+) <[a-z]+> pb\b')
RUN_UID = 4711  # `docker run --user`
FOREIGN_UID = 4242  # nobody in either container: what the sabotage gives the inbox to
ROOT_STATE = '/root/.local/state/paperboat'  # root's own pb state: in the --user box only refused commands write it
# all that a refused command leaves there, as `<kind> <path under ROOT_STATE>` (the first is the directory itself)
REFUSAL_LEAVINGS = re.compile(r'd |d /run|d /diagnostics|f /diagnostics/writer\.lock|'
                              r'f /diagnostics/events-[0-9]+-[0-9]+\.ndjson')
# one line per entry of ROOT_STATE, nothing when it is not there; a link or anything odd is its own kind
LIST_ROOT_STATE = ('[ -e {root} ] || [ -L {root} ] || exit 0; find {root} | while IFS= read -r p; do '
                   'if [ -L "$p" ]; then k=l; elif [ -d "$p" ]; then k=d; elif [ -f "$p" ]; then k=f; else k=o; fi; '
                   'echo "$k ${{p#{root}}}"; done')
# the product's refusal of root in the --user container, word for word (cli/cmd/pb/container_root_guard_linux.go)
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
                 'pb ssh from another machine into the stock container returns output and exit code 37, through the '
                 'sshd pb daemon --foreground sets up; after docker restart it does so with the host identity trusted '
                 'before',
                 'pb daemon start in the stock container, without systemd, starts the daemon detached and the machine comes '
                 'back Online; run again it says the daemon already runs and leaves the same hostd process',
                 'non-root: an ordinary user can install (the published installer, without a terminal, names pb login); '
                 'pb login run by that user, approved in the browser, alone makes the account list the machine Online; '
                 'pb exec and pb ssh work from the user to another machine, and from that machine to the user\'s, as '
                 'that user',
                 'non-root: in a fresh `docker run --user` container, pb daemon --foreground run by that user with the '
                 'one-shot token brings the machine Online',
                 'stock container, whose hostd runs as paperboat: root\'s pb login and pb send are refused with a '
                 'docker exec command that runs pb as paperboat, and pb send run exactly that way works with no pb '
                 'login, twice, from separate execs, served both times by the same process of paperboat\'s own daemon; '
                 'root\'s pb inbox path works and the inbox stays paperboat\'s',
                 '--user container: pb inbox path and pb send work as the container\'s user; pb login, send and inbox '
                 'as root are each refused, naming the daemon\'s user and uid'],
        timeout=3000, needs=['account', 'devices:4'],  # long enough for every part to run when several fail
        breaks={'state-lost': 'the daemon state in /var/lib/paperboat is gone after the restart',
                'service-send-altered': 'stock container: the file paperboat sent is changed in the receiving inbox',
                'send-daemon-killed': 'stock container: the daemon that served the first send is killed before the second',
                'ssh-daemon-stopped': 'stock container: the daemon is stopped when pb ssh first connects',
                'root-inbox-foreign': 'stock container: a third user owns the inbox when root asks for its path',
                'userrun-inbox-foreign': '--user container: a third user owns the inbox its own user asks about',
                'root-login-accepted': 'stock container: no refusal (pb auth status runs in place of root\'s pb login)',
                'root-send-accepted': 'stock container: no refusal (paperboat runs root\'s pb send)',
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
    """(hostd's uid, what hostd_state said)."""
    hostd = box.hostd_state()
    return uid_of(box, f'/proc/{hostd["pid"]}') if hostd['pid'] else 'unknown', hostd['detail']


def acting(box, user):
    """docker exec's default (root) when `user` is None, else that account."""
    return box.as_user(user) if user else contextlib.nullcontext()


def inbox_step(t, box, where, who, inbox_break, user=None):
    """pb inbox path against a daemon that is not root, by root (`user` None) or by the user the daemon runs as."""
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
            uids = f'CLI id -u={cli_uid}; hostd uid={daemon_uid}; inbox {directory or "(not named)"} stat -c %u={owner}'
            t.note(f'uids_{where.split()[0].strip("-")}_{user or "root"}', uids)
            t.equal(cli_uid, daemon_uid if user else '0', f'the uid the CLI runs as ({uids})')
            t.check(daemon_uid not in ('0', 'unknown'), f'this step needs a daemon that is not root: {uids}; {detail}')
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


def send_step(t, peer, box, where, who, user):
    """pb send to another machine by `user`, the one the daemon runs as: the same bytes arrive."""
    with t.step(f'{where}: pb send {who}', independent=True):
        with box.as_user(user):
            filename, digest = send_file(t, peer, box, lambda *a: box.pb(*a, timeout=300), who)
        arrives(t, peer, filename, digest)


def printed_flags(message):
    """The `docker exec` flags of the command a refusal prints to run pb as paperboat, or None."""
    for found in PRINTED_COMMAND.finditer(message or ''):
        words = found[1].split()
        if ('-u', SERVICE_USER) in zip(words, words[1:]):
            return [word for word in words if not re.fullmatch(r'-[it]+', word)]  # no terminal here
    return None


# What serves the service user's pb send in the stock container is that user's own daemon, not the foreground one: with
# no systemd, pb starts `pb daemon --config ... --server ...` detached, and a later pb starts another if it is gone
# (cli/internal/hostruntime/service/detached_controller_linux.go). One line per such process of a uid: its pid and its
# start time (/proc/<pid>/stat field 22, counted after the command's closing parenthesis, which may hold spaces).
SEND_DAEMONS = ('for p in /proc/[0-9]*; do '
                '[ "$(tr "\\0" "\\n" < "$p/cmdline" 2>/dev/null | sed -n "2,3p" | tr "\\n" " ")" = "daemon --config " ] '
                '|| continue; [ "$(stat -c %u "$p" 2>/dev/null)" = {uid} ] || continue; '
                'echo "${{p#/proc/}} $(sed "s/.*) //" "$p/stat" 2>/dev/null | cut -d" " -f20)"; done; true')


def send_daemons(box):
    """[(pid, start time)] of the service user's own daemon, asked by a docker exec of its own."""
    uid = int(box.sh(f'id -u {SERVICE_USER}', timeout=60).ok().stdout.strip())
    listed = box.sh(SEND_DAEMONS.format(uid=uid), timeout=60).ok().stdout.split('\n')
    return [tuple(int(word) for word in line.split()) for line in listed if len(line.split()) == 2]


def the_send_daemon(t, box, when):
    found = send_daemons(box)
    t.check(len(found) == 1, f'{when}: want one `pb daemon --config` process of {SERVICE_USER}, (pid, start): {found}')
    return found[0]


def same_send_daemon(t, box, first):
    """The daemon alive now is the very process that was alive after the first send: same pid and same start time, so a
    reused pid does not pass."""
    t.check(first, 'no daemon was recorded after the first send: nothing to compare with')
    now = send_daemons(box)
    t.check(now == [first], f'the daemon after the first send did not survive: it was (pid, start) {first}, and after '
                            f'the second send {SERVICE_USER} has {now}')


def printed_send_step(t, peer, box, flags, how, altered=None, once_sent=None, before=None):
    """`docker exec <the printed flags> <container> pb send ...` and nothing of the harness's: no shell, PATH or HOME of
    its own."""
    with t.step(f'stock container: pb send run {how}', independent=True):
        t.check(flags, f'no refusal printed a docker exec command that runs pb as {SERVICE_USER}')
        prefix = f'exec {" ".join(flags)} {box.container} pb'

        def run_send(*arguments):
            command = f'{prefix} {" ".join(shlex.quote(str(a)) for a in arguments)}'
            result = box._docker(command, timeout=300)
            result.command = f'docker {command}'
            box._log(result)
            if once_sent:
                once_sent()  # before the send itself is judged: a daemon that did not survive is the reason to give
            return result
        if before:
            before()
        filename, digest = send_file(t, peer, box, run_send, f'by docker {prefix}')
        arrives(t, peer, filename, digest, altered=altered)


def stock_cli(t, peer, box):
    """The stock container, whose hostd is not root: root reads the Inbox path; its pb login and pb send are refused,
    and the command the refusal prints sends."""
    box.plain_users.add(SERVICE_USER)  # for the sabotage that lets paperboat run root's command
    inbox_step(t, box, 'stock container', 'as root, the daemon not root', 'root-inbox-foreign')
    send_refusal = root_send_refused(t, peer, box)
    login_refusal = root_login_refused(t, box)
    flags = printed_flags(send_refusal) or printed_flags(login_refusal)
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

    printed_send_step(t, peer, box, flags, 'the way root\'s refusal says', altered='service-send-altered')
    with t.step('stock container: the daemon that served pb send outlives its docker exec', independent=True):
        remember()
    # a docker exec of its own, served by the same daemon: pb would start another if the first had not survived
    printed_send_step(t, peer, box, flags, 'that way again, from a new docker exec', before=kill_it,
                      once_sent=lambda: same_send_daemon(t, box, first[0] if first else None))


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


def stock_refusal_problem(result):
    """None when pb failed and its JSON error message prints a `docker exec` command that runs pb as paperboat."""
    if result.code == 0:
        return f'must be refused, and exited 0: {result.output[-500:]}'
    got = error_message(result)
    if not printed_flags(got):
        return (f'the JSON error message prints no docker exec command that runs pb as {SERVICE_USER}: {got!r}: '
                f'{result.output[-500:]}')
    return None


def hide_links(t, result):
    """A pb login that was not refused printed a link that approves a sign-in: registered, so that no later message
    quoting a cut part of the output can show it."""
    for quoted in re.findall(r'"approval_url"\s*:\s*("(?:[^"\\]|\\.)*")', result.output):
        t.secret(json.loads(quoted))
    return result


def root_login_refused(t, box):
    """Nobody approves a sign-in here: the refusal has to come by itself. -> its message, if refused."""
    message = None
    with t.step('stock container: pb login as root is refused, naming the service user', independent=True):
        command = ('auth', 'status') if t.broken('root-login-accepted') else ('login', '--no-browser')
        result = hide_links(t, box.pb(*command, '--json', timeout=60))
        problem = stock_refusal_problem(result)
        t.check(not problem, f'pb login as root: {problem}')
        message = error_message(result)
    return message


def root_send_refused(t, peer, box):
    """-> the refusal's message, if refused."""
    message = None
    with t.step('stock container: pb send as root is refused, naming the service user', independent=True):
        source = box.path(box.workdir, f'{t.unique("g07refused")}.bin')
        common.random_file(box, source, 1024)
        with acting(box, SERVICE_USER if t.broken('root-send-accepted') else None):
            result = box.pb('send', source, '--to', peer.name, '--json', timeout=120)
        problem = stock_refusal_problem(hide_links(t, result))
        t.check(not problem, f'pb send as root: {problem}')
        message = error_message(result)
    return message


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
                problem = refusal_problem(hide_links(t, box.pb(*command, '--json', timeout=60)), want)
                if problem:
                    problems.append(f'pb {command[0]} as root: {problem}')
        t.check(not problems, ' | '.join(problems))


def root_state(box):
    """['<kind> <path under ROOT_STATE>', ...], [] when root has no pb state."""
    return box.sh(LIST_ROOT_STATE.format(root=ROOT_STATE), timeout=60).ok().stdout.splitlines()


def remove_refusal_diagnostics(t, box, before):
    """In the --user box, root's state is there only because this row ran pb as root to see it refused, and the user's
    own `pb uninstall` cannot remove root's files. So the harness takes back exactly that, after seeing that it is
    nothing but those commands' diagnostics: file by file, then the emptied directories. Anything else stays, for the
    uninstall check to find."""
    with t.step('--user container: the harness removes what the refused root commands left, their diagnostics only',
                independent=True):
        t.check(not before, f'{ROOT_STATE} was there before root\'s refused commands, so it is not theirs: {before}')
        found = root_state(box)
        other = [entry for entry in found if not REFUSAL_LEAVINGS.fullmatch(entry)]
        t.check(not other, f'{ROOT_STATE} holds more than the refused commands\' diagnostics, nothing removed: {other}')
        if not found:
            return t.note('root_state_userfg', 'the refused commands left no state of root\'s')
        paths = {kind: [shlex.quote(ROOT_STATE + entry[2:]) for entry in found if entry[0] == kind] for kind in 'fd'}
        remove = [f'rm -- {" ".join(paths["f"])}'] if paths['f'] else []
        remove.append(f'rmdir -- {" ".join(sorted(paths["d"], key=len, reverse=True))}')  # deepest first
        box.sh(' && '.join(remove), timeout=60).ok()
        t.check(not root_state(box), f'{ROOT_STATE} is still there: {root_state(box)}')
        t.note('root_state_userfg', f'removed what the refused commands left: {found}')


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
    inbox_step(t, box, '--user container', 'as the container user', 'userrun-inbox-foreign', user=USER)
    send_step(t, peer, box, '--user container', 'as the container user', USER)
    before = root_state(box)
    root_refused(t, box, peer)
    remove_refusal_diagnostics(t, box, before)
