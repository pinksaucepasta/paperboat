package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// updateSilence is the longest an open terminal, pb ssh or pb exec may say nothing while its machine updates.
const updateSilence = time.Second

// e2eHeldStreams holds a terminal, a pb ssh and a pb exec to the machine argv[1] until /tmp/streams.stop exists. A number
// is typed into the first two every 50 ms and the machine's shell answers it as <n> (never the local echo); the exec
// counts by itself. It prints one JSON line: per stream the answers, the silences over 150 ms as [epoch, ms], and how it ended.
const e2eHeldStreams = `import json, os, pty, re, select, signal, subprocess, sys, time
target, PB = sys.argv[1], "/usr/local/bin/pb"
LOOP = b"stty -echo; echo GO_$((40+2)); while read l; do echo \"<$l>\"; done\n"
class Stream:
    def __init__(self, name, argv, typed):
        self.name, self.typed, self.buf, self.last, self.at, self.count, self.missing, self.gaps, self.ended = name, typed, b"", -1, 0, 0, 0, [], ""
        self.go, self.sent, self.started, self.tail = not typed, -1, time.time(), b""
        if typed:
            self.pid, self.fd = pty.fork()
            if self.pid == 0:
                import fcntl, struct, termios
                fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack("HHHH", 40, 120, 0, 0))
                os.environ["TERM"] = "xterm-256color"
                os.execv(argv[0], argv)
        else:
            p = subprocess.Popen(argv, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            self.pid, self.fd = p.pid, p.stdout.fileno()
            self.process = p
    def read(self):
        try:
            data = os.read(self.fd, 65536)
        except OSError:
            data = b""
        now = time.time()
        if not data:
            _, status = os.waitpid(self.pid, 0)
            self.ended = "exit %d after %.1f s: %s" % (os.waitstatus_to_exitcode(status), now - self.started, self.tail[-300:].decode(errors="replace"))
            return
        self.tail, self.buf = (self.tail + data)[-600:], self.buf + data
        if b"GO_42" in self.buf:
            self.go = True
        for m in re.finditer(rb"<(\d+)>", self.buf):
            n = int(m[1])
            if n <= self.last:
                continue
            self.missing += n - self.last - 1
            if self.at and now - self.at > 0.15:
                self.gaps.append([round(self.at, 3), round(1000 * (now - self.at))])
            self.last, self.at, self.count = n, now, self.count + 1
        self.buf = self.buf[-64:]
count = "i=0; while :; do echo \"<$i>\"; i=$((i+1)); sleep 0.05; done"
streams = [Stream("terminal", [PB, "connect", target, "--status-bar", "off"], True), Stream("ssh", [PB, "ssh", target], True), Stream("exec", [PB, "exec", target, "--", "sh", "-c", count], False)]
next_key, stopping = time.time(), 0
while not stopping or time.time() < stopping:
    open_streams = [s for s in streams if not s.ended]
    for s in open_streams:
        if s.typed and not s.go and int(time.time() - s.started) >= 6 and s.sent < 0:
            os.write(s.fd, LOOP)
            s.sent = 0
    ready, _, _ = select.select([s.fd for s in open_streams], [], [], max(0, next_key - time.time()))
    for s in open_streams:
        if s.fd in ready:
            s.read()
    if time.time() >= next_key:
        next_key += 0.05
        for s in open_streams:
            if s.typed and s.go and not s.ended and not stopping:
                try:
                    os.write(s.fd, b"%d\n" % s.sent)
                    s.sent += 1
                except OSError:
                    pass
        if all(s.count > 20 for s in streams) and not os.path.exists("/tmp/streams.ready"):
            open("/tmp/streams.ready", "w").close()
        if not stopping and os.path.exists("/tmp/streams.stop"):
            stopping = time.time() + 3
end = time.time()
for s in streams:
    if not s.ended:
        os.kill(s.pid, signal.SIGKILL)
        if s.typed and s.last < s.sent - 1 or not s.typed and end - s.at > 1:
            s.gaps.append([round(s.at, 3), round(1000 * (end - s.at))])
print(json.dumps({s.name: {"answers": s.count, "missing": s.missing, "silences": s.gaps, "ended": s.ended} for s in streams}))`

type heldStream struct {
	Answers, Missing int
	Silences         [][2]float64
	Ended            string
}

