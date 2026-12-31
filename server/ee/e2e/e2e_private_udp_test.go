package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// e2eUDPServer answers every packet with itself on port 19132, as one game server or tunnel endpoint would, and a DNS
// question on 53 with an empty answer when asked to.
const e2eUDPServer = `import socket, sys, threading
def serve(port, answer):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 4 << 20)
    s.bind((sys.argv[1], port))
    while True:
        d, a = s.recvfrom(65535)
        s.sendto(answer(d), a)
if len(sys.argv) > 2:
    threading.Thread(target=serve, args=(53, lambda d: d[:2] + b"\x81\x80" + d[4:]), daemon=True).start()
serve(19132, lambda d: d)`

// e2eUDPClient is an ordinary UDP program: "echo" wants packets of every size back (a lost one is repeated), "until"
// waits for the answers to stop, "rate" sends at argv[4] Mbit/s for argv[5] seconds and prints what came back and how fast.
const e2eUDPClient = `import json, os, socket, sys, threading, time
mode, host, port = sys.argv[1], sys.argv[2], int(sys.argv[3])
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 4 << 20)
s.connect((host, port))
def ask(packet, wait=1.0):
    s.settimeout(wait)
    try:
        s.send(packet)
        return s.recv(65535) == packet
    except OSError:
        return False
if mode == "echo":
    for size in (1, 512, 1200, 1472, 4096, 9000):
        packet = os.urandom(size)
        if not any(ask(packet) for _ in range(4)):
            sys.exit("a %d-byte packet did not come back" % size)
    print("udp-ok")
elif mode == "until":
    if not ask(b"hello", 5):
        sys.exit("no answer to begin with")
    print("answering", flush=True)
    start, silent = time.time(), 0
    while silent < 8 and time.time() - start < 90:
        silent = 0 if ask(b"hello", 0.25) else silent + 1
        time.sleep(0.05)
    print("stopped" if silent >= 8 else "still answering")
else:
    rate, seconds, times, sent = float(sys.argv[4]), float(sys.argv[5]), [], 0
    ask(b"open", 5)
    def read():
        s.settimeout(1.5)
        while True:
            try:
                d = s.recv(65535)
            except OSError:
                return
            times.append(time.monotonic_ns() - int.from_bytes(d[:8], "big"))
    reader = threading.Thread(target=read)
    reader.start()
    start, fill = time.monotonic(), bytes(1192)
    while (now := time.monotonic() - start) < seconds:
        while sent < now * rate * 1e6 / 8 / 1200:
            try:
                s.send(time.monotonic_ns().to_bytes(8, "big") + fill)
            except OSError:
                pass
            sent += 1
        time.sleep(0.001)
    reader.join()
    times.sort()
    print(json.dumps({"sent": sent, "lost": round(100 * (1 - len(times) / sent), 2), "p50": times[len(times) // 2] / 1e6 if times else 0, "p95": times[len(times) * 95 // 100] / 1e6 if times else 0}))`

