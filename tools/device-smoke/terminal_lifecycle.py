#!/usr/bin/env python3
"""Qualify a named terminal's normal interactive behavior without printing its output."""
import argparse
import errno
import fcntl
import hashlib
import json
import os
from pathlib import Path
import pty
import re
import select
import shlex
import signal
import struct
import subprocess
import sys
import termios
import tempfile
import time
import uuid

from pairing_lifecycle import command_diagnostic
from exec_lifecycle import run as run_pb_exec
from install_lifecycle import registration
from machine_lifecycle import machine, restore_all
from session_cleanup import cleanup
import windows_target
import winhost


# A Windows shell's default prompt, cmd.exe (C:\dir>) or PowerShell (PS C:\dir>), once ConPTY's escapes are removed.
WINDOWS_PROMPT = re.compile(rb'[A-Za-z]:\\[^<>:"|?*\r\n\x1b\x07]*>')
TERMINAL_ESCAPES = re.compile(rb'\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b\[[0-?]*[ -/]*[@-~]|\x1b[78=>]')


def wait_windows_shell(terminal, timeout=180):
    """A held terminal on a Windows target is ready only when its shell answers.

    Typed bytes sent before `pb connect` attaches are swallowed, and a quiet local pty (what settle() waits for) also
    happens while the remote side has not attached yet, so one blind settle plus one typed line still races. Re-send a
    marker the shell must print until it answers or the budget is spent."""
    deadline = time.monotonic() + timeout
    while True:
        token = 'PB_READY_' + uuid.uuid4().hex
        terminal.send(windows_target.typed_marker(token) + '\r')
        try:
            terminal.expect(token, timeout=min(30, max(1.0, deadline - time.monotonic())))
            return
        except RuntimeError:
            if time.monotonic() >= deadline:
                raise