// TestE2EUpdateStreams updates one machine twice in a row while a terminal, a pb ssh and a pb exec to it stay open, through
// the relay only. Every worker of the machine has the machine's one peer key and the older ones go on serving what is open
// (Host.DrainLocal), so the second update has three of them (2026-12-24: it ended the terminal and the SSH session, and every
// check updated only once or opened its streams afterwards).
func TestE2EUpdateStreams(t *testing.T) {
	e := startE2E(t, []string{"e2e-a", "e2e-b"})
	updated, client := "e2e-a", "e2e-b"
	builds := []string{"ok", "ok2"}
	e.step("build two versions", func() error {
		for _, build := range builds {
			if err := errors.Join(e.buildCandidate(build), e.putBuild(updated, "pb-cand-"+build)); err != nil {
				return err
			}
		}
		return nil
	})
	e.step("block the direct path", e.blockDirect)
	relayed := func() error {
		var ping struct {
			Samples []struct {
				Path string
				Lost bool
			}
		}
		if err := e.pbJSON(&ping, client, "ping", updated); err != nil {
			return err
		}
		for _, sample := range ping.Samples {
			if sample.Lost || sample.Path != "regional_relay" {
				return fmt.Errorf("not through the relay: %+v", ping.Samples)
			}
		}
		return nil
	}
	e.step("the machine answers through the relay", func() error { return waitFor(90*time.Second, relayed) })

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	var printed, failed strings.Builder
	holding := exec.CommandContext(ctx, "docker", "exec", "-u", "pbt", "-e", "HOME=/home/pbt", "-e", "XDG_RUNTIME_DIR=/run/user/1000", "-w", "/home/pbt",
		e.ctr(client), "python3", "-c", e2eHeldStreams, updated)
	holding.Stdout, holding.Stderr = &printed, &failed
	if err := holding.Start(); err != nil {
		t.Fatal(err)
	}
	held := make(chan error, 1)
	go func() { held <- holding.Wait() }()
	stop := func() (map[string]heldStream, error) {
		if _, err := e.docker(client, "touch", "/tmp/streams.stop"); err != nil {
			return nil, err
		}
		err := <-held
		var streams map[string]heldStream
		if json.Unmarshal([]byte(printed.String()), &streams) != nil || len(streams) != 3 {
			return nil, fmt.Errorf("the open streams reported %q %s: %v", lastBytes(printed.String(), 600), lastBytes(failed.String(), 600), err)
		}
		return streams, nil
	}
	e.step("terminal, pb ssh and pb exec answer", func() error {
		err := waitFor(60*time.Second, func() error { _, err := e.docker(client, "test", "-e", "/tmp/streams.ready"); return err })
		if err != nil {
			streams, stopErr := stop()
			return fmt.Errorf("%w; %+v %v", err, streams, stopErr)
		}
		time.Sleep(10 * time.Second)
		return nil
	})
	workers := func(when string) {
		out, err := e.docker(updated, "ps", "-eo", "pid,ppid,lstart,args", "--sort=start_time")
		var lines []string
		for line := range strings.Lines(out) {
			if strings.Contains(line, "pb daemon") {
				lines = append(lines, lastBytes(strings.TrimSpace(line), 200))
			}
		}
		t.Logf("%s, %.1f: pb's processes on %s (%v):\n%s", when, float64(time.Now().UnixMilli())/1000, updated, err, strings.Join(lines, "\n"))
	}
	workers("before the updates")
	for _, build := range builds {
		e.step("update to "+build+" with the streams open", func() error {
			t.Logf("the update starts at %.1f", float64(time.Now().UnixMilli())/1000)
			result, _, err := e.updateFrom(updated, buildPath("pb-cand-"+build))
			if err != nil {
				return err
			}
			return installed(result, candidateVersion(build))
		})
		workers("after the update to " + build)
	}
	time.Sleep(130 * time.Second) // WireGuard renews a session after two minutes: that handshake must not end the streams either
	workers("two minutes later")

	e.step("nothing was cut", func() error {
		streams, err := stop()
		if err != nil {
			return err
		}
		for _, name := range []string{"terminal", "ssh", "exec"} {
			s := streams[name]
			t.Logf("%s: %d answers, %d missing, silences over 150 ms as [epoch, ms]: %.3f, ended: %q", name, s.Answers, s.Missing, s.Silences, s.Ended)
			if s.Ended != "" {
				err = errors.Join(err, fmt.Errorf("%s ended: %s", name, s.Ended))
			}
			for _, silence := range s.Silences {
				if silence[1] > float64(updateSilence.Milliseconds()) {
					err = errors.Join(err, fmt.Errorf("%s said nothing for %.0f ms from %.3f, limit %s", name, silence[1], silence[0], updateSilence))
				}
			}
			if s.Missing > 0 && name != "terminal" { // a terminal that comes back shows its screen, not every line
				err = errors.Join(err, fmt.Errorf("%s lost %d answers", name, s.Missing))
			}
		}
		return err
	})
	e.step("still through the relay", relayed)
	e.step("a new command runs", func() error {
		return e.pbWant("new-ok", client, "exec", updated, "--", "echo", "new-ok")
	})
}
