package e2e

import (
	"bufio"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

//go:embed testdata/bad_network_person.py
var badNetworkPerson string

//go:embed testdata/bad_network_program.py
var badNetworkProgram string

// floodBytes is what the program prints at once while the person goes on typing.
const floodBytes = 500 << 20

// terminalCase is what a person saw at their terminal during one case.
type terminalCase struct {
	Ended, Error, Shell, Sent                       string
	OK                                              bool
	Unanswered, Lines, Missing, Marks, Again, Bytes int
	Median, P99                                     int // ms from a key to its answer on the screen
	Silences                                        [][2]float64
	Notices, Strange                                []string
	At, Seconds                                     float64
}

// goesOn is how long after healed the terminal's last silence since the fault went on.
func (c terminalCase) goesOn(fault, healed time.Time) time.Duration {
	after := time.Duration(0)
	for _, silence := range c.Silences {
		if end := time.UnixMilli(int64(silence[1] * 1000)); end.After(fault) {
			after = max(after, end.Sub(healed))
		}
	}
	return after
}

func (c terminalCase) longest() time.Duration {
	longest := 0.0
	for _, silence := range c.Silences {
		longest = max(longest, silence[1]-silence[0])
	}
	return time.Duration(longest * float64(time.Second))
}

// person sits at one terminal: bad_network_person.py in the machine called client.
type person struct {
	path, client string
	stdin        io.WriteCloser
	answers      chan string
	stderr       *syncBuffer
}

func (p *person) ask(command string, limit time.Duration) (answer terminalCase, err error) {
	if _, err := io.WriteString(p.stdin, command+"\n"); err != nil {
		return answer, fmt.Errorf("%s: %w: %s", p.path, err, lastBytes(p.stderr.String(), 1000))
	}
	select {
	case line, open := <-p.answers:
		if err := json.Unmarshal([]byte(line), &answer); err != nil || !open {
			return answer, fmt.Errorf("%s: %q answered %q: %s", p.path, command, lastBytes(line, 300), lastBytes(p.stderr.String(), 1000))
		}
	case <-time.After(limit):
		return answer, fmt.Errorf("%s: %q was not answered within %s", p.path, command, limit)
	}
	if answer.Ended != "" || answer.Error != "" {
		return answer, fmt.Errorf("%s: %s %s", p.path, answer.Error, answer.Ended)
	}
	return answer, nil
}

func (e *e2eCore) sitDown(path, client, machine, keys string) (*person, error) {
	cmd := exec.Command("docker", "exec", "-i", "-u", "pbt", "-e", "HOME=/home/pbt", "-e", "XDG_RUNTIME_DIR=/run/user/1000", "-w", "/home/pbt",
		e.ctr(client), "python3", "-c", badNetworkPerson, machine, "python3", "/tmp/program.py", keys, fmt.Sprint(floodBytes))
	p := &person{path: path, client: client, answers: make(chan string, 1), stderr: &syncBuffer{}}
	cmd.Stderr = p.stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	e.t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	p.stdin = stdin
	go func() {
		defer close(p.answers)
		lines := bufio.NewScanner(stdout)
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			p.answers <- lines.Text()
		}
	}()
	return p, nil
}

