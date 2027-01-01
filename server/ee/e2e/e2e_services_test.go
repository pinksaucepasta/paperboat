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

// The LAN of TestE2EServices: a docker network only the publishing machine joins, so the other machine has no route to it.
const (
	lanSubnet = "10.231.77.0/24"
	lanNAS    = "10.231.77.20" // published as a host
	lanPrint  = "10.231.77.50" // never published itself: reached through the published subnet
	lanQuiet  = "10.231.77.99" // nothing has this address
	// A web server on the "internet": an address outside every network of the test, which only the exit machine has a route to.
	internetSite = "198.51.100.10"
)

// TestE2EServices publishes a LAN host and then the LAN's subnet on one machine and uses them from another one the way a
// user does: curl, ssh and scp on the 127.100.128.x address, the https name, and the names ssh accepts.
func TestE2EServices(t *testing.T) {
	e := startE2E(t, []string{"e2e-a", "e2e-b"})
	const user, publisher, domain = "e2e-a", "e2e-b", "local.example.test"
	e.startLAN(user, publisher, map[string]string{"e2e-nas": lanNAS, "e2e-print": lanPrint})
	e.step(user+" itself has no way to the LAN", func() error {
		if out, err := e.shell(user, "curl -sS -m 5 http://"+lanNAS+"/"); err == nil {
			return fmt.Errorf("%s reached %s without Paperboat: %s", user, lanNAS, out)
		}
		return nil
	})

	// check is a step the later ones do not need: it fails the test and lets them run, so one run shows everything broken.
	check := func(name string, fn func() error) {
		t.Helper()
		started := time.Now()
		if err := fn(); err != nil {
			t.Errorf("step %q failed after %s: %v", name, time.Since(started).Round(time.Millisecond), err)
		}
	}
	t.Cleanup(func() {
		if t.Failed() {
			e.diagnose()
		}
	})
	// use runs a command as the user would type it and wants its last line; the first use after publishing waits for the
	// daemon to learn of the service.
	use := func(want, command string) {
		t.Helper()
		check("$ "+command, func() error {
			started := time.Now()
			return waitFor(45*time.Second, func() error {
				out, err := e.shell(user, command)
				if err != nil {
					return err
				}
				if got := lastLines(strings.TrimSpace(out), 1); got != want {
					return fmt.Errorf("printed %q, want %q", lastBytes(out, 300), want)
				}
				t.Logf("%s: %s -> %s (%s after the step began)", user, command, want, time.Since(started).Round(time.Millisecond))
				return nil
			})
		})
	}
	ssh := "ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new pbt@"

	var nas struct {
		ID, Address, FQDN string
		Ports             machineservices.PortList
	}
	e.step("publish the host", func() error {
		return waitFor(90*time.Second, func() error { return e.pbJSON(&nas, user, "service", "publish", publisher, lanNAS, "--name", "nas") })
	})
	t.Logf("published host: address %s, ports %s, name %s", nas.Address, nas.Ports, nas.FQDN)
	if nas.Ports != "22,80" || nas.FQDN != "nas."+domain {
		t.Errorf("published host = %+v, want ports 22,80 found and the name nas.%s", nas, domain)
	}
	use("web on e2e-nas", "curl -fsS -m 10 http://"+nas.Address+"/")
	use("e2e-nas", ssh+nas.Address+" hostname")
	use("e2e-nas", ssh+nas.FQDN+" hostname")
	use("e2e-nas", "scp -q -o BatchMode=yes -o StrictHostKeyChecking=accept-new pbt@"+nas.Address+":/etc/hostname /tmp/from-nas && cat /tmp/from-nas")
	// --resolve stands in for the public wildcard record, which answers every name of the domain with this address.
	https := "curl -fsS -m 10 --resolve " + nas.FQDN + ":443:127.100.0.1 https://" + nas.FQDN + "/"
	use("web on e2e-nas", https)

	e.step("publish the subnet", func() error {
		_, err := e.pb(user, "service", "publish", publisher, lanSubnet, "--name", "office", "--json")
		return err
	})
	type subnetHost struct {
		IP, Address string
		Ports       machineservices.PortList
	}
	var printer subnetHost
	e.step("the subnet's scan finds its hosts", func() error {
		return waitFor(60*time.Second, func() error {
			var found []subnetHost
			if err := e.pbJSON(&found, user, "service", "hosts", "office."+publisher); err != nil {
				return err
			}
			for _, host := range found {
				if host.IP == lanPrint && host.Ports == "22,80" {
					printer = host
					return nil
				}
			}
			return fmt.Errorf("%s with ports 22,80 is not among the hosts: %+v", lanPrint, found)
		})
	})
	t.Logf("subnet host %s: address %s, ports %s", printer.IP, printer.Address, printer.Ports)
	use("web on e2e-print", "curl -fsS -m 10 http://"+printer.Address+"/")
	use("e2e-print", ssh+printer.Address+" hostname")
	use("e2e-print", ssh+lanPrint+"."+publisher+"."+domain+" hostname")

	// fails wants the command to fail, saying why.
	fails := func(what, command, why string) {
		t.Helper()
		check(what, func() error {
			return waitFor(45*time.Second, func() error {
				out, err := e.shell(user, command)
				if err == nil {
					return fmt.Errorf("still works: %s", lastBytes(out, 200))
				}
				if !strings.Contains(strings.ToLower(err.Error()), why) {
					return fmt.Errorf("does not say %q: %s", why, lastBytes(err.Error(), 500))
				}
				t.Logf("%s: %s -> %s", what, command, lastBytes(err.Error(), 400))
				return nil
			})
		})
	}
	fails("a host nobody has", ssh+lanQuiet+"."+publisher+"."+domain+" hostname", "answer")
	fails("a port nothing listens on", "ssh -p 2222 -o BatchMode=yes -o StrictHostKeyChecking=accept-new pbt@"+nas.FQDN+" hostname", "listening")
	fails("a name nobody published", ssh+"nobody."+publisher+"."+domain+" hostname", "not a published")

	e.exitNode(check, user, publisher)

	// An access rule on the published host closes it by every route, also through the subnet around it.
	policy := func(rules string) func() error {
		return func() error {
			_, err := e.shell(user, "echo '{\"rules\": ["+rules+"]}' >/tmp/policy.json && pb policy set /tmp/policy.json --yes")
			return err
		}
	}
	e.step("deny the published host", policy(`{"src": ["*"], "dst": ["service:`+publisher+`/nas"], "deny": ["private_access"]}`))
	fails("a denied host by its name", ssh+nas.FQDN+" hostname", "access rule blocks")
	fails("a denied host through its subnet", ssh+lanNAS+"."+publisher+"."+domain+" hostname", "access rule blocks")
	fails("a denied host by its address", "curl -fsS -m 10 http://"+nas.Address+"/", "")
	fails("a denied host's https name", https, "")
	use("e2e-print", ssh+lanPrint+"."+publisher+"."+domain+" hostname")
	e.step("allow it again", policy(""))
	use("e2e-nas", ssh+nas.FQDN+" hostname")

	// ends starts an ssh session, cuts its access with cut and wants the session gone soon after.
	ends := func(what, host string, cut func() error) {
		t.Helper()
		check(what, func() error {
			done := make(chan time.Time, 1)
			go func() {
				_, _ = e.run(3*time.Minute, "docker", "exec", "-u", "pbt", "-e", "HOME=/home/pbt", "-w", "/home/pbt", e.ctr(user), "bash", "-c", ssh+host+" 'touch /tmp/open; sleep 120'")
				done <- time.Now()
			}()
			if err := waitFor(20*time.Second, func() error { _, err := e.docker("e2e-nas", "test", "-e", "/tmp/open"); return err }); err != nil {
				return fmt.Errorf("the session never opened: %w", err)
			}
			_, _ = e.docker("e2e-nas", "rm", "-f", "/tmp/open")
			at := time.Now()
			if err := cut(); err != nil {
				return err
			}
			select {
			case ended := <-done:
				t.Logf("%s: the open session ended %s later", what, ended.Sub(at).Round(time.Millisecond))
				return nil
			case <-time.After(45 * time.Second):
				return errors.New("the open session was still running 45 s later")
			}
		})
	}
	ends("the publishing machine stops mid-session", nas.FQDN, func() error { _, err := e.docker(publisher, "systemctl", "stop", "paperboatd"); return err })
	fails("the publishing machine is offline", ssh+nas.FQDN+" hostname", "offline")
	e.step("the publishing machine starts again", func() error { _, err := e.docker(publisher, "systemctl", "start", "paperboatd"); return err })
	use("e2e-nas", ssh+nas.Address+" hostname")
	ends("unpublished mid-session", nas.Address, func() error { _, err := e.pb(user, "service", "unpublish", "nas."+publisher); return err })
	fails("an unpublished host's https name stops", https, "")
	e.step("unpublish the subnet", func() error { _, err := e.pb(user, "service", "unpublish", "office."+publisher); return err })
	fails("an unpublished subnet's host address stops", "curl -fsS -m 10 http://"+printer.Address+"/", "")
	fails("ssh to an unpublished subnet's host stops", ssh+lanPrint+"."+publisher+"."+domain+" hostname", "not a published")
}

