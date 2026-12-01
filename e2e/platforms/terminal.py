"""A person's terminal on a device: an interactive shell on a real pty over ssh, typed into line by line, with the time
every piece of output arrived."""
import codecs
from collections import Counter
import re
import time

from e2e.core import verdict as V
from e2e.platforms.ssh import SshProc

# colours, cursor moves (ConPTY repaints with them), window titles
ANSI = re.compile(r'\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b\[[0-9;?<>=]*[ -/]*[@-~]|\x1b[()][A-Za-z0-9]|\x1b[=>78DEHMNOZc]')
# A Windows terminal (ConPTY) does not end a program's lines with CR or LF: it moves the cursor to column 1 of a row.
NEW_ROW = r'\x1b\[\d*(?:;1)?[Hf]'
LINE_END = re.compile(rb'\r\n|\n|\r|' + NEW_ROW.encode())
# the start of a sequence whose end has not arrived yet
UNFINISHED = re.compile(r'\x1b(?:\[[0-9;?<>=]*[ -/]*|\][^\x07\x1b]*\x1b?|[()])?$')
# one step of terminal output: a CSI sequence (its parameters and letter), any other sequence, a control, or text
STEP = re.compile(r'\x1b\[([0-9;?<>=]*)[ -/]*([@-~])|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[()][A-Za-z0-9]|\x1b.?'
                  r'|([^\x00-\x1f\x7f]+)|(.)', re.S)


def clean(text):
    return ANSI.sub('', re.sub(NEW_ROW, '\n', text))


class Terminal(SshProc):
    """SshProc that keeps (arrival time, bytes of output so far) for every chunk."""

    def __init__(self, argv, command, log):
        self.marks = []
        super().__init__(argv, command, log)

    def _read(self):
        while chunk := self.process.stdout.read1(65536):
            self.output += chunk
            self.marks.append((time.monotonic(), len(self.output)))
            if len(self.output) > 8_000_000:
                break

    def screen(self):
        return clean(self.text())

    def ended(self):
        return not self.reader.is_alive()


def open_terminal(device, remote):
    """`remote` on `device` with a pty, as a person's terminal window; killed with the device's other processes."""
    terminal = Terminal(device.host.argv(remote, tty=True), f'terminal: {remote}', device._log)
    device._procs.append(terminal)
    return terminal


def last_line(raw):
    # a chunk may end inside a colour: what is left of it is not a line
    lines = [line.replace('\x1b', '').strip() for line in re.split(r'[\r\n]+', clean(raw.decode(errors='replace')))]
    return next((line for line in reversed(lines) if line), '')