class Terminal:
    def __init__(self, arguments, cwd=None, env=None):
        self.arguments = list(map(str, arguments))
        self.output = bytearray()
        self.pending = bytearray()
        self.query_buffer = bytearray()
        self.status = None
        self.pid, self.fd = pty.fork()
        if self.pid == 0:
            if cwd is not None:
                os.chdir(cwd)
            environment = dict(os.environ, TERM='xterm-256color', LC_ALL='C', **(env or {}))
            os.execvpe(self.arguments[0], self.arguments, environment)
        self.resize(24, 80)

    def resize(self, rows, columns):
        fcntl.ioctl(self.fd, termios.TIOCSWINSZ, struct.pack('HHHH', rows, columns, 0, 0))
        os.kill(self.pid, signal.SIGWINCH)

    def send(self, data):
        data = data.encode() if isinstance(data, str) else data
        deadline = time.monotonic() + 15
        while data:
            if time.monotonic() >= deadline:
                raise RuntimeError('terminal input exceeded its delivery bound')
            readable, writable, _ = select.select([self.fd], [self.fd], [], 0.1)
            if readable:
                self.drain()  # an ssh -tt hop stops reading our input once nobody reads its output
            if writable:
                count = os.write(self.fd, data[:1024])
                data = data[count:]

    def drain(self):
        """Read what the terminal printed while a send waits, keeping the tail when a flood outgrows the bounds."""
        try:
            chunk = os.read(self.fd, 65536)
        except OSError as error:
            if error.errno != errno.EIO:
                raise
            chunk = b''
        if not chunk:
            raise RuntimeError('terminal closed while its input was being delivered')
        self.answer_queries(chunk)
        self.pending.extend(chunk)
        self.output.extend(chunk)
        if len(self.output) > 4 << 20:
            del self.output[:-(1 << 20)]
            del self.pending[:-(1 << 20)]

    def answer_queries(self, chunk):
        # This fixture's virtual terminal starts at home with white on black.
        # Answer capability probes rather than leaving TTY applications blocked.
        self.query_buffer.extend(chunk)
        requests = [(b'\x1b[6n', b'\x1b[1;1R')]
        for number, colour in [(b'10', b'ffff/ffff/ffff'), (b'11', b'0000/0000/0000')]:
            reply = b'\x1b]' + number + b';rgb:' + colour + b'\x07'
            for end in [b'\x07', b'\x1b\\']:
                requests.append((b'\x1b]' + number + b';?' + end, reply))
        while True:
            matches = [(self.query_buffer.find(request), request, reply)
                       for request, reply in requests if request in self.query_buffer]
            if not matches:
                break
            offset, request, reply = min(matches)
            del self.query_buffer[:offset + len(request)]
            self.send(reply)
        self.query_buffer = self.query_buffer[-16:]

    def expect(self, token, timeout=45):
        token = token.encode() if isinstance(token, str) else token
        deadline = time.monotonic() + timeout
        while token not in self.pending:
            if time.monotonic() >= deadline:
                raise RuntimeError('terminal did not produce the expected fixture output')
            if not select.select([self.fd], [], [], 0.1)[0]:
                continue
            try:
                chunk = os.read(self.fd, 65536)
            except OSError as error:
                if error.errno != errno.EIO:
                    raise
                chunk = b''
            if not chunk:
                raise RuntimeError('terminal closed before the expected fixture output')
            self.answer_queries(chunk)
            self.pending.extend(chunk)
            self.output.extend(chunk)
            if len(self.output) > 4 << 20:
                raise RuntimeError('terminal exceeded its output bound')
        end = self.pending.index(token) + len(token)
        observed = bytes(self.pending[:end])
        del self.pending[:end]
        return observed

    def settle(self, quiet=0.5):
        # Ctrl-D sent before the shell is back at its prompt is lost by the tty line
        # discipline, so wait until the shell has stopped printing.
        quiet_since = time.monotonic()
        while time.monotonic() - quiet_since < quiet:
            if select.select([self.fd], [], [], 0.1)[0]:
                try:
                    chunk = os.read(self.fd, 65536)
                except OSError as error:
                    if error.errno != errno.EIO:
                        raise
                    chunk = b''
                if not chunk:
                    return
                self.answer_queries(chunk)
                self.pending.extend(chunk)
                self.output.extend(chunk)
                quiet_since = time.monotonic()

    def wait_raw(self, timeout=60):
        """Wait until the program on the pty (ssh -tt) has put it in raw mode. Input sent earlier meets the pty's own line
        discipline: it is echoed here and its CR becomes LF, which a Windows shell does not take as Enter."""
        deadline = time.monotonic() + timeout
        while termios.tcgetattr(self.fd)[3] & (termios.ICANON | termios.ECHO):
            if time.monotonic() >= deadline:
                raise RuntimeError('terminal did not enter raw mode within %d s' % timeout)
            if select.select([self.fd], [], [], 0.05)[0]:
                self.drain()

    def wait_windows_prompt(self, timeout=90):
        """Wait until a Windows target's shell has shown its prompt: call it before the first keystroke of a new or
        reattached terminal. ConPTY echoes what is typed before the shell reads its input, but that line's Enter never runs
        it (WA6, 28 Nov: the typed marker stayed at the prompt). A reattach replays the screen, prompt included. It only
        reads: what it read stays there for expect()."""
        self.wait_raw()  # and ssh -tt on a Windows client must have its pty raw, or CR arrives as LF
        deadline = time.monotonic() + timeout
        while not WINDOWS_PROMPT.search(TERMINAL_ESCAPES.sub(b'', self.output)):
            if time.monotonic() >= deadline:
                raise RuntimeError('the Windows shell did not show its prompt within %d s' % timeout)
            if select.select([self.fd], [], [], 0.1)[0]:
                self.drain()

    def marker(self, label, prefix=''):
        if label == 'READY':
            # The first line typed into a shell: nothing the smoke types after it may reach the account's shell history
            # (zsh autosuggests it on the person's own terminals). The leading space also keeps this line out where the
            # shell ignores space-led lines.
            prefix = ' unset HISTFILE; ' + prefix
        suffix = uuid.uuid4().hex
        token = 'PB_' + label + '_' + suffix
        self.send(prefix + "printf '\\nPB_" + label + "_%s\\n' '" + suffix + "'\r")
        return token

    def wait_exit(self, timeout=15):
        deadline = time.monotonic() + timeout
        while self.status is None:
            completed, status = os.waitpid(self.pid, os.WNOHANG)
            if completed:
                self.status = os.waitstatus_to_exitcode(status)
                # Reaping can win the race with reading the child's final error.
                while select.select([self.fd], [], [], 0)[0]:
                    try:
                        chunk = os.read(self.fd, 65536)
                    except OSError as error:
                        if error.errno != errno.EIO:
                            raise
                        break
                    if not chunk:
                        break
                    self.output.extend(chunk)
                    if len(self.output) > 4 << 20:
                        raise RuntimeError('terminal exceeded its output bound')
                break
            if time.monotonic() >= deadline:
                raise RuntimeError('terminal did not exit within its cleanup bound')
            if select.select([self.fd], [], [], 0.1)[0]:
                try:
                    chunk = os.read(self.fd, 65536)
                except OSError as error:
                    if error.errno != errno.EIO:
                        raise
                    chunk = b''
                self.answer_queries(chunk)
                self.output.extend(chunk)
                if len(self.output) > 4 << 20:
                    raise RuntimeError('terminal exceeded its output bound')
        return self.status

    def close(self):
        if self.fd is None:
            return
        try:
            if self.status is None:
                os.kill(self.pid, signal.SIGTERM)
                try:
                    self.wait_exit(5)
                except RuntimeError:
                    os.kill(self.pid, signal.SIGKILL)
                    _, status = os.waitpid(self.pid, 0)
                    self.status = os.waitstatus_to_exitcode(status)
        finally:
            os.close(self.fd)
            self.fd = None