// startLAN runs hosts (name to address) with sshd, which takes user's key, and a web server on a network only publisher joins.
func (e *e2eCore) startLAN(user, publisher string, hosts map[string]string) {
	network := "e2e-lan-" + e.id
	e.t.Cleanup(func() { // before e.cleanup: the network goes once nothing uses it
		for name := range hosts {
			_, _ = e.run(time.Minute, "docker", "rm", "-f", e.ctr(name))
		}
		_, _ = e.run(time.Minute, "docker", "network", "disconnect", "-f", network, e.ctr(publisher))
		_, _ = e.run(time.Minute, "docker", "network", "rm", network)
	})
	e.step("LAN hosts on a network only "+publisher+" joins", func() error {
		if _, err := e.shell(user, "mkdir -p ~/.ssh && chmod 700 ~/.ssh && ssh-keygen -q -t ed25519 -N '' -f ~/.ssh/id_ed25519"); err != nil {
			return err
		}
		key, err := e.shell(user, "cat ~/.ssh/id_ed25519.pub")
		if err != nil {
			return err
		}
		if _, err := e.run(time.Minute, "docker", "network", "create", "--internal", "--subnet", lanSubnet, network); err != nil {
			return err
		}
		if _, err := e.run(time.Minute, "docker", "network", "connect", network, e.ctr(publisher)); err != nil {
			return err
		}
		for name, ip := range hosts {
			serve := `rm -f /etc/ssh/ssh_host_* && ssh-keygen -A && mkdir -p /run/sshd /srv/www && echo "web on $(hostname)" >/srv/www/index.html &&
				install -d -m 700 -o pbt -g pbt /home/pbt/.ssh && echo "$KEY" >/home/pbt/.ssh/authorized_keys && chown pbt:pbt /home/pbt/.ssh/authorized_keys &&
				(cd /srv/www && python3 -m http.server 80 >/dev/null 2>&1 &) && exec /usr/sbin/sshd -D`
			if _, err := e.run(time.Minute, "docker", "run", "-d", "--name", e.ctr(name), "--hostname", name, "--cap-add", "NET_ADMIN", "--network", network, "--ip", ip,
				"-e", "KEY="+strings.TrimSpace(key), "paperboat-e2e-machine", "bash", "-c", serve); err != nil {
				return err
			}
		}
		if _, err := e.docker("e2e-print", "ip", "address", "add", internetSite+"/32", "dev", "lo"); err != nil {
			return err
		}
		if _, err := e.docker(publisher, "ip", "route", "add", internetSite, "via", lanPrint); err != nil {
			return err
		}
		return waitFor(30*time.Second, func() error {
			for _, ip := range []string{lanNAS, lanPrint, internetSite} {
				if _, err := e.docker(publisher, "curl", "-fsS", "-m", "5", "http://"+ip+"/"); err != nil {
					return err
				}
			}
			return nil
		})
	})
}

