package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// newStreamSlower is how much longer than before the updates a new stream may take to a machine whose old worker serves it.
const newStreamSlower = 2 * time.Second

// accessGone is how long a stream may go on after its access was taken away, and how much longer on an old worker than on
// the newest one.
const accessGone, accessGoneOlder = 60 * time.Second, 5 * time.Second

// killedWorker is how long the next command may take after the worker that served its computer was killed: its
// computer dials again once 4 s passed without a sign from it (28 s before, when it waited for the dead connection to end).
const killedWorker = 10 * time.Second

// TestE2EUpdateAccess updates a team's machine twice while a computer has an idle terminal and pb ssh to it, which keep the
// first worker alive. After each update that computer's new streams, still served by the first worker, open as fast as before,
// and a computer without an open stream gets the newest worker, also one that used the first. Access taken away then ends the streams on the first worker as fast
// as on the newest: it, and not the computer, has to do it, so both computers are cut off from the server. A worker killed
// hard is replaced for the computer that had it by the next one.
func TestE2EUpdateAccess(t *testing.T) {
	const updated, holder, second, third = "e2e-a", "e2e-b", "e2e-t", "e2e-d" // the owner's but for the third, a member's
	e := startE2E(t, []string{updated, holder, second, third})
	builds := []string{"ok", "ok2"}
	e.step("build two versions", func() error {
		for _, build := range builds {
			if err := errors.Join(e.buildCandidate(build), e.putBuild(updated, "pb-cand-"+build)); err != nil {
				return err
			}
		}
		return nil
	})
	e.step("the machine is the team's", func() error {
		var list struct{ Machines []struct{ ID, Alias string } }
		if err := e.pbJSON(&list, holder, "--workspace", "personal", "machine", "list"); err != nil {
			return err
		}
		for _, m := range list.Machines {
			if m.Alias == updated {
				return e.teamWrite(holder, "team", "machine", "transfer-to-team", e2eTeam, m.ID, "--yes")
			}
		}
		return fmt.Errorf("%s is not listed: %+v", updated, list)
	})
	access := func(rules ...string) func() error {
		return func() error {
			_, err := e.pbStdin(second, `{"rules": [`+strings.Join(rules, ", ")+`]}`, "/usr/local/bin/pb", "--workspace", e2eTeam, "policy", "set", "-", "--yes")
			return err
		}
	}
	const onUpdated = `, "dst": ["machine:` + updated + `"], "allow": `
	const everyone = `{"src": ["user:e2e@example.test", "user:e2e2@example.test"]` + onUpdated + `["terminal", "exec", "managed_ssh", "files"]}`
	e.step("both people may use it", access(everyone))
	e.step("the computers use the team", func() error {
		for _, m := range []string{holder, second, third} {
			if _, err := e.pb(m, "switch", e2eTeam); err != nil {
				return err
			}
		}
		return nil
	})
	e.step("the owner accepts the team's files without asking", func() error {
		_, err := e.pb(holder, "inbox", "policy", "automatic")
		return err
	})
	reachable := func(from string, bound time.Duration) (took time.Duration, tries int, err error) {
		started := time.Now()
		err = waitFor(bound, func() error {
			tries++
			return e.pbWant("reached", from, "exec", updated, "--", "echo", "reached")
		})
		return time.Since(started).Round(time.Millisecond), tries, err
	}
	e.step("the first command", func() error { _, _, err := reachable(holder, 90*time.Second); return err })
	// It has used the first worker, and nothing of it is open when the updates come: it moves to the next worker with its next stream.
	e.step("the second computer's command before the updates", func() error { _, _, err := reachable(second, 90*time.Second); return err })

	before := e.newStreams(holder, updated, nil)
	stop := e.holdStreams(holder, updated, "3600", []string{"terminal", "ssh"})
	worker := func(from string) (pid string) {
		e.step("which worker serves "+from, func() (err error) { pid, err = e.servedBy(from, updated); return err })
		return pid
	}
	update := func(build string) {
		e.step("update to "+build, func() error {
			result, _, err := e.updateFrom(updated, buildPath("pb-cand-"+build))
			if err != nil {
				return err
			}
			return installed(result, candidateVersion(build))
		})
		e.newStreams(holder, updated, before)
	}
	first := worker(holder)
	update(builds[0])
	e.newStreams(second, updated, nil)
	// The new worker's addresses are published within a minute of the last change; until they are here a computer stays with the old one.
	middle, began := worker(second), time.Now()
	for middle == first && time.Since(began) < 2*time.Minute {
		time.Sleep(6 * time.Second) // a command within 5 s shares the connection of the one before
		middle = worker(second)
	}
	t.Logf("%s got the new worker %s after its first streams since the update", second, time.Since(began).Round(time.Second))
	if middle == first {
		out, _ := e.docker(second, "bash", "-c", `find /home/pbt /var/lib/paperboat* -path '*/diagnostics/*' -type f -name 'events-*.ndjson' | sort | xargs grep -hi 'underlay' | tail -n 150 | cut -c1-300; journalctl --no-pager -o short-unix | grep -i underlay | tail -n 150 | cut -c1-300`)
		t.Logf("%s stayed with the first worker; the sessions of its pb:\n%s", second, out)
	}
	busy := e.tick(second, updated, "exec") // keeps the middle worker alive through the next update
	update(builds[1])
	e.newStreams(third, updated, nil)
	newest := worker(third)
	// A computer without an open stream to the machine gets the worker that is the newest when it comes: the relay sends it nowhere else.
	now := worker(holder)
	if middle == first || newest == first || newest == middle {
		t.Errorf("workers: %s has %s, had %s; %s has %s, %s has %s: a computer without an open stream did not get the newest one", holder, now, first, second, middle, third, newest)
	}
	if now != first {
		t.Errorf("%s left the worker of its open streams", holder)
	}

	killed := func() error {
		if silent := busy.silent(); silent > 5*time.Second {
			return fmt.Errorf("%s's own command was already silent for %s", second, silent)
		}
		if _, err := e.docker(updated, "kill", "-9", middle); err != nil {
			return err
		}
		took, tries, err := reachable(second, 60*time.Second)
		t.Logf("a command from %s after its worker was killed: %s, %d tries", second, took, tries)
		if err == nil && took > killedWorker {
			err = fmt.Errorf("it took %s, limit %s", took, killedWorker)
		}
		return err
	}
	// Reported, not fatal: whether access ends on the old worker is told below all the same.
	if middle == first {
		t.Logf("%s has the first worker, which stays: none is killed", second)
	} else if err := killed(); err != nil {
		t.Errorf("the middle worker was killed: its computer's next command: %v", err)
	}
	busy.stop()

	kinds := []string{"terminal", "ssh", "exec"}
	open := map[string]map[string]*ticking{holder: {}, third: {}}
	for from, streams := range open {
		for _, kind := range kinds {
			streams[kind] = e.tick(from, updated, kind)
		}
	}
	allTick := func() (err error) {
		for from, streams := range open {
			for kind, stream := range streams {
				if over := stream.over(); over != nil {
					err = errors.Join(err, fmt.Errorf("%s's %s: %w", from, kind, over))
				} else if silent := stream.silent(); silent > 3*time.Second {
					err = errors.Join(err, fmt.Errorf("%s's %s is silent for %s: %s", from, kind, silent.Round(time.Millisecond), stream.tail()))
				}
			}
		}
		return err
	}
	e.step("streams on the first and the newest worker", func() error { return waitFor(60*time.Second, allTick) })
	e.step("the idle terminal and pb ssh are whole", func() error {
		streams, err := stop()
		for name, s := range streams {
			t.Logf("%s: over 150 ms as [epoch, ms]: %.3f, ended: %q", name, s.Silences, s.Ended)
			if s.Ended != "" {
				err = errors.Join(err, fmt.Errorf("%s ended: %s", name, s.Ended))
			}
		}
		return err
	})
	e.step("a rule that changes nothing for them is saved: every stream goes on", func() error {
		if err := access(everyone, `{"src": ["user:e2e2@example.test"]`+onUpdated+`["files"]}`)(); err != nil {
			return err
		}
		time.Sleep(10 * time.Second)
		return allTick()
	})
	fromServer := func(action string) error {
		for from := range open {
			for _, protocol := range []string{"tcp", "udp"} {
				if _, err := e.docker(from, "iptables", action, "OUTPUT", "-p", protocol, "-d", e.gateway, "--dport", e.port, "-j", "DROP"); err != nil {
					return err
				}
			}
		}
		return nil
	}
	e.step("cut both computers off from the server", func() error {
		if err := fromServer("-I"); err != nil {
			return err
		}
		time.Sleep(15 * time.Second)
		return allTick()
	})
	removed := time.Now()
	e.step("their access is taken away", access())
	e.step("the streams end, on the first worker as fast as on the newest", func() (err error) {
		time.Sleep(accessGone)
		gone := map[string]time.Duration{}
		for from, streams := range open {
			for kind, stream := range streams {
				gone[from+kind] = stream.lastAt().Sub(removed).Round(time.Millisecond)
				if stream.silent() < 3*time.Second {
					err = errors.Join(err, fmt.Errorf("%s's %s goes on %s after its access was taken away", from, kind, accessGone))
				}
			}
		}
		for _, kind := range kinds {
			t.Logf("%s ended after: on the first worker %s, on the newest %s", kind, gone[holder+kind], gone[third+kind])
			if gone[holder+kind] > gone[third+kind]+accessGoneOlder {
				err = errors.Join(err, fmt.Errorf("%s on the first worker ended %s after the newest's", kind, gone[holder+kind]-gone[third+kind]))
			}
		}
		return err
	})
	for from, streams := range open {
		for _, stream := range streams {
			stream.stop()
		}
		e.step("a new command from "+from+" is refused", func() error {
			if out, err := e.pb(from, "exec", updated, "--", "echo", "reached"); err == nil {
				return fmt.Errorf("it ran: %s", lastBytes(out, 200))
			}
			return nil
		})
	}

	e.step("access is given back", func() error { return errors.Join(fromServer("-D"), access(everyone)()) })
	e.step("both computers reach it again", func() error {
		_, _, err := reachable(holder, 90*time.Second)
		_, _, thirdErr := reachable(third, 90*time.Second)
		return errors.Join(err, thirdErr)
	})
	last := worker(holder)
	e.step("the only worker is killed: the next command runs once a new one is there", func() error {
		if _, err := e.docker(updated, "kill", "-9", last); err != nil {
			return err
		}
		took, tries, err := reachable(holder, 60*time.Second)
		t.Logf("a command from %s after the only worker was killed: %s, %d tries", holder, took, tries)
		return err
	})
}