// TestE2EPrivateUDP uses UDP services of another machine and of a host on its LAN the way a program does: a plain socket
// to their 127.100.x.y address, direct and through the relay. An access rule closes them while packets flow.
func TestE2EPrivateUDP(t *testing.T) {
	e := startE2E(t, []string{"e2e-a", "e2e-b"})
	const user, publisher = "e2e-a", "e2e-b"
	e.startLAN(user, publisher, map[string]string{"e2e-nas": lanNAS, "e2e-print": lanPrint})
	client := func(address, mode string, args ...string) (string, error) {
		return e.shell(user, "python3 /tmp/udp.py "+strings.Join(append([]string{mode, address}, args...), " "))
	}
	e.step("UDP servers on "+publisher+" and its LAN", func() error {
		for _, serve := range [][]string{{"-u", "pbt", e.ctr(publisher), "python3", "-c", e2eUDPServer, "0.0.0.0"}, {e.ctr("e2e-nas"), "python3", "-c", e2eUDPServer, "0.0.0.0", "dns"}} {
			if _, err := e.run(time.Minute, "docker", append([]string{"exec", "-d"}, serve...)...); err != nil {
				return err
			}
		}
		_, err := e.run(time.Minute, "docker", "exec", "-u", "pbt", e.ctr(user), "python3", "-c", "import sys; open('/tmp/udp.py','w').write(sys.argv[1])", e2eUDPClient)
		return err
	})
	var machine struct {
		Address string `json:"assigned_ip"`
	}
	e.step(publisher+"'s address", func() error {
		return waitFor(90*time.Second, func() error {
			err := e.pbJSON(&machine, user, "resolve", publisher)
			if err == nil && machine.Address == "" {
				err = errors.New("no address")
			}
			return err
		})
	})
	echoes := func(what, address string, port int) {
		e.step(what, func() error {
			started := time.Now()
			err := waitFor(60*time.Second, func() error {
				out, err := client(address, "echo", fmt.Sprint(port))
				if err == nil && strings.TrimSpace(out) != "udp-ok" {
					err = errors.New(lastBytes(out, 300))
				}
				return err
			})
			t.Logf("%s: %s:%d after %s", what, address, port, time.Since(started).Round(time.Millisecond))
			return err
		})
	}
	echoes("UDP to "+publisher+"'s own port", machine.Address, 19132)

	var nas struct {
		Address string
		Ports   machineservices.PortList
	}
	e.step("publish a LAN host with a UDP port", func() error {
		return waitFor(60*time.Second, func() error {
			return e.pbJSON(&nas, user, "service", "publish", publisher, lanNAS, "--name", "nas", "--ports", "19132/udp")
		})
	})
	echoes("UDP to a host on its LAN", nas.Address, 19132)

	e.step("the check of the host's common ports finds its DNS server", func() error {
		return waitFor(60*time.Second, func() error {
			var all json.RawMessage
			if err := e.pbJSON(&all, user, "service", "ls", publisher); err != nil {
				return err
			}
			if !strings.Contains(string(all), `"22,80,53/udp,19132/udp"`) {
				return fmt.Errorf("the host's ports are not 22,80,53/udp,19132/udp: %s", lastBytes(string(all), 600))
			}
			return nil
		})
	})

	measure := func(path, address string) {
		for _, rate := range []string{"1", "20", "50", "100"} {
			out, err := client(address, "rate", "19132", rate, "5")
			t.Logf("%s, %s Mbit/s each way: %s %v", path, rate, strings.TrimSpace(out), err)
		}
	}
	plain, err := e.run(time.Minute, "docker", "inspect", "-f", "{{.NetworkSettings.Networks.bridge.IPAddress}}", e.ctr(publisher))
	if err != nil {
		t.Fatal(err)
	}
	measure("plain UDP between the containers", strings.TrimSpace(plain))
	measure("Paperboat direct", machine.Address)

	e.step("a UDP flood leaves commands quick", func() error {
		done := make(chan struct{})
		go func() { defer close(done); _, _ = client(machine.Address, "rate", "19132", "400", "12") }()
		time.Sleep(2 * time.Second)
		var slowest time.Duration
		for range 5 {
			started := time.Now()
			if err := e.pbWant("quick", user, "exec", publisher, "--", "echo", "quick"); err != nil {
				return err
			}
			slowest = max(slowest, time.Since(started))
		}
		t.Logf("slowest of 5 commands during the flood: %s", slowest.Round(time.Millisecond))
		<-done
		if slowest > 5*time.Second {
			return fmt.Errorf("a command took %s during the flood", slowest)
		}
		return nil
	})

	policy := func(rules string) error {
		_, err := e.shell(user, "echo '{\"rules\": ["+rules+"]}' >/tmp/policy.json && pb policy set /tmp/policy.json --yes")
		return err
	}
	e.step("a rule on the host ends UDP that is under way", func() error {
		type result struct {
			out string
			err error
		}
		done := make(chan result, 1)
		go func() {
			out, err := e.run(2*time.Minute, "docker", "exec", "-u", "pbt", e.ctr(user), "python3", "/tmp/udp.py", "until", nas.Address, "19132")
			done <- result{out, err}
		}()
		time.Sleep(3 * time.Second)
		if err := policy(`{"src": ["*"], "dst": ["service:` + publisher + `/nas"], "deny": ["private_access"]}`); err != nil {
			return err
		}
		at := time.Now()
		got := <-done
		t.Logf("UDP stopped %s after the rule", time.Since(at).Round(time.Millisecond))
		if got.err != nil || lastLines(strings.TrimSpace(got.out), 1) != "stopped" {
			return fmt.Errorf("after the rule: %q %v", got.out, got.err)
		}
		return nil
	})
	echoes("the machine's own UDP port stays open", machine.Address, 19132)
	e.step("allow it again", func() error { return policy("") })
	echoes("UDP to the host once allowed again", nas.Address, 19132)

	e.step("block the direct path", e.blockDirect)
	echoes("UDP through the relay", machine.Address, 19132)
	echoes("UDP to a LAN host through the relay", nas.Address, 19132)
	measure("Paperboat relayed", machine.Address)
	e.step("unblock the direct path", e.unblockDirect)
}