// exitNode sends one app through the publishing machine with the SOCKS5 address pb prints: the site is reached only that
// way, the exit's own network never is, and nothing goes out directly once the machine stops offering it.
func (e *e2eCore) exitNode(check func(string, func() error), user, exit string) {
	var status struct{ State, SOCKS5 string }
	curl := func(target string) (string, error) {
		return e.shell(user, "curl -fsS -m 10 --proxy socks5h://"+status.SOCKS5+" http://"+target+"/")
	}
	check("exit node: offer, use, and the SOCKS5 address", func() error {
		if _, err := e.pb(user, "exit", "offer", exit); err != nil {
			return err
		}
		if err := waitFor(30*time.Second, func() error { _, err := e.pb(user, "exit", "use", exit); return err }); err != nil {
			return err
		}
		return waitFor(45*time.Second, func() error {
			if err := e.pbJSON(&status, user, "exit", "status"); err != nil {
				return err
			}
			if status.SOCKS5 == "" {
				return fmt.Errorf("no SOCKS5 address: %+v", status)
			}
			return nil
		})
	})
	check("exit node: an app reaches the internet through it", func() error {
		if out, err := e.shell(user, "curl -sS -m 5 http://"+internetSite+"/"); err == nil {
			return fmt.Errorf("%s reached the site without the exit: %s", user, out)
		}
		return waitFor(45*time.Second, func() error {
			out, err := curl(internetSite)
			if err == nil && strings.TrimSpace(out) != "web on e2e-print" {
				err = fmt.Errorf("printed %q", out)
			}
			if err == nil {
				e.t.Logf("curl --proxy socks5h://%s http://%s/ -> %s", status.SOCKS5, internetSite, strings.TrimSpace(out))
			}
			return err
		})
	})
	check("exit node: its own network stays closed", func() error {
		if out, err := curl(lanNAS); err == nil && strings.Contains(out, "e2e-nas") {
			return fmt.Errorf("the exit reached %s: %s", lanNAS, out)
		}
		return nil
	})
	check("exit node: in use, it goes on while the server is away", func() error {
		// One connection stays open all along and asks for the page only at the end.
		const kept = 150
		open := make(chan error, 1)
		go func() {
			out, err := e.run((kept+30)*time.Second, "docker", "exec", "-u", "pbt", e.ctr(user), "bash", "-c",
				fmt.Sprintf("(sleep %d; printf 'GET / HTTP/1.0\\r\\n\\r\\n'; sleep 5) | timeout %d curl -sSN --proxy socks5h://%s telnet://%s:80", kept, kept+15, status.SOCKS5, internetSite))
			if !strings.Contains(out, "web on e2e-print") {
				open <- fmt.Errorf("the connection that was open did not last: %q %v", out, err)
			}
			close(open)
		}()
		var failed []string
		for _, outage := range []time.Duration{15 * time.Second, 75 * time.Second} { // the second lasts until machines count as offline
			if err := e.stopServer(); err != nil {
				return err
			}
			for begin, back := time.Now(), false; time.Since(begin) < outage+30*time.Second; time.Sleep(3 * time.Second) {
				if !back && time.Since(begin) >= outage {
					if err := e.startServer(false); err != nil {
						return err
					}
					back = true
				}
				start := time.Now()
				if out, err := curl(internetSite); err != nil {
					failed = append(failed, fmt.Sprintf("%s after a stop of %s: %v %s", start.Sub(begin).Round(time.Second), outage, err, strings.TrimSpace(out)))
				} else if took := time.Since(start); took > 2*time.Second {
					e.t.Logf("%s after a stop of %s: took %s", start.Sub(begin).Round(time.Second), outage, took)
				}
			}
		}
		if len(failed) > 0 {
			return fmt.Errorf("%d connections failed: %s", len(failed), strings.Join(failed, "; "))
		}
		return <-open
	})
	check("exit node: nothing gets through once it is not offered", func() error {
		if _, err := e.pb(user, "exit", "stop", exit); err != nil {
			return err
		}
		return waitFor(45*time.Second, func() error {
			if out, err := curl(internetSite); err == nil {
				return fmt.Errorf("still reached: %s", out)
			}
			return nil
		})
	})
	check("exit node: off", func() error { _, err := e.pb(user, "exit", "off"); return err })
}

// shell runs a command line in the machine as its user.
func (e *e2eCore) shell(machine, command string) (string, error) {
	return e.run(45*time.Second, "docker", "exec", "-u", "pbt", "-e", "HOME=/home/pbt", "-e", "XDG_RUNTIME_DIR=/run/user/1000", "-w", "/home/pbt",
		e.ctr(machine), "bash", "-c", command)
}

// pbJSON runs pb with --json and decodes what it printed.
func (e *e2eCore) pbJSON(into any, machine string, args ...string) error {
	out, err := e.pb(machine, append(args, "--json")...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), into); err != nil {
		return errors.Join(err, fmt.Errorf("pb %s printed %s", strings.Join(args, " "), lastBytes(out, 300)))
	}
	return nil
}