// newStreams opens a terminal, a pb ssh, a pb exec and a file copy from one machine to another, once each, and reports how
// long each took; before, when set, is how long they took earlier.
func (e *e2eCore) newStreams(from, to string, before map[string]time.Duration) map[string]time.Duration {
	took := map[string]time.Duration{}
	for kind, command := range map[string]string{
		"exec": "/usr/local/bin/pb exec " + to + " -- sh -c 'echo new-$((6*7))'",
		"ssh":  "/usr/local/bin/pb ssh " + to + " -- -o BatchMode=yes 'echo new-$((6*7))'",
		"file": "head -c 1000000 /dev/urandom >new-$$.bin && /usr/local/bin/pb send new-$$.bin --to " + to + " && echo new-$((6*7))",
	} {
		e.step("a new "+kind+" from "+from, func() error {
			started := time.Now()
			out, err := e.shell(from, command)
			took[kind] = time.Since(started).Round(time.Millisecond)
			if err == nil && !strings.Contains(out, "new-42") {
				err = fmt.Errorf("printed %q", lastBytes(out, 300))
			}
			return err
		})
	}
	e.step("a new terminal from "+from, func() error {
		started := time.Now()
		terminal := e.tick(from, to, "terminal")
		defer terminal.stop()
		err := waitFor(45*time.Second, func() error {
			if over := terminal.over(); over != nil {
				return over
			}
			if terminal.lastAt().IsZero() {
				return errors.New("no answer: " + terminal.tail())
			}
			return nil
		})
		took["terminal"] = terminal.firstAt().Sub(started).Round(time.Millisecond)
		return err
	})
	e.t.Logf("new streams from %s: %v (before the updates: %v)", from, took, before)
	for kind, limit := range before {
		if took[kind] > limit+newStreamSlower {
			e.t.Errorf("a new %s from %s took %s, before the updates %s", kind, from, took[kind], limit)
		}
	}
	return took
}

