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

// updateSilence is the longest an open terminal, pb ssh or pb exec may say nothing while its machine updates:
// the pause of 5de27f71b6, which ended the old worker and had terminal and exec reconnect (0.43 to 0.62 s, measured with this
// check on 2026-12-24). An old worker that keeps its streams has none over 0.15 s.
const updateSilence = 600 * time.Millisecond

// e2eHeldStreams holds a terminal, a pb ssh and a pb exec to the machine argv[1] until /tmp/streams.stop exists. A number
// is typed into the first two every argv[2] seconds, once more at the end, and the machine's shell answers it as <n> (never
// the local echo); the exec counts by itself every 50 ms, and is left out when the other two are idle. It prints one JSON
// line: per stream the answers, those that took over 150 ms as [epoch, ms], and how it ended.
const e2eHeldStreams = `import json, os, pty, re, select, signal, subprocess, sys, time
target, every, PB = sys.argv[1], float(sys.argv[2]), "/usr/local/bin/pb"
LOOP = b"stty -echo; echo GO_$((40+2)); while read l; do echo \"<$l>\"; done\n"
class Stream:
    def __init__(self, name, argv, typed):
        self.name, self.typed, self.buf, self.last, self.at, self.count, self.missing, self.gaps, self.ended = name, typed, b"", -1, 0, 0, 0, [], ""
        self.go, self.sent, self.started, self.tail, self.keys = not typed, -1, time.time(), b"", {}
        if typed:
            self.pid, self.fd = pty.fork()
            if self.pid == 0:
                import fcntl, struct, termios
                fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack("HHHH", 40, 120, 0, 0))
                os.environ["TERM"] = "xterm-256color"
                os.execv(argv[0], argv)
            os.set_blocking(self.fd, False) # a stream that hangs must not hold up the others
        else:
            p = subprocess.Popen(argv, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            self.pid, self.fd = p.pid, p.stdout.fileno()
            self.process = p
    def key(self):
        try:
            self.keys[self.sent] = time.time()
            os.write(self.fd, b"%d\n" % self.sent)
            self.sent += 1
        except OSError:
            pass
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
            since = self.keys.pop(n, now) if self.typed else self.at or now
            if now - since > 0.15:
                self.gaps.append([round(since, 3), round(1000 * (now - since))])
            self.last, self.at, self.count = n, now, self.count + 1
        self.buf = self.buf[-64:]
count = "i=0; while :; do echo \"<$i>\"; i=$((i+1)); sleep 0.05; done"
streams = [Stream("terminal", [PB, "connect", target, "--status-bar", "off"], True), Stream("ssh", [PB, "ssh", target], True)]
if every < 1:
    streams.append(Stream("exec", [PB, "exec", target, "--", "sh", "-c", count], False))
next_key, stopping, was_ready = time.time(), 0, 0
while not stopping or time.time() < stopping:
    open_streams = [s for s in streams if not s.ended]
    for s in open_streams:
        if s.typed and not s.go and int(time.time() - s.started) >= 6 and s.sent < 0:
            os.write(s.fd, LOOP)
            s.sent = 0
    ready, _, _ = select.select([s.fd for s in open_streams], [], [], min(0.5, max(0, next_key - time.time())))
    for s in open_streams:
        if s.fd in ready:
            s.read()
    if time.time() >= next_key:
        next_key += every if was_ready else 0.05
        for s in open_streams:
            if s.typed and s.go and not s.ended and not stopping:
                s.key()
        if all(s.count > 20 for s in streams) and not was_ready:
            was_ready = time.time()
            open("/tmp/streams.ready", "w").close()
    if not stopping and os.path.exists("/tmp/streams.stop"):
        for s in open_streams:
            if s.typed and s.go and not s.ended:
                s.key()
        stopping = time.time() + 15
end = time.time()
for s in streams:
    if not s.ended:
        os.kill(s.pid, signal.SIGKILL)
        since = min((at for n, at in s.keys.items() if n > s.last), default=end) if s.typed else s.at
        if end - since > 1:
            s.gaps.append([round(since, 3), round(1000 * (end - since))])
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
func TestE2EUpdateStreams(t *testing.T) { updateStreams(t, false) }

// TestE2EUpdateIdleStreams is the same with an idle terminal and an idle pb ssh, while another computer uses the updated
// machine: its newest worker sends all the time and the one that has the idle streams does not, so a renewed WireGuard
// session (every two minutes) of the first computer must still reach the worker it has its streams on.
func TestE2EUpdateIdleStreams(t *testing.T) { updateStreams(t, true) }

// holdStreams opens the named streams of e2eHeldStreams from client to machine and waits until they answer; stop ends them
// and returns what each saw.
func (e *e2eCore) holdStreams(client, machine, every string, names []string) (stop func() (map[string]heldStream, error)) {
	if _, err := e.docker(client, "rm", "-f", "/tmp/streams.ready", "/tmp/streams.stop"); err != nil {
		e.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	e.t.Cleanup(cancel)
	var printed, failed strings.Builder
	holding := exec.CommandContext(ctx, "docker", "exec", "-u", "pbt", "-e", "HOME=/home/pbt", "-e", "XDG_RUNTIME_DIR=/run/user/1000", "-w", "/home/pbt",
		e.ctr(client), "python3", "-c", e2eHeldStreams, machine, every)
	holding.Stdout, holding.Stderr = &printed, &failed
	if err := holding.Start(); err != nil {
		e.t.Fatal(err)
	}
	held := make(chan error, 1)
	go func() { held <- holding.Wait() }()
	stop = func() (map[string]heldStream, error) {
		if _, err := e.docker(client, "touch", "/tmp/streams.stop"); err != nil {
			return nil, err
		}
		err := <-held
		var streams map[string]heldStream
		if json.Unmarshal([]byte(printed.String()), &streams) != nil || len(streams) != len(names) {
			return nil, fmt.Errorf("the open streams reported %q %s: %v", lastBytes(printed.String(), 600), lastBytes(failed.String(), 600), err)
		}
		return streams, nil
	}
	e.step(strings.Join(names, ", ")+" answer", func() error {
		err := waitFor(60*time.Second, func() error { _, err := e.docker(client, "test", "-e", "/tmp/streams.ready"); return err })
		if err != nil {
			streams, stopErr := stop()
			return fmt.Errorf("%w; %+v %v", err, streams, stopErr)
		}
		time.Sleep(10 * time.Second)
		return nil
	})
	return stop
}

// answersOver is nil when pb ping from client to machine goes over path (direct or regional_relay) and nothing is lost.
func (e *e2eCore) answersOver(path, client, machine string) error {
	var ping struct {
		Samples []struct {
			Path string
			Lost bool
		}
	}
	if err := e.pbJSON(&ping, client, "ping", machine); err != nil {
		return err
	}
	for _, sample := range ping.Samples {
		if sample.Lost || sample.Path != path {
			return fmt.Errorf("not over %s: %+v", path, ping.Samples)
		}
	}
	if len(ping.Samples) == 0 {
		return errors.New("pb ping printed no samples")
	}
	return nil
}

// TestE2ERelayRestart restarts the relay, as every deploy does, under an idle terminal and an idle pb ssh, direct and
// relayed, with no update before it: both go on, and new commands run.
func TestE2ERelayRestart(t *testing.T) {
	const machine, client = "e2e-a", "e2e-b"
	e := startE2E(t, []string{machine, client})
	for _, path := range []string{"direct", "regional_relay"} {
		if path != "direct" {
			e.step("block the direct path", e.blockDirect)
		}
		e.step("the machine answers over "+path, func() error {
			return waitFor(90*time.Second, func() error { return e.answersOver(path, client, machine) })
		})
		names := []string{"terminal", "ssh"}
		stop := e.holdStreams(client, machine, "3600", names)
		started := time.Now()
		e.step("restart the relay", func() error { return errors.Join(e.stopEdge(), e.startEdge()) })
		var first time.Duration
		e.step("a new command runs", func() error {
			err := waitFor(2*time.Minute, func() error { return e.pbWant("new-ok", client, "exec", machine, "--", "echo", "new-ok") })
			first = time.Since(started)
			return err
		})
		e.step("the relay is ready", e.awaitEdgeReady)
		time.Sleep(200 * time.Second) // WireGuard renews a session after two minutes and gives it up after three
		e.step("the idle terminal and pb ssh answer", func() error {
			streams, err := stop()
			t.Logf("%s: the first command after the restart began ran after %s", path, first.Round(time.Millisecond))
			for _, name := range names {
				s := streams[name]
				t.Logf("%s, %s: %d answers, %d missing, over 150 ms as [epoch, ms]: %.3f, ended: %q", path, name, s.Answers, s.Missing, s.Silences, s.Ended)
				if s.Ended != "" {
					err = errors.Join(err, fmt.Errorf("%s: %s ended: %s", path, name, s.Ended))
				}
				for _, silence := range s.Silences {
					if silence[1] > float64(updateSilence.Milliseconds()) {
						err = errors.Join(err, fmt.Errorf("%s: %s did not answer for %.0f ms, limit %s", path, name, silence[1], updateSilence))
					}
				}
			}
			return err
		})
		e.step("still over "+path, func() error { return e.answersOver(path, client, machine) })
	}
}

func updateStreams(t *testing.T, idle bool) {
	const updated, client, other = "e2e-a", "e2e-b", "e2e-t"
	machines, every, names := []string{updated, client}, "0.05", []string{"terminal", "ssh", "exec"}
	if idle {
		machines, every, names = append(machines, other), "3600", names[:2]
	}
	e := startE2E(t, machines)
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
	relayed := func() error { return e.answersOver("regional_relay", client, updated) }
	e.step("the machine answers through the relay", func() error { return waitFor(90*time.Second, relayed) })

	stop := e.holdStreams(client, updated, every, names)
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
		if idle {
			e.step("another computer uses it", func() error {
				if err := e.pbWant("other-ok", other, "exec", updated, "--", "echo", "other-ok"); err != nil {
					return err
				}
				_, err := e.run(time.Minute, "docker", "exec", "-d", "-u", "pbt", "-e", "HOME=/home/pbt", "-e", "XDG_RUNTIME_DIR=/run/user/1000", "-w", "/home/pbt",
					e.ctr(other), "/usr/local/bin/pb", "exec", updated, "--", "sh", "-c", "while :; do echo busy; sleep 0.05; done")
				return err
			})
		}
		time.Sleep(200 * time.Second) // WireGuard renews a session after two minutes and gives it up after three
		workers("200 s later")
	}

	e.step("nothing was cut", func() error {
		streams, err := stop()
		if err != nil {
			return err
		}
		for _, name := range names {
			s := streams[name]
			t.Logf("%s: %d answers, %d missing, over 150 ms as [epoch, ms]: %.3f, ended: %q", name, s.Answers, s.Missing, s.Silences, s.Ended)
			if s.Ended != "" {
				err = errors.Join(err, fmt.Errorf("%s ended: %s", name, s.Ended))
			}
			for _, silence := range s.Silences {
				if silence[1] > float64(updateSilence.Milliseconds()) {
					err = errors.Join(err, fmt.Errorf("%s did not answer for %.0f ms from %.3f, limit %s", name, silence[1], silence[0], updateSilence))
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