def applications(terminal, monitor=None):
    suffix = uuid.uuid4().hex
    # ConPTY repaints a trailing space as ESC[1C, so a Windows client matches the prompt without it
    prompt = 'PB_APP_PROMPT_' + suffix + ('>' if winhost.device() else '> ')
    terminal.send("PS1=$(printf 'PB_APP_PROMPT_%s> ' '" + suffix + "')\r")
    terminal.expect(prompt)
    editor = "vim -Nu NONE -n -i NONE -c " + shlex.quote("call setline(1, 'PB_VIM_'.'" + suffix + "')")
    terminal.send(editor + '\r')
    terminal.expect('PB_VIM_' + suffix)
    terminal.send(':q!\r')
    terminal.expect(prompt)
    terminal.expect(terminal.marker('EDITOR_EXIT'))
    terminal.send("i=1; while [ \"$i\" -le 100 ]; do printf 'PB_LESS_%03d\\n' \"$i\"; i=$((i+1)); done | LESS= LESSOPEN= less -R\r")
    terminal.expect('PB_LESS_001')
    terminal.send('G')
    terminal.expect('PB_LESS_100')
    terminal.send('q')
    terminal.expect(prompt)
    terminal.expect(terminal.marker('PAGER_EXIT'))
    if monitor is not None:
        terminal.send(shlex.quote(monitor) + ' --pid "$$"\r')
        terminal.expect('CPU%')
        terminal.expect('MEM%')
        terminal.send('q')
        terminal.expect(prompt)
        terminal.expect(terminal.marker('MONITOR_EXIT'))
    return prompt


# pb draws its bar on row 24 and reserves it with a scroll region. A Windows client's ConPTY swallows the region
# escapes (\x1b[1;23r, \x1b[s, \x1b[u: zero bytes arrive), so there the bar's own draw is what is observable.
STATUS_BAR_DRAWN = b'\x1b[24;1H' if winhost.device() else b'\x1b[1;23r'