// servedBy is the process of machine that serves from's streams: the one that holds its SSH session's connection to sshd.
func (e *e2eCore) servedBy(from, machine string) (pid string, err error) {
	file := "/tmp/served-" + from
	if _, err := e.docker(machine, "rm", "-f", file); err != nil {
		return "", err
	}
	done := make(chan error, 1)
	go func() {
		_, err := e.shell(from, "/usr/local/bin/pb ssh "+machine+" -- -o BatchMode=yes 'echo $SSH_CONNECTION >"+file+"; sleep 5'")
		done <- err
	}()
	err = waitFor(20*time.Second, func() error {
		out, err := e.docker(machine, "bash", "-c", `read -r _ port _ <`+file+` && ss -tnpH "sport = :$port" | grep -o 'pid=[0-9]*' | head -1`)
		if pid = strings.TrimPrefix(strings.TrimSpace(out), "pid="); err == nil && pid == "" {
			err = errors.New("nobody holds the SSH session's connection")
		}
		return err
	})
	if err = errors.Join(err, <-done); err == nil {
		process, _ := e.docker(machine, "ps", "-o", "pid=,lstart=,args=", "-p", pid)
		e.t.Logf("%s is served by %s", from, lastBytes(strings.TrimSpace(process), 200))
	}
	return pid, err
}

