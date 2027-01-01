# The program in the terminal: numbered lines for ever, one of them an answer to every key it reads, as
# "#<line> <what>....\n" of a fixed size. F prints argv[2] bytes of them at once, G does not stop printing. The keys go
# to argv[1] as they came. Ctrl-C ends it, as it ends any program.
import os, select, signal, sys, termios, time

signal.signal(signal.SIGINT, signal.SIG_DFL)
LINE, EVERY, BURST = 256, 0.05, 256
keys, burst = open(sys.argv[1], "wb", buffering=0), int(sys.argv[2]) // LINE
mode = termios.tcgetattr(0)
mode[1] &= ~termios.OPOST
mode[3] &= ~(termios.ICANON | termios.ECHO)
termios.tcsetattr(0, termios.TCSANOW, mode)
number = got = left = 0
due = time.time()

def put(whats):
    global number
    out = bytearray()
    for what in whats:
        out += (b"#%010d %s" % (number, what)).ljust(LINE - 1, b".") + b"\n"
        number += 1
    while out:
        del out[:os.write(1, out)]

while True:
    if select.select([0], [], [], 0 if left else max(0, due - time.time()))[0]:
        data = os.read(0, 4096)
        if not data:
            break
        keys.write(data)
        put(b"key %d " % (got + i) for i in range(len(data)))
        got += len(data)
        left = burst if b"F" in data else 1 << 60 if b"G" in data else left
    if left:
        put([b"flood"] * min(left, BURST))
        left -= min(left, BURST)
        if left == 0:
            put([b"flooded"])
            due = time.time()
    elif time.time() >= due:
        put([b"line"])
        due += EVERY
