# The person at the terminal: `pb connect argv[1]` on a pty, the program argv[2:] in it. Commands come on stdin, one JSON
# line answers each: "begin" starts a case and types ten keys a second, "key X" types X, "end" stops typing, waits until
# every key is answered and says what was seen, "ctrl-c" types it and waits for the shell.
import fcntl, json, os, pty, re, select, struct, sys, termios, time

KEYS = b"abcdefghijklmnopqrstuvwxyz0123456789"
NOTICE = re.compile(rb"\r\n\[([^\r\n]*)\]\r\n")
CONTROL = re.compile(rb"\x1b\[[0-9;?]*[a-zA-Z]")
SILENT, WAIT = 0.25, 150
pid, tty = pty.fork()
if pid == 0:
    fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack("HHHH", 40, 120, 0, 0))
    os.environ["TERM"] = "xterm-256color"
    os.execv("/usr/local/bin/pb", ["pb", "connect", sys.argv[1], "--status-bar", "off"])
os.set_blocking(tty, False)

class Case:
    def __init__(self):
        self.lines = self.missing = self.marks = self.again = self.bytes = 0
        self.echo, self.silences, self.notices, self.strange, self.last = [], [], [], [], time.time()

case, buf, typed, sent, waiting, next_line, marked, typing, program = Case(), b"", b"", b"", {}, 0, False, False, False
flooded, shell, ended = 0, b"", ""

def key(data):
    global sent, waiting
    now = time.time()
    for i in range(len(data)):
        waiting[len(sent) + i] = now
    sent += data
    write(data)

def write(data):
    global typed
    typed += data
    try:
        typed = typed[os.write(tty, typed):]
    except BlockingIOError:
        pass

def take(line, now):
    global next_line, marked, flooded
    if len(line) != 255 or line[:1] != b"#" or not line[1:11].isdigit():
        if line.strip():
            case.strange.append(line[:300].decode(errors="replace"))
        return
    n = int(line[1:11])
    if n < next_line:
        case.again += 1
        return
    if n > next_line:
        case.missing += n - next_line
        if not marked:
            case.strange.append("lines %d to %d are missing without a mark" % (next_line, n - 1))
    marked, next_line = False, n + 1
    case.lines += 1
    if line[12:16] == b"key ":
        at = waiting.pop(int(line[16:].split(b" ")[0]), None)
        if at is not None:
            case.echo.append(now - at)
    elif line[12:19] == b"flooded":
        flooded = now

def read(now):
    global buf, marked, shell, ended
    try:
        data = os.read(tty, 1 << 20)
    except BlockingIOError:
        return
    except OSError:
        data = b""
    if not data:
        ended = "pb ended: " + (buf + shell)[-300:].decode(errors="replace")
        return
    if now - case.last > SILENT:
        case.silences.append([round(case.last, 3), round(now, 3)])
    case.last, case.bytes = now, case.bytes + len(data)
    if not program:
        shell = (shell + data)[-4000:]
        return
    buf += data
    if b"\r" in buf or b"\x1b" in buf: # pb's own words and size changes, wherever they fall
        def notice(m):
            text = m[1].decode(errors="replace")
            case.notices.append(text)
            return b"\x00" if "Earlier terminal output is unavailable" in text else b""
        buf = NOTICE.sub(notice, CONTROL.sub(b"", buf))
        buf = re.sub(rb"\r\n\[paperboat\] ([^\r\n]*)\r\n", lambda m: notice(m), buf)
        if re.search(rb"[\r\x1b]", buf[-300:]):
            return # the rest of it is still to come
    *lines, buf = buf.split(b"\n")
    for line in lines:
        if b"\x00" in line: # the mark: what is before and after it may be cut
            case.marks, marked = case.marks + 1, True
            before, line = line.split(b"\x00", 1)
            if len(line) != 255:
                continue
        take(line, now)

def spin(until, limit):
    next_key, deadline = time.time(), time.time() + limit
    while not until() and not ended:
        now = time.time()
        if now > deadline:
            return False
        if typing and now >= next_key:
            key(KEYS[len(sent) % len(KEYS):][:1])
            next_key = max(next_key + 0.1, now - 1)
        ready, _, _ = select.select([tty, 0], [tty] if typed else [], [], 0.02)
        if tty in ready:
            read(time.time())
        if typed:
            write(b"")
        if 0 in ready and until is command:
            return True
    return not ended

def command():
    return False

def say(**what):
    print(json.dumps({"ended": ended, **what}), flush=True)

def percentile(values, p):
    return round(1000 * sorted(values)[min(len(values) - 1, int(p * len(values)))]) if values else -1

def start():
    global program, shell, buf, next_line, sent, waiting
    if not spin(lambda: b"$ " in shell, 60):
        return False
    program, shell, buf, next_line, sent, waiting = True, b"", b"", 0, b"", {}
    write(b"clear; " + " ".join(sys.argv[2:]).encode() + b"\n")
    ok = spin(lambda: b"#0000000000" in buf or case.lines > 0, 30)
    case.strange.clear() # the command's own echo
    return ok

while True:
    if not spin(command, 1 << 30) and ended:
        sys.stdin.readline()
        say(error="the terminal is gone")
        break
    line = sys.stdin.readline()
    if not line:
        break
    name, _, rest = line.strip().partition(" ")
    if name == "start":
        say(ok=start(), shell=shell[-300:].decode(errors="replace"))
    elif name == "begin":
        case, typing, flooded = Case(), True, 0
        say(ok=True)
    elif name == "key":
        key(rest.encode())
        say(ok=True)
    elif name == "flooded":
        say(ok=spin(lambda: flooded, float(rest)), at=flooded, bytes=case.bytes)
    elif name == "end":
        typing = False
        at = next_line
        ok = spin(lambda: not waiting and next_line > at, WAIT)
        say(ok=ok, unanswered=len(waiting), lines=case.lines, missing=case.missing, marks=case.marks, again=case.again, bytes=case.bytes, sent=sent.decode(),
            median=percentile(case.echo, .5), p99=percentile(case.echo, .99), silences=case.silences, notices=case.notices[:12], strange=case.strange[:6])
    elif name == "ctrl-c":
        typing, before, at = False, case.bytes, time.time()
        program, shell = False, b""
        write(b"\x03")
        spin(lambda: False, 0.2)
        write(b"echo SHELL_$((40+2))\n")
        ok = spin(lambda: b"SHELL_42" in shell, 60)
        say(ok=ok, at=at, seconds=round(time.time() - at, 2), bytes=case.bytes - before, shell=shell[-200:].decode(errors="replace"))