class Screen:
    """The text a person's window shows and where it stands, as far as telling something new from mere traffic needs:
    colours, the cursor, titles, and a line redrawn as it already was show nothing new. Rows are kept for ever (nothing
    scrolls away); `height` is only what a cursor position counts from: the window's rows, as ConPTY announces them
    (CSI 8;rows;cols t); until it does, nothing counts as scrolled."""

    def __init__(self, height=3000):
        self.height, self.rows, self.row, self.column = height, [], 0, 0
        self.decoder = codecs.getincrementaldecoder('utf-8')(errors='replace')
        self.pending = ''
        self.since_new = Counter()  # lines that appeared (+) or went (-) since something new was last shown
        self.touched = set()

    def feed(self, data):
        """-> whether this output put something on the screen that was not there: a line, or a changed one, such as
        a spinner's next frame or a counter's next second. Taking text away, or part of a line being rewritten, is
        not."""
        text = self.pending + self.decoder.decode(data)
        unfinished = UNFINISHED.search(text)
        self.pending = text[unfinished.start():] if unfinished else ''
        self.touched = set()
        for found in STEP.finditer(text[:len(text) - len(self.pending)]):
            parameters, letter, shown, control = found.groups()
            if shown:
                line = self._line(self.row)
                self._set(self.row, line[:self.column].ljust(self.column) + shown + line[self.column + len(shown):])
                self.column += len(shown)
            elif letter:
                if parameters[:1] not in ('?', '<', '>', '='):
                    self._command(letter, [int(part) if part else 0 for part in parameters.split(';')])
            elif control == '\r':
                self.column = 0
            elif control == '\n':
                self.row += 1
            elif control == '\b':
                self.column = max(0, self.column - 1)
            elif control == '\t':
                self.column += 8 - self.column % 8
        gone = [line for line, count in self.since_new.items() if count < 0]
        new = any(self.since_new[line] > 0 and not any(old.startswith(line) for old in gone) for line in self.touched)
        if new:
            self.since_new.clear()
        return new

    def _line(self, row):
        while len(self.rows) <= row:
            self.rows.append('')
        return self.rows[row]

    def _set(self, row, line):
        before, after = self._line(row).rstrip(), line.rstrip()
        self.rows[row] = line
        if before != after:
            for text, change in ((before, -1), (after, 1)):
                if text:
                    self.since_new[text] += change
                    if not self.since_new[text]:
                        del self.since_new[text]
            if after:
                self.touched.add(after)

    def _command(self, letter, values):
        first, count = values[0], max(1, values[0])
        top = max(0, len(self.rows) - self.height)
        if letter == 't' and first == 8 and len(values) > 1 and values[1]:
            self.height = values[1]
        elif letter in 'Hf':
            self.row = top + count - 1
            self.column = max(1, values[1] if len(values) > 1 else 1) - 1
        elif letter in 'AF':
            self.row = max(top, self.row - count)
        elif letter in 'BE':
            self.row += count
        elif letter == 'C':
            self.column += count
        elif letter == 'D':
            self.column = max(0, self.column - count)
        elif letter == 'G':
            self.column = count - 1
        elif letter == 'd':
            self.row = top + count - 1
        elif letter in 'KJXP@':
            line, at = self._line(self.row), self.column
            if letter == 'K':
                self._set(self.row, line[:at] if first == 0 else ' ' * (at + 1) + line[at + 1:] if first == 1 else '')
            elif letter == 'X':
                self._set(self.row, line[:at].ljust(at) + ' ' * count + line[at + count:])
            elif letter == 'P':
                self._set(self.row, line[:at] + line[at + count:])
            elif letter == '@':
                self._set(self.row, line[:at].ljust(at) + ' ' * count + line[at:])
            elif first in (0, 1, 2):
                if first == 0:
                    self._set(self.row, line[:at])
                    rows = range(self.row + 1, len(self.rows))
                elif first == 1:
                    self._set(self.row, ' ' * (at + 1) + line[at + 1:])
                    rows = range(top, self.row)
                else:
                    rows = range(top, len(self.rows))
                for row in rows:
                    self._set(row, '')
        if letter in 'EF':
            self.column = 0


def visible_marks(marks, output):
    """The marks whose output showed the person something new."""
    screen, seen, shown = Screen(), 0, []
    for at, size in marks:
        if screen.feed(bytes(output[seen:size])):
            shown.append((at, size))
        seen = size
    return shown


def longest_gap(marks, output, start, end):
    """-> (seconds, last line shown before it) of the longest time between `start` and `end` in which the terminal
    showed nothing new (Screen): output that changes nothing a person sees does not end it."""
    marks = visible_marks(list(marks), output)
    times = [(start, max((size for at, size in marks if at <= start), default=0))]
    times += [(at, size) for at, size in marks if start < at <= end]
    times.append((end, times[-1][1]))
    seconds, size = max(((after[0] - before[0], before[1]) for before, after in zip(times, times[1:])),
                        key=lambda gap: gap[0])
    return seconds, last_line(bytes(output[:size]))


def timestamped(marks, output, start, redact):
    """The terminal as evidence: one line per line or spinner redraw, with when its first visible character arrived (a
    control sequence can arrive long before the text it precedes). Redacted as one text, after the colours are gone, so
    nothing lies hidden across two chunks."""
    raw = bytes(output)
    offsets = [0] + [found.end() for found in LINE_END.finditer(raw)]
    lines, mark = [], 0
    for begin, finish in zip(offsets, offsets[1:] + [len(raw)]):
        while mark < len(marks) - 1 and marks[mark][1] <= begin:
            mark += 1
        text = clean(raw[begin:finish].decode(errors='replace')).rstrip('\r\n')
        if text.strip():
            shows = mark
            while shows < len(marks) - 1 and marks[shows][1] < finish and not UNFINISHED.sub(
                    '', clean(raw[begin:marks[shows][1]].decode(errors='ignore'))).strip():
                shows += 1
            at = marks[shows][0] - start if marks else 0.0
            lines.append(f'[{at:+8.1f}s] {text}')
    return redact('\n'.join(lines))[-400_000:]