// ticking is an open stream whose far side prints every 0.2 s.
type ticking struct {
	mu          sync.Mutex
	first, last time.Time
	printed     []byte
	stop        context.CancelFunc
	ended       error // set once pb itself has ended
}

func (s *ticking) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.printed = append(s.printed, p...)
	if bytes.Contains(s.printed[max(0, len(s.printed)-len(p)-6):], []byte("tick-2")) {
		s.last = time.Now()
		if s.first.IsZero() {
			s.first = s.last
		}
	}
	s.printed = s.printed[max(0, len(s.printed)-600):]
	return len(p), nil
}

func (s *ticking) firstAt() time.Time { s.mu.Lock(); defer s.mu.Unlock(); return s.first }
func (s *ticking) lastAt() time.Time  { s.mu.Lock(); defer s.mu.Unlock(); return s.last }
func (s *ticking) tail() string       { s.mu.Lock(); defer s.mu.Unlock(); return string(s.printed) }

// over is why the stream's pb is no longer running, with what it printed last; waitFor does not wait on for it.
func (s *ticking) over() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended == nil {
		return nil
	}
	return backoffStop{fmt.Errorf("pb ended (%w): %s", s.ended, s.printed)}
}

func (s *ticking) silent() time.Duration { return time.Since(s.lastAt()) }

func (e *e2eCore) tick(from, to, kind string) *ticking {
	const loop = "while :; do echo tick-$((1+1)); sleep 0.2; done"
	command := map[string][]string{
		"exec":     {"/usr/local/bin/pb", "exec", to, "--", "sh", "-c", loop},
		"ssh":      {"/usr/local/bin/pb", "ssh", to, "--", "-o", "BatchMode=yes", loop},
		"terminal": {"script", "-qec", "/usr/local/bin/pb connect " + to + " --status-bar off", "/dev/null"},
	}[kind]
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	e.t.Cleanup(cancel)
	s := &ticking{stop: cancel}
	cmd := exec.CommandContext(ctx, "docker", append([]string{"exec", "-i", "-u", "pbt", "-e", "HOME=/home/pbt", "-e", "XDG_RUNTIME_DIR=/run/user/1000", "-e", "TERM=xterm",
		"-w", "/home/pbt", e.ctr(from)}, command...)...)
	cmd.Stdout, cmd.Stderr = s, s
	keys, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		e.t.Fatal(err)
	}
	go func() {
		err := cmd.Wait()
		if err == nil {
			err = errors.New("exit status 0")
		}
		s.mu.Lock()
		s.ended = err
		s.mu.Unlock()
	}()
	if kind == "terminal" {
		go func() { // typed again until the shell is there to read it
			for ctx.Err() == nil && s.lastAt().IsZero() {
				_, _ = io.WriteString(keys, loop+"\n")
				time.Sleep(250 * time.Millisecond)
			}
		}()
	}
	return s
}