def unix_phases(terminal, check, monitor, entry, cwd, status_bar):
    """Every phase against a Unix target (sh, stty, vim, less, htop); returns the phases that ran."""
    terminal.expect(b'\x1b[?2004h')
    if status_bar == 'auto':
        terminal.expect(STATUS_BAR_DRAWN)
    terminal.expect(terminal.marker('READY', 'stty -echo; '))
    if entry == 'new':
        expected = shlex.quote(str(Path(cwd).resolve()))
        terminal.expect(terminal.marker('LOCAL_CWD', '[ "$(pwd -P)" = ' + expected + ' ] && '))
    if check not in ('paste', 'typing', 'apps', 'monitor'):
        terminal.send("printf '\\nPB_ARITH_%s\\n' \"$((6*7))\"; printf '\\nPB_UNICODE_λ船\\n'\r")
        terminal.expect('PB_ARITH_42')
        terminal.expect('PB_UNICODE_λ船')
        terminal.resize(37, 109)
        # Resize travels pb -> daemon -> host; it is applied within a fraction of a second, not instantly.
        wanted = 'PB_SIZE_' + ('36' if status_bar == 'auto' else '37') + ' 109'
        deadline = time.monotonic() + 5
        while True:
            terminal.send("printf '\\nPB_SIZE_'; stty size\r")
            try:
                terminal.expect(wanted, timeout=0.6)
                break
            except RuntimeError:
                if time.monotonic() > deadline:
                    raise RuntimeError('terminal size did not follow the local resize within 5 s')
        terminal.send("printf '\\033[31mPB_COLOUR\\033[0m\\n'\r")
        # A Windows client's console (ConPTY) writes the reset in its own form, as it does for a Windows target.
        if winhost.device():  # ConPTY repaints the frame and splits SGR from text (seen: ESC[31m CRLF PB_COLOUR): red first, then the text, in order
            terminal.expect(b'\x1b[31m')
            terminal.expect('PB_COLOUR')
        else:
            terminal.expect(b'\x1b[31mPB_COLOUR\x1b[0m')
        for control, label in [(b'\x03', 'INTERRUPTED'), (b'\x1a', 'STOPPED')]:
            suffix = uuid.uuid4().hex
            ready = 'PB_FOREGROUND_' + suffix
            command = "printf '\\nPB_FOREGROUND_%s\\n' '" + suffix + "'; exec sleep 60"
            terminal.send('sh -c ' + shlex.quote(command) + '\r')
            terminal.expect(ready)
            terminal.send(control)
            if control == b'\x1a':
                jobs = terminal.expect(terminal.marker('JOBS', 'jobs -s; '))
                if b'Stopped' not in jobs and b'suspended' not in jobs.lower():
                    raise RuntimeError('Ctrl-Z did not stop the foreground fixture')
                terminal.expect(terminal.marker(label, 'kill -KILL %1; wait %1 2>/dev/null; '))
            else:
                terminal.expect(terminal.marker(label))
    if check in ('paste', 'typing', 'all'):
        payload = 'paste_' + 'a' * 8192
        command = "PB_PASTE='" + payload + "'; printf '\\nPB_PASTE_LENGTH_%s\\n' \"${#PB_PASTE}\""
        if check == 'typing':
            terminal.send(command + '\r')
        else:
            terminal.send(b'\x1b[200~' + command.encode() + b'\x1b[201~\r')
        terminal.expect('PB_PASTE_LENGTH_' + str(len(payload)))
    if check in ('main', 'apps', 'monitor', 'all'):
        applications(terminal, monitor if check in ('monitor', 'all') else None)
    terminal.expect(terminal.marker('DONE'))
    terminal.settle()
    terminal.send(b'\x04')
    if terminal.wait_exit() != 0:
        raise RuntimeError('Ctrl-D did not end the terminal successfully')
    phases = ['input_output', 'unicode', 'resize', 'colour', 'ctrl_c', 'ctrl_z'] if check not in ('paste', 'typing', 'apps', 'monitor') else []
    if check in ('paste', 'typing', 'all'):
        phases.append('large_typing' if check == 'typing' else 'large_paste')
    if check in ('main', 'apps', 'monitor', 'all'):
        phases += ['vim', 'less']
    if check in ('monitor', 'all'):
        phases.append('htop')
    return phases + ['ctrl_d']


