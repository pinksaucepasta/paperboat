"""G-11: pb home, pb new, detach, session list, session attach back into the same shell and directory."""
import re

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.suites.golden import common

DETACH = '~.'  # ssh-style escape, read at the start of a line (connect_escape.go)


def say(shell_windows, label, value_posix, value_windows):
    """A command whose output PB_<label>_<value> never appears in the echoed command line itself."""
    if shell_windows:
        return f'echo PB_^{label}_{value_windows}\r'
    return f"printf 'PB_%s_%s\\n' {label} {value_posix}\r"


def ready(t, process, windows, token):
    """The remote shell takes input: it runs a command and prints what only running it can print."""
    if windows:
        process.expect(r'>', 90)  # cmd.exe's prompt: typing earlier is discarded by ConPTY
        t.pause(2, 'ConPTY must draw the prompt before it accepts input')
    process.send(say(windows, 'READY', token, token))
    process.expect(f'PB_READY_{token}', 90)


def detach(t, process):
    process.send('\r')
    t.pause(0.5, 'the escape is read only at the start of a line')
    for key in DETACH:  # as typed: pb arms ~ only when it arrives alone (a pasted '~.' is plain input)
        process.send(key)
        t.pause(0.2, 'each detach key is a keystroke of its own')
    result = process.wait(30)  # not detaching at all stops the row: attach would then prove nothing
    with t.step('a detach exits 0', independent=True):  # the session goes on being checked whatever pb returned
        t.equal(result.code, 0, 'exit code of a detach')


@golden('G-11', title='pb home, pb new, detach, list, attach resumes the same shell and cwd', platforms=P.HOSTS,
        asserts=['`pb` in a terminal shows the home screen and can be left',
                 '`pb new` gives a shell prompt; Enter ~ . detaches with exit 0',
                 '`pb session list` holds exactly the new session',
                 '`pb session attach` resumes the same shell (a variable survives) in the same directory'],
        timeout=900, needs=['account', 'devices:1'],
        breaks={'shell-exited': 'the shell is exited instead of detached, so there is no session to resume'})
def run(t):
    account = t.account()
    machine = common.single(t, account)
    windows = machine.is_windows
    folder = machine.workdir
    name = t.unique('s')

    with t.step('pb home in a terminal'):
        home = machine.spawn_pb(pty=True)
        home.expect(r'(?i)(new terminal|new session|machines|sessions)', 60)
        home.send('\x03')
        home.wait(30)

    with t.step('pb new gives a shell prompt'):
        first = machine.spawn_pb('new', '--name', name, '--status-bar', 'off', pty=True)
        token = t.unique('r').replace('-', '')
        ready(t, first, windows, token)
        nonce = t.unique('v').replace('-', '')
        if windows:
            first.send(f'cd /d "{folder}"\r')
            first.send(f'set PB_DURABLE={nonce}\r')
        else:
            first.send(f'cd {common.quoted(machine, folder)} && PB_DURABLE={nonce}\r')
        first.send(say(windows, 'SET', '"$PB_DURABLE"', '%PB_DURABLE%'))
        first.expect(f'PB_SET_{nonce}', 30)

    with t.step('detach'):
        if t.broken('shell-exited'):
            first.send('exit\r')
            first.wait(60)
        else:
            detach(t, first)

    with t.step('pb session list shows the detached session'):
        def listed():
            value = common.pb_json(t, machine, 'session', 'list', machine.name, '--json')
            found = [session for session in value['sessions'] if session.get('name') == name]
            assert len(found) == 1, f'sessions named {name}: {len(found)} of {len(value["sessions"])}'
            return found[0]
        session = t.wait_until(listed, 30, f'one session named {name}', interval=3)

    with t.step('pb session attach resumes the same shell in the same directory'):
        again = machine.spawn_pb('session', 'attach', machine.name, session['id'], '--status-bar', 'off', pty=True)
        ready(t, again, windows, t.unique('r').replace('-', ''))
        again.send(say(windows, 'BACK', '"$PB_DURABLE"', '%PB_DURABLE%'))
        again.expect(f'PB_BACK_{nonce}', 30)
        again.send(say(windows, 'CWD', '"$(pwd -P)"', '%CD%'))
        match = again.expect(r'PB_CWD_([^\r\n\x1b]+)', 30)
        leaf = re.split(r'[\\/]', folder.rstrip('\\/'))[-1]
        t.check(leaf in match[1], f'the reattached shell is in {match[1]!r}, not in the directory it was left in ({leaf})')
        detach(t, again)