// TestE2EBadNetwork types into two open terminals of one machine, one over the direct path and one over the relay, while
// packets are lost, the network goes away, the computer's address changes and pb or the relay is killed. The program there
// notes every key it gets and answers it, and numbers every line it prints: each key arrives once, each line once or with
// the mark where some are missing.
func TestE2EBadNetwork(t *testing.T) {
	const machine, near, far = "e2e-a", "e2e-b", "e2e-t"
	e := startE2E(t, []string{machine, near, far})
	paths := map[string]string{near: "direct", far: "regional_relay"}
	e.step("one computer reaches the machine over the relay only", func() error {
		if err := e.directRules("-I", far); err != nil {
			return err
		}
		for client, path := range paths {
			if err := waitFor(90*time.Second, func() error { return e.answersOver(path, client, machine) }); err != nil {
				return err
			}
		}
		return nil
	})
	var people []*person
	keysOf := func(p *person) string { return "/tmp/keys-" + p.client }
	all := func(do func(*person) error) error {
		done := make(chan error, len(people))
		for _, p := range people {
			go func() { done <- do(p) }()
		}
		var err error
		for range people {
			err = errors.Join(err, <-done)
		}
		return err
	}
	start := func() error {
		return all(func(p *person) error {
			answer, err := p.ask("start", 2*time.Minute)
			if err == nil && !answer.OK {
				err = fmt.Errorf("%s: the program did not start: %q", p.path, answer.Shell)
			}
			return err
		})
	}
	e.step("two terminals", func() error {
		program := filepath.Join(e.work, "program.py")
		if err := os.WriteFile(program, []byte(badNetworkProgram), 0o644); err != nil {
			return err
		}
		if _, err := e.run(time.Minute, "docker", "cp", program, e.ctr(machine)+":/tmp/program.py"); err != nil {
			return err
		}
		if _, err := e.docker(machine, "chmod", "644", "/tmp/program.py"); err != nil {
			return err
		}
		for client, path := range paths {
			p, err := e.sitDown(path, client, machine, "/tmp/keys-"+client)
			if err != nil {
				return err
			}
			people = append(people, p)
		}
		return start()
	})

	in := func(machines []string, command string) func() error {
		return func() (err error) {
			for _, name := range machines {
				_, one := e.docker(name, "bash", "-c", command)
				err = errors.Join(err, one)
			}
			return err
		}
	}
	clients := []string{near, far}
	netem := func(shape string) func() error { // on every machine's way out: a packet passes one of them in each direction
		return in(e.machines, "tc qdisc replace dev eth0 root netem "+shape+" limit 100000")
	}
	noNetem := in(e.machines, "tc qdisc del dev eth0 root")
	killPB := func(name string) error {
		pid, err := e.daemonPID(name)
		if err != nil {
			return err
		}
		child, err := e.hostChild(name)
		if err != nil {
			return err
		}
		_, err = e.docker(name, "bash", "-c", "kill -9 "+pid+" "+child)
		return err
	}
	type limits struct {
		goesOn, median, p99 time.Duration
	}
	var table strings.Builder
	fmt.Fprintf(&table, "%-34s %-15s %6s %6s %9s %8s %5s %8s %8s %8s\n", "case", "path", "keys", "lines", "missing", "marks", "again", "goes on", "median", "99th")
	typed, got := map[string]int{}, map[string]int{} // keys typed and keys the program had before the case
	// One case: the fault, held for as long as it lasts, then healed, and typing for a while after it.
	run := func(name string, limit limits, fault func() error, lasts time.Duration, heal func() error, after time.Duration) {
		e.step(name, func() error {
			if err := all(func(p *person) error {
				keys, err := e.docker(machine, "cat", keysOf(p))
				if err != nil {
					return err
				}
				_, err = p.ask(fmt.Sprintf("begin %d", len(keys)), time.Minute)
				return err
			}); err != nil {
				return err
			}
			time.Sleep(time.Second)
			from := time.Now()
			if fault != nil {
				if err := fault(); err != nil {
					return err
				}
			}
			time.Sleep(lasts)
			healed := time.Now()
			if heal != nil {
				if err := heal(); err != nil {
					return err
				}
			}
			time.Sleep(after)
			seen := make(map[string]terminalCase)
			answers := make(chan func(), len(people))
			err := all(func(p *person) error {
				answer, err := p.ask("end", 4*time.Minute)
				answers <- func() { seen[p.client] = answer }
				return err
			})
			for range people {
				(<-answers)()
			}
			for _, p := range people {
				c := seen[p.client]
				goesOn := c.goesOn(from, healed)
				if heal == nil && lasts == 0 && fault == nil {
					goesOn = c.longest()
				}
				fmt.Fprintf(&table, "%-34s %-15s %6d %6d %9d %8d %5d %7.1fs %6dms %6dms\n", name, p.path, len(c.Sent)-typed[p.client], c.Lines, c.Missing, c.Marks, c.Again, goesOn.Seconds(), c.Median, c.P99)
				t.Logf("%s, %s: silences %.3f, pb said %q, strange %q", name, p.path, c.Silences, c.Notices, c.Strange)
				keys, readErr := e.docker(machine, "cat", keysOf(p))
				if readErr != nil {
					err = errors.Join(err, readErr)
				} else if sent, arrived := c.Sent[typed[p.client]:], keys[got[p.client]:]; arrived != sent {
					err = errors.Join(err, fmt.Errorf("%s: %d keys typed, the program got %d: they part at key %d", p.path, len(sent), len(arrived), partAt(sent, arrived)))
				}
				typed[p.client], got[p.client] = len(c.Sent), len(keys)
				switch {
				case !c.OK:
					err = errors.Join(err, fmt.Errorf("%s: %d keys were never answered", p.path, c.Unanswered))
				case c.Again > 0 || len(c.Strange) > 0:
					err = errors.Join(err, fmt.Errorf("%s: %d lines came twice, and %q", p.path, c.Again, c.Strange))
				case c.Missing > 0 || c.Marks > 0:
					err = errors.Join(err, fmt.Errorf("%s: %d lines are missing, %d marks", p.path, c.Missing, c.Marks))
				case goesOn > limit.goesOn:
					err = errors.Join(err, fmt.Errorf("%s: went on after %s, limit %s", p.path, goesOn, limit.goesOn))
				case limit.median > 0 && int64(c.Median) > limit.median.Milliseconds() || limit.p99 > 0 && int64(c.P99) > limit.p99.Milliseconds():
					err = errors.Join(err, fmt.Errorf("%s: a key took %d ms, 99th %d ms, limits %s and %s", p.path, c.Median, c.P99, limit.median, limit.p99))
				}
			}
			if err != nil {
				t.Errorf("%s: %v", name, err) // the other cases are measured all the same
			}
			return nil
		})
	}
	const second = time.Second
	t.Cleanup(func() { t.Logf("measured:\n%s", table.String()) })
	run("nothing wrong", limits{goesOn: second, median: second, p99: second}, nil, 0, nil, 5*second)
	run("1 % loss", limits{goesOn: 5 * second}, netem("loss 1%"), 10*second, noNetem, second)
	run("5 % loss", limits{goesOn: 5 * second}, netem("loss 5%"), 10*second, noNetem, second)
	run("20 % loss", limits{goesOn: 10 * second}, netem("loss 20%"), 15*second, noNetem, second)
	run("300 ms and 5 % loss", limits{goesOn: 10 * second}, netem("delay 150ms loss 5%"), 15*second, noNetem, second)
	cut := in(clients, "iptables -w -I INPUT -i eth0 -j DROP && iptables -w -I OUTPUT -o eth0 -j DROP")
	mend := in(clients, "iptables -w -D INPUT -i eth0 -j DROP && iptables -w -D OUTPUT -o eth0 -j DROP")
	run("no network for 1 s", limits{goesOn: 10 * second}, cut, second, mend, 5*second)
	run("no network for 15 s", limits{goesOn: 30 * second}, cut, 15*second, mend, 8*second)
	// Slow as well: the history's answer then comes well behind the live output.
	slowCut := func() error { return errors.Join(netem("delay 100ms")(), cut()) }
	run("no network for 90 s, then slow", limits{goesOn: 60 * second}, slowCut, 90*second, mend, 8*second)
	e.step("a fast network again", noNetem)
	run("another address", limits{goesOn: 60 * second}, in(clients,
		`read -r _ _ _ old _ < <(ip -o -4 addr show dev eth0) && gateway=$(ip route show default | cut -d' ' -f3) &&
		new=$(echo "$old" | sed -E 's/^([0-9]+\.[0-9]+)\.[0-9]+\./\1.200./') &&
		ip addr del "$old" dev eth0 && ip addr add "$new" broadcast + dev eth0 && ip route replace default via "$gateway"`), 0, nil, 20*second)
	run("the relay is killed", limits{goesOn: 60 * second}, func() error {
		_, err := e.run(time.Minute, "pkill", "-9", "-f", filepath.Join(e.work, "bin", "paperboat-relay"))
		return err
	}, 0, nil, 20*second)
	run("the machine's pb is killed", limits{goesOn: 60 * second}, func() error { return killPB(machine) }, 0, nil, 20*second)
	run("the computer's pb is killed", limits{goesOn: 60 * second}, func() error { return errors.Join(killPB(near), killPB(far)) }, 0, nil, 20*second)
	run("500 MB of output", limits{goesOn: 10 * second}, func() error {
		return all(func(p *person) error {
			started := time.Now()
			if _, err := p.ask("key F", time.Minute); err != nil {
				return err
			}
			answer, err := p.ask("flooded 120", 3*time.Minute)
			if err == nil && !answer.OK {
				err = fmt.Errorf("%s: only %d MB came in %s", p.path, answer.Bytes>>20, time.Since(started))
			}
			t.Logf("%s: %d MB in %s", p.path, answer.Bytes>>20, time.Since(started).Round(100*time.Millisecond))
			return err
		})
	}, 0, nil, second)

	ctrlC := func(name string) {
		e.step("Ctrl-C in a flood, "+name, func() error {
			if err := all(func(p *person) error { _, err := p.ask("key G", time.Minute); return err }); err != nil {
				return err
			}
			time.Sleep(3 * second)
			return all(func(p *person) error {
				gone := make(chan time.Time, 1)
				go func() {
					_ = waitFor(60*second, func() error {
						if out, _ := e.docker(machine, "pgrep", "-f", "program.py "+keysOf(p)); strings.TrimSpace(out) != "" {
							return errors.New("it runs")
						}
						gone <- time.Now()
						return nil
					})
					close(gone)
				}()
				answer, err := p.ask("ctrl-c", 2*time.Minute)
				if err != nil {
					return err
				}
				ended, isGone := <-gone
				took := ended.Sub(time.UnixMilli(int64(answer.At * 1000)))
				fmt.Fprintf(&table, "Ctrl-C in a flood, %-15s %-15s the program is gone after %.1f s, the shell answers after %.1f s, %d KB painted\n", name, p.path, took.Seconds(), answer.Seconds, answer.Bytes>>10)
				if !isGone || !answer.OK || took > 5*second || answer.Seconds > 10 {
					t.Errorf("%s: after Ctrl-C the program is gone: %v (%s), the shell answers: %v (%.1f s): %q", p.path, isGone, took, answer.OK, answer.Seconds, answer.Shell)
				}
				return nil
			})
		})
	}
	ctrlC("good network")
	e.step("the program again", start)
	e.step("300 ms and 5 % loss", netem("delay 150ms loss 5%"))
	ctrlC("300 ms, 5 % loss")
}

func partAt(a, b string) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}