def windows_phases(terminal, check, status_bar, cwd_leaf=None):
    """The phases that exist for a Windows target, whose shell is PowerShell under ConPTY: each step is one PowerShell
    line typed there. Left out: Ctrl-Z (no job control), the 8 KiB paste and typing (no raw input mode to compare
    with), vim, less and htop (not on Windows) and Ctrl-D (PowerShell on Windows ends with exit)."""
    if check not in ('main', 'all'):
        raise RuntimeError('--check ' + check + ' has no Windows form: it needs sh, an editor, a pager or a monitor')

    def say(label):
        token = 'PB_' + label + '_' + uuid.uuid4().hex
        terminal.send(windows_target.typed_marker(token) + '\r')
        return token

    terminal.wait_windows_prompt()
    if status_bar == 'auto':
        terminal.expect(STATUS_BAR_DRAWN)
    terminal.expect(say('READY'))
    if cwd_leaf is not None:  # pb new: the terminal starts in the directory pb was run from (the leaf name is unique to this run)
        terminal.send(windows_target.typed_marker('PB_LOCALCWD_', "+((Split-Path -Leaf (Get-Location).Path) -eq '%s')" % cwd_leaf) + '\r')
        terminal.expect('PB_LOCALCWD_True')
    terminal.send(windows_target.typed_marker('PB_ARITH_', '+(6*7)') + '\r')
    terminal.expect('PB_ARITH_42')
    terminal.send(windows_target.typed_marker('PB_UNICODE_', "+'λ船'") + '\r')
    terminal.expect('PB_UNICODE_λ船')
    terminal.resize(37, 109)
    wanted = 'PB_SIZE ' + ('36' if status_bar == 'auto' else '37') + ' 109'
    deadline = time.monotonic() + 20  # each reading starts a PowerShell, about a second
    while True:
        terminal.send(windows_target.size_line() + '\r')
        try:
            terminal.expect(wanted, timeout=5)
            break
        except RuntimeError:
            if time.monotonic() > deadline:
                raise RuntimeError('terminal size did not follow the local resize within 20 s')
    terminal.send(windows_target.colour_line() + '\r')
    terminal.expect(b'\x1b[31mPB_COLOUR')  # ConPTY writes the reset in its own form
    terminal.send("function global:prompt {'PB_CTRL_C_'+'PROMPT> '}\r")
    terminal.expect('PB_CTRL_C_PROMPT>')
    ready = 'PB_FOREGROUND_' + uuid.uuid4().hex
    terminal.send(windows_target.foreground_line(ready, 60) + '\r')
    terminal.expect(ready)
    terminal.send(b'\x03')
    # Ctrl-C can flush console input while PowerShell unwinds. Wait for the shell to
    # resume before typing the marker. If Ctrl-C failed, the fixture sleeps 60 s.
    terminal.expect('PB_CTRL_C_PROMPT>')
    terminal.expect(say('INTERRUPTED'))
    terminal.expect(say('DONE'))
    terminal.settle()
    terminal.send('exit\r')
    if terminal.wait_exit() != 0:
        raise RuntimeError('exit did not end the terminal successfully')
    return ['input_output', 'unicode', 'resize', 'colour', 'ctrl_c', 'exit']


DROP_BOUND = 120  # seconds for a dropped file to be on the target, from the drop


def drop_refused(output):
    """pb gave up on the dropped file and typed its local path instead. A Windows client's ConPTY may draw the notice
    with cursor moves and line breaks between the words, so escapes and white space are ignored."""
    text = re.sub(rb'\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\s', b'', bytes(output))
    for notice in (b'file transfer unavailable', b'file upload failed', b'file uploaded, but'):
        if notice.replace(b' ', b'') in text:
            return notice.decode() + '; pasting original path'
    return 'pasting original path' if b'pastingoriginalpath' in text else None


def pump(terminal, seconds):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        if select.select([terminal.fd], [], [], 0.1)[0]:
            terminal.drain()


def received_hash(pb, target, name):
    """sha256 of the file `name` in the target's Inbox, or None while it is not there."""
    if windows_target.is_windows(pb, target):
        argv = windows_target.ps_argv(
            "$p=Join-Path %s '%s';if(Test-Path -LiteralPath $p){$h=(Get-FileHash -LiteralPath $p -Algorithm SHA256).Hash.ToLower()}"
            "else{$h='missing'};[Console]::Out.Write('PB_DROP '+$h)" % (windows_target.INBOX, name))
    else:
        argv = ['python3', '-c', "import hashlib\nfrom pathlib import Path\np=%s/%r\n"
                "print('PB_DROP '+(hashlib.sha256(p.read_bytes()).hexdigest() if p.is_file() else 'missing'))"
                % (windows_target.UNIX_INBOX, name)]
    found = re.search(rb'PB_DROP ([0-9a-f]{64}|missing)', run_pb_exec(pb, 'exec', target, '--', *argv)[0])
    if not found:
        raise RuntimeError('the target did not answer the Inbox query')
    return None if found[1] == b'missing' else found[1].decode()