def wait_for(terminal, pattern, timeout, what, since=0):
    """The first match of `pattern` on the screen after position `since`."""
    deadline = time.monotonic() + timeout
    compiled = re.compile(pattern)
    while True:
        ended = terminal.ended()
        found = compiled.search(str(terminal.screen()), since)
        if found:
            return found
        if ended or time.monotonic() >= deadline:
            why = 'the terminal closed' if ended else f'{timeout}s passed'
            raise V.CheckFailed(f'{what}: {why}. The screen ends:\n{terminal.screen()[-2000:]}')
        time.sleep(0.1)


END = r'PBE2E-END-(\d+)'
# The line pb's own browser approval prints, then the link. A link is taken only whole: it ends in ?code=<user code>
# (server/internal/auth/device.go:221-223), and that code has one form (randomUserCode: 4-4 of 32 characters), so a
# half-received link does not match. Nothing after it is relied on: ConPTY sends no line end there.
USER_CODE = r'[2-9A-HJ-NP-Z]{4}-[2-9A-HJ-NP-Z]{4}'
APPROVAL = (r'Open this link on any device to sign in and approve this computer:\s+'
            r'(https://[^\s\x00-\x1f]*?[?&]code=' + USER_CODE + ')')
SUDO_PROMPT = r'(?:^|[\r\n])(?:\[sudo\] password for [^:\r\n]+:|Password:)'


# PowerShell's prompt with nothing typed after it, as the last thing on the screen
IDLE_PROMPT = r'PS [A-Za-z]:\\[^\r\n>]*>[ \t\r\n]*$'
SETTLED = 3  # seconds the idle prompt has to stay before the status line is typed


def converse(terminal, timeout, password=None, prompt=SUDO_PROMPT, approve=None, secret=None, limit=6, status=None,
             since=0, settled=SETTLED):
    """Sit at the terminal until the typed line has finished (END) or the terminal closes: type `password` at every
    `prompt`, and hand the first approval link to approve(). -> {'code': exit code or None, 'prompts': how many times a
    password was asked, 'approved': a link was approved, 'finished': time}. Never raises for what pb did.

    status: for PowerShell, where a script that throws also drops whatever else was typed on its line. The line that
    prints END is typed on its own once the prompt is back after screen position `since`; 'finished' is then when the
    prompt came back."""
    deadline = time.monotonic() + timeout
    said = {'code': None, 'prompts': 0, 'approved': False, 'finished': None}
    shown, changed, returned = None, time.monotonic(), None
    while True:
        ended = terminal.ended()
        screen = str(terminal.screen())
        if password is not None:
            asked = len(re.findall(prompt, screen))
            if asked > said['prompts']:
                said['prompts'] = asked
                if asked > limit:
                    break
                time.sleep(0.5)  # a person types after reading; sudo also drops what arrives before it listens
                terminal.send(password + '\r')
                continue
        if approve and not said['approved']:
            link = re.search(APPROVAL, screen)
            if link:
                url = secret(link[1])  # registered before anything can log the screen
                said['approved'] = True
                approve(url)
                continue
        if status and returned is None:
            if screen != shown:
                shown, changed = screen, time.monotonic()
            elif time.monotonic() - changed >= settled and re.search(IDLE_PROMPT, screen[since:]):
                returned = changed
                terminal.send(status + '\r')
        done = re.search(END, screen)
        if done:
            said['code'] = int(done[1])
            break
        if ended or time.monotonic() >= deadline:
            break
        time.sleep(0.1)
    said['finished'] = returned if returned is not None else time.monotonic()
    return said
