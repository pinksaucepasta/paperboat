package app

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/admission"
)

// TestE2ETeamServices gives a team member one service of the team's machine with an access rule, as "Allow others" does,
// and tries everything else on that machine from the member's own computer. The owner runs the same commands, so each
// refusal is the rule's doing and not the command's.
func TestE2ETeamServices(t *testing.T) {
	e := startE2E(t, []string{"e2e-a", "e2e-t", "e2e-d"})
	const owner, publisher, member, domain = "e2e-a", "e2e-t", "e2e-d", "local.example.test"
	const team = "/usr/local/bin/pb --workspace " + e2eTeam + " "
	const ssh = "ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new -o ConnectTimeout=20 pbt@"
	e.startLAN(member, publisher, map[string]string{"e2e-nas": lanNAS, "e2e-print": lanPrint})
	e.step("both computers hold the LAN hosts' key", func() error {
		key, err := e.shell(member, "cat ~/.ssh/id_ed25519")
		if err == nil {
			_, err = e.pbStdin(owner, key, "bash", "-c", "umask 077 && mkdir -p ~/.ssh && cat >~/.ssh/id_ed25519")
		}
		return err
	})
	type listed struct {
		Machines []struct {
			ID, Alias  string
			AssignedIP string `json:"assigned_ip"`
		}
	}
	var machine struct{ id, address string }
	find := func(workspace string) error {
		var list listed
		if err := e.pbJSON(&list, owner, "--workspace", workspace, "machine", "list"); err != nil {
			return err
		}
		for _, m := range list.Machines {
			if m.Alias == publisher {
				machine.id, machine.address = m.ID, m.AssignedIP
				return nil
			}
		}
		return fmt.Errorf("%s is not in %s: %+v", publisher, workspace, list)
	}
	e.step("the machine is the team's", func() error {
		if err := find("personal"); err != nil {
			return err
		}
		if err := e.teamWrite(owner, "team", "machine", "transfer-to-team", e2eTeam, machine.id, "--confirm", machine.id); err != nil {
			return err
		}
		return waitFor(30*time.Second, func() error { return find(e2eTeam) })
	})
	e.step("a web server on the machine itself", func() error {
		return e.serveMarker(publisher, "8080", "on the machine")
	})
	var nas, print struct{ ID, Address, FQDN string }
	e.step("publish two hosts and their subnet, and offer the exit node", func() error {
		for name, into := range map[string]any{"nas " + lanNAS: &nas, "print " + lanPrint: &print} {
			name, ip, _ := strings.Cut(name, " ")
			if err := waitFor(90*time.Second, func() error {
				return e.pbJSON(into, owner, "--workspace", e2eTeam, "service", "publish", publisher, ip, "--name", name, "--ports", "22,80")
			}); err != nil {
				return err
			}
		}
		if _, err := e.pb(owner, "--workspace", e2eTeam, "service", "publish", publisher, lanSubnet, "--name", "office", "--json"); err != nil {
			return err
		}
		_, err := e.pb(owner, "--workspace", e2eTeam, "exit", "offer", publisher)
		return err
	})
	policy := func(memberRules string) func() error {
		return func() error {
			source := `{"allow_private_access": true, "rules": [{"src": ["user:e2e@example.test"], "dst": ["machine:` + publisher + `"],
				"allow": ["terminal", "exec", "managed_ssh", "files", "private_access", "exit_node"]}` + memberRules + `]}`
			_, err := e.pbStdin(owner, source, "/usr/local/bin/pb", "--workspace", e2eTeam, "policy", "set", "-", "--yes")
			return err
		}
	}
	works := func(machine, what, want, command string) {
		t.Helper()
		started := time.Now()
		if err := waitFor(90*time.Second, func() error {
			out, err := e.shell(machine, command)
			if err == nil && !strings.Contains(out, want) {
				err = fmt.Errorf("printed %q, want %q", lastBytes(out, 300), want)
			}
			return err
		}); err != nil {
			t.Errorf("%s: %s: %v", machine, what, err)
			return
		}
		t.Logf("%s: %s works (%s)", machine, what, time.Since(started).Round(time.Millisecond))
	}
	refused := func(what, want, command string) {
		t.Helper()
		out, err := e.shell(member, command)
		if err == nil && strings.Contains(out, want) {
			t.Errorf("%s: %s is not refused: %s", member, what, lastBytes(out, 300))
			return
		}
		t.Logf("%s: %s is refused: %s", member, what, lastBytes(strings.TrimSpace(fmt.Sprint(out, err)), 160))
	}
	e.step("both computers use the team's names", func() error {
		for _, m := range []string{owner, member} {
			if _, err := e.pb(m, "switch", e2eTeam); err != nil {
				return err
			}
		}
		return nil
	})
	const nasWeb, nasSSH, nasHTTPS = "the service by its address", "ssh to the service's name", "the service's https name"
	open := map[string]string{ // the one service, every way
		nasWeb: "curl -fsS -m 10 http://" + nas.Address + "/", nasSSH: ssh + nas.FQDN + " 'echo web on $(hostname)'",
		nasHTTPS: "curl -fsS -m 10 --resolve " + nas.FQDN + ":443:127.100.0.1 https://" + nas.FQDN + "/",
	}

	e.step("no rule for the member", policy(""))
	works(owner, nasWeb, "web on e2e-nas", open[nasWeb])
	for what, command := range open {
		refused("without a rule, "+what, "web on e2e-nas", command)
	}
	const listed = "the machine in the machine list"
	works(owner, listed, publisher, team+"machine list")
	refused("without a rule, "+listed, publisher, team+"machine list")

	e.step("the rule Allow others writes, for one member", policy(`, {"src": ["user:e2e2@example.test"], "dst": ["service:`+publisher+`/nas"], "allow": ["private_access"]}`))
	for what, command := range open {
		works(member, what, "web on e2e-nas", command)
	}
	works(member, listed+", with what the rule gives", "services nas", team+"machine list")

	// The machine knows this member only by a session of two minutes: idle past it, the next connection is a new one to it.
	time.Sleep(admission.DefaultLifetime + 10*time.Second)
	started := time.Now()
	if out, err := e.shell(member, open[nasWeb]); err != nil || !strings.Contains(out, "web on e2e-nas") {
		t.Errorf("%s: the first connection after %s idle: %q %v", member, admission.DefaultLifetime+10*time.Second, out, err)
	} else {
		t.Logf("%s: the first connection after the session expired took %s", member, time.Since(started).Round(time.Millisecond))
	}

	terminal := `(sleep 8; printf 'echo term-$((6*7))\n'; sleep 3; printf 'exit\n'; sleep 2) | timeout 30 script -qec '` + team + `connect %s' /dev/null 2>&1`
	for _, c := range []struct{ what, want, command string }{
		{"exec", "exec-42", team + "exec " + publisher + " -- sh -c 'echo exec-$((6*7))'"},
		{"exec by the machine's ID", "exec-42", team + "exec " + machine.id + " -- sh -c 'echo exec-$((6*7))'"},
		{"managed ssh", "ssh-42", team + "ssh " + publisher + " -- -o BatchMode=yes 'echo ssh-$((6*7))'"},
		{"a terminal", "term-42", fmt.Sprintf(terminal, publisher)},
		{"a terminal by the machine's ID", "term-42", fmt.Sprintf(terminal, machine.id)},
		{"sending a file", "sent-42", "echo x >sent.txt && " + team + "send sent.txt --to " + publisher + " && echo sent-$((6*7))"},
		{"a port of the machine by its address", "on the machine", "curl -fsS -m 10 http://" + machine.address + ":8080/"},
		{"another service by its address", "web on e2e-print", "curl -fsS -m 10 http://" + print.Address + "/"},
		{"ssh to another service's name", "web on e2e-print", ssh + print.FQDN + " 'echo web on $(hostname)'"},
		{"a host of the subnet", "web on e2e-print", ssh + lanPrint + "." + publisher + "." + domain + " 'echo web on $(hostname)'"},
		{"the exit node", "exit-42", team + "exit use " + publisher + " && echo exit-$((6*7)); s=$?; " + team + "exit off >/dev/null; exit $s"},
		{"another service in the list", "print", team + "service ls"},
	} {
		works(owner, c.what, c.want, c.command)
		refused(c.what, c.want, c.command)
	}
	for what, command := range open { // all of it still open, so none of the refusals was a broken connection
		works(member, what+" after the refusals", "web on e2e-nas", command)
	}

	done := make(chan time.Time, 1)
	go func() {
		_, _ = e.run(3*time.Minute, "docker", "exec", "-u", "pbt", "-e", "HOME=/home/pbt", "-w", "/home/pbt", e.ctr(member), "bash", "-c", ssh+nas.FQDN+" 'touch /tmp/open; sleep 150'")
		done <- time.Now()
	}()
	e.step("the member holds a session open", func() error {
		return waitFor(30*time.Second, func() error { _, err := e.docker("e2e-nas", "test", "-e", "/tmp/open"); return err })
	})
	at := time.Now()
	e.step("the rule is removed", policy(""))
	select {
	case ended := <-done:
		t.Logf("the open session ended %s after the rule was removed", ended.Sub(at).Round(time.Millisecond))
	case <-time.After(45 * time.Second):
		t.Error("the open session was still running 45 s after the rule was removed")
	}
	for what, command := range open {
		refused("once the rule is gone, "+what, "web on e2e-nas", command)
	}
	refused("once the rule is gone, "+listed, publisher, team+"machine list")
	works(owner, nasWeb+" at the end", "web on e2e-nas", open[nasWeb])
}