def remove_received(pb, target, name):
    if windows_target.is_windows(pb, target):
        argv = windows_target.ps_argv(windows_target.inbox_cleanup_script(name, [name]))
    else:
        argv = ['python3', '-c', "from pathlib import Path\n(%s/%r).unlink(missing_ok=True)" % (windows_target.UNIX_INBOX, name)]
    run_pb_exec(pb, 'exec', target, '--', *argv)


def await_drop(terminal, digest, remote_hash, bound=DROP_BOUND):
    """The dropped file arrives on the target with this hash, and pb never says it typed the local path instead."""
    deadline = time.monotonic() + bound
    unanswered = None
    arrived = False
    while True:
        closed = None
        try:
            pump(terminal, 2)
        except RuntimeError as error:  # pb may print its notice and exit: the notice is the reason
            closed = error
        refused = drop_refused(terminal.output)
        if refused:
            raise RuntimeError('the dropped file was not uploaded: ' + refused)
        if closed:
            raise closed
        if arrived:  # one more look at the terminal after the file appeared
            return
        try:
            got = remote_hash()
        except (RuntimeError, subprocess.SubprocessError) as error:
            got, unanswered = None, error
        if got == digest:
            arrived = True
        elif got is not None:
            raise RuntimeError('the dropped file arrived with another sha256')
        elif time.monotonic() >= deadline:
            raise RuntimeError('the dropped file was not on the target within %d s%s'
                               % (bound, ' (last query failed: %s)' % unanswered if unanswered else ''))


def pasted_local_path(output, name):
    """Whether the dropped file's local path was typed into the terminal and no Inbox path. The local tty's own echo of
    a paste sent before pb took the terminal (`^[[200~...^[[201~`) does not count. Escapes and white space are ignored
    and only both ends of the name are required (line editors redraw and wrap a long path). pb's notice is not
    required: a Windows ConPTY redraws the screen over it."""
    text = re.sub(rb'\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\s', b'', bytes(output))
    text = re.sub(rb'\^\[\[200~.*?\^\[\[201~', b'', text)
    return (b'paperboat-smoke-drop-' in text and name[-4:].encode() in text and not re.search(rb'Inbox|Downloads[\\/]+Paperboat', text)
            and b'fileuploadfailed' not in text and b'fileuploaded,but' not in text)  # nothing may even try to upload


def await_local_paste(terminal, name, bound=DROP_BOUND):
    """`pb connect` to the machine it runs on transfers nothing (the file is already there): the path is typed."""
    deadline = time.monotonic() + bound
    while not pasted_local_path(terminal.output, name):
        if time.monotonic() >= deadline:
            raise RuntimeError('a drop on the same machine did not type the local path within %d s' % bound)
        pump(terminal, 1)


def await_paste_mode(terminal, bound=DROP_BOUND):
    """A Windows client: wait until pb turns bracketed paste on. A terminal brackets a drop only after that; before it the
    drop is the plain path on every OS (L40). A Windows console, unlike a Unix tty, also drops brackets sent before pb
    switched it to VT input, so sending them earlier tests nothing a user can do."""
    terminal.expect(PASTE_MODE_ON, timeout=bound)


PASTE_MODE_ON = '\x1b[?2004h'


def drop_file(terminal, pb, target, path, digest, same_machine=False):
    """Drop `path` as a terminal does (a bracketed paste of the path, no Enter) right now: nothing is waited for."""
    terminal.send(b'\x1b[200~' + str(path).encode() + b'\x1b[201~')
    if same_machine:
        await_local_paste(terminal, path.name)
    else:
        await_drop(terminal, digest, lambda: received_hash(pb, target, path.name))


