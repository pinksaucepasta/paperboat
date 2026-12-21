package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// The LAN of TestE2EServices: a docker network only the publishing machine joins, so the other machine has no route to it.
const (
	lanSubnet = "10.231.77.0/24"
	lanNAS    = "10.231.77.20" // published as a host
	lanPrint  = "10.231.77.50" // never published itself: reached through the published subnet
	lanQuiet  = "10.231.77.99" // nothing has this address
)

// TestE2EServices publishes a LAN host and then the LAN's subnet on one machine and uses them from another one the way a
// user does: curl, ssh and scp on the 127.100.128.x address, the https name, and the names ssh accepts.
func TestE2EServices(t *testing.T) {
	e := startE2E(t, []string{"e2e-a", "e2e-b"})
	const user, publisher, domain = "e2e-a", "e2e-b", "local.example.test"
	network := "e2e-lan-" + e.id
	hosts := map[string]string{"e2e-nas": lanNAS, "e2e-print": lanPrint}
	t.Cleanup(func() { // before e.cleanup: the network goes once nothing uses it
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
			if _, err := e.run(time.Minute, "docker", "run", "-d", "--name", e.ctr(name), "--hostname", name, "--network", network, "--ip", ip,
				"-e", "KEY="+strings.TrimSpace(key), "paperboat-e2e-machine", "bash", "-c", serve); err != nil {
				return err
			}
		}
		return waitFor(30*time.Second, func() error {
			for _, ip := range hosts {
				if _, err := e.docker(publisher, "curl", "-fsS", "-m", "5", "http://"+ip+"/"); err != nil {
					return err
				}
			}
			return nil
		})
	})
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

	var nas struct{ ID, Address, Ports, FQDN string }
	e.step("publish the host", func() error {
		return waitFor(90*time.Second, func() error { return e.pbJSON(&nas, user, "service", "publish", publisher, lanNAS, "--name", "nas") })
	})
	t.Logf("published host: address %s, ports %s, name %s", nas.Address, nas.Ports, nas.FQDN)
	if nas.Ports != "22,80" || nas.FQDN != "nas."+publisher+"."+domain {
		t.Errorf("published host = %+v, want ports 22,80 found and the name nas.%s.%s", nas, publisher, domain)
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
	var printer struct{ IP, Address, Ports string }
	e.step("the subnet's scan finds its hosts", func() error {
		return waitFor(60*time.Second, func() error {
			var found []struct{ IP, Address, Ports string }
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

	fails := func(what, command string) {
		t.Helper()
		check(what, func() error {
			return waitFor(30*time.Second, func() error {
				out, err := e.shell(user, command)
				if err == nil {
					return fmt.Errorf("still works: %s", lastBytes(out, 200))
				}
				t.Logf("%s: %s -> %s", what, command, lastBytes(err.Error(), 400))
				return nil
			})
		})
	}
	fails("a host nobody has answers with a reason", ssh+lanQuiet+"."+publisher+"."+domain+" hostname")
	e.step("unpublish the host", func() error { _, err := e.pb(user, "service", "unpublish", "nas."+publisher); return err })
	fails("an unpublished host's https name stops", https)
	e.step("unpublish the subnet", func() error { _, err := e.pb(user, "service", "unpublish", "office."+publisher); return err })
	fails("an unpublished subnet's host address stops", "curl -fsS -m 10 http://"+printer.Address+"/")
	fails("ssh to an unpublished subnet's host stops", ssh+lanPrint+"."+publisher+"."+domain+" hostname")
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