def qualify_drop(pb, target, same_machine=False):
    prefix = 'paperboat-smoke-drop-' + uuid.uuid4().hex
    with winhost.workdir(prefix) as directory:  # on the device pb runs on: that is where a dropped file is
        path = directory / (prefix + '.bin')
        digest = winhost.write_random(path, 1 << 20)
        failure = None
        try:
            qualify(pb, target, 'drop', None, drop=(path, digest, same_machine))
        except BaseException as error:
            failure = error
            raise
        finally:
            restore_all(failure, lambda: None if same_machine else remove_received(pb, target, path.name))


def qualify(pb, target, check, monitor, entry='connect', cwd=None, status_bar='off', drop=None):
    name = 'smoke-terminal-' + uuid.uuid4().hex[:12]
    terminal = None
    started = time.monotonic()
    try:
        if entry == 'new':
            own = machine(pb, registration()['machine_id'])
            if target not in (own['id'], own['alias']):
                raise RuntimeError('pb new must be checked against this exact enrolled machine')
            arguments = ['new']
        else:
            arguments = [target] if entry == 'root' else ['connect', target]
        on_device = entry == 'new' and winhost.device() is not None
        device_cwd, local_cwd = (cwd, None) if on_device else (None, cwd)
        announce = 'PB_DROP_START_' + uuid.uuid4().hex if drop and winhost.device() else None
        terminal = Terminal(winhost.terminal_argv(pb, [*arguments, '--name', name, '--status-bar', status_bar], device_cwd, announce), cwd=local_cwd, env=winhost.terminal_env(pb))
        if drop:  # before anything else, also before asking what the target is: that takes seconds
            if announce:  # the ssh login to the Windows client is not part of pb connect
                terminal.expect(announce)
                await_paste_mode(terminal)
            drop_file(terminal, pb, target, *drop)
            phases = ['drop_local_path' if drop[2] else 'drop_uploaded']
        elif windows_target.is_windows(pb, target):
            phases = windows_phases(terminal, check, status_bar, windows_target.leaf(cwd) if on_device else None)
        else:
            phases = unix_phases(terminal, check, monitor, entry, cwd, status_bar)
        result = {'check': 'terminal-' + check, 'entry': entry, 'status_bar': status_bar, 'target': target, 'status': 'PASS',
                  'seconds': round(time.monotonic() - started, 1),
                  'phases': phases + ['exact_session_cleanup']}
    except Exception as error:
        if terminal is not None:
            receipt = command_diagnostic(terminal.arguments, terminal.output.decode(errors='replace'), '')
            raise RuntimeError('terminal %s path failed; private diagnostics: %s' % ('drop' if drop else 'main', receipt)) from error
        raise
    finally:
        restore_all(sys.exc_info()[1],
                    lambda: terminal.close() if terminal is not None else None,
                    lambda: cleanup(pb, target, name))
    print(json.dumps(result), flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('target')
    parser.add_argument('--check', choices=['main', 'paste', 'typing', 'apps', 'monitor', 'all', 'drop'], default='all')
    parser.add_argument('--monitor-path', default='htop')
    parser.add_argument('--same-machine', action='store_true', help='--check drop where TARGET is the machine pb runs on')
    parser.add_argument('--entry', choices=['connect', 'root', 'new'], default='connect')
    parser.add_argument('--cwd-root', type=Path, default=Path.home(),
                        help='parent of the distinct project directory; /tmp exercises namespace isolation')
    args = parser.parse_args()
    pb = winhost.pb_path()
    if args.check == 'drop':
        if args.entry != 'connect':
            parser.error('--check drop is a drop into `pb connect`')
        qualify_drop(pb, args.target, args.same_machine)
    elif args.entry == 'new' and winhost.device():
        with winhost.device().temp_dir('pb-new') as directory:  # a directory of the device: the terminal must start in it
            qualify(pb, args.target, args.check, args.monitor_path, args.entry, str(directory))
    elif args.entry == 'new':
        with tempfile.TemporaryDirectory(prefix='.paperboat-terminal-cwd-', dir=args.cwd_root) as directory:
            qualify(pb, args.target, args.check, args.monitor_path, args.entry, directory)
    else:
        qualify(pb, args.target, args.check, args.monitor_path, args.entry)


if __name__ == '__main__':
    main()
