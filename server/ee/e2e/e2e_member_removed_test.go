package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// removedMemberBound is how long what a removed member holds open may still reach the team's computer: a renewal of the
// signed network is spaced and spread over at most 2.5 s, and the rest is this harness and the request itself.
const removedMemberBound = 5 * time.Second

// savedPolicyGap is how long a member's relayed terminal may stand still when the team saves a policy that changes nothing for them.
const savedPolicyGap = time.Second

// longestGap prints the longest time between two lines of file sys.argv[1] (nanoseconds each) that ends after sys.argv[2].
const longestGap = `import sys, time
at = [int(line) for line in open(sys.argv[1]) if line.strip().isdigit()] + [time.time_ns()]
print(max(b - a for a, b in zip(at, at[1:]) if b > int(sys.argv[2])))`

// TestE2EMemberRemoved removes a member from the team while they have everything open on the team's computer and measures
// when the last thing they did still arrived there. What they opened long ago, past the two minutes of its credential, and
// what they opened just now both end, also when the team's policy was saved many times right before.
func TestE2EMemberRemoved(t *testing.T) { removeMember(t, removal{}) }

// Both computers are containers whose main command is pb daemon --foreground, the team's is a member's own, shared with it,
// they talk through the relay, and the team's computer had just lost the server for a while.
func TestE2EMemberRemovedAfterAnOutage(t *testing.T) {
	removeMember(t, removal{shared: true, relayed: true, containers: true, outage: true})
}

type removal struct{ shared, relayed, containers, outage bool }

func removeMember(t *testing.T, how removal) {
	const owner, host, member = "e2e-a", "e2e-t", "e2e-d"
	machines := []string{owner, host, member}
	if how.containers {
		machines = machines[:1]
	}
	e := startE2E(t, machines)
	if how.containers {
		for _, name := range []string{host, member} {
			e.machines = append(e.machines, name)
			e.step("container "+name, func() error { return e.startForeground(name) })
		}
	}
	t.Cleanup(func() {
		if t.Failed() {
			e.diagnose()
		}
	})
	var machine struct{ id, address string }
	find := func(workspace string) error {
		var list struct {
			Machines []struct {
				ID, Alias  string
				AssignedIP string `json:"assigned_ip"`
			}
		}
		if err := e.pbJSON(&list, owner, "--workspace", workspace, "machine", "list"); err != nil {
			return err
		}
		for _, m := range list.Machines {
			if m.Alias == host && m.AssignedIP != "" {
				machine.id, machine.address = m.ID, m.AssignedIP
				return nil
			}
		}
		return fmt.Errorf("%s is not in %s: %+v", host, workspace, list)
	}
	e.step("the computer is the team's", func() error {
		if err := waitFor(time.Minute, func() error { return find("personal") }); err != nil {
			return err
		}
		if how.shared {
			if err := e.teamWrite(owner, "team", "machine", "share", e2eTeam, machine.id); err != nil {
				return err
			}
			return waitFor(time.Minute, func() error { return find(e2eTeam) })
		}
		if err := e.teamWrite(owner, "team", "machine", "transfer-to-team", e2eTeam, machine.id, "--yes"); err != nil {
			return err
		}
		return waitFor(time.Minute, func() error { return find(e2eTeam) })
	})
	policy := func(save int) error {
		source := fmt.Sprintf(`{"allow_private_access": true, "tags": {"tag:save-%d": []}, "rules": [{"src": ["user:e2e@example.test", "user:e2e2@example.test"], "dst": ["machine:%s"],
			"allow": ["terminal", "exec", "managed_ssh", "files", "private_access"]}]}`, save, host)
		_, err := e.pbStdin(owner, source, "/usr/local/bin/pb", "--workspace", e2eTeam, "policy", "set", "-", "--yes")
		return err
	}
	e.step("the owner and the member may use it", func() error { return policy(0) })
	e.step("the member works in the team", func() error { _, err := e.pb(member, "switch", e2eTeam); return err })
	// Answers every request with a line in /tmp/arrived-web.
	e.step("a web server on the computer", func() error {
		if _, err := e.shell(host, `cat >/tmp/web.py <<'PY'
import http.server, time
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        open("/tmp/arrived-web", "a").write("%d\n" % time.time_ns())
        self.send_response(200); self.end_headers(); self.wfile.write(b"ok")
    def log_message(self, *a): pass
http.server.ThreadingHTTPServer(("0.0.0.0", 8080), H).serve_forever()
PY
command -v python3`); err != nil {
			return err
		}
		_, err := e.run(time.Minute, "docker", "exec", "-d", "-u", "pbt", e.ctr(host), "python3", "/tmp/web.py")
		return err
	})

	// Each types a line every 0.2 s, and the team's computer writes down when it got it.
	const lines = `while :; do echo tick || exit; sleep 0.2; done`
	var names []string
	workspace := e2eTeam // whose computer it is
	if how.shared {
		workspace = "personal"
	}
	open, closed := 0, make(chan struct{}, 10)
	start := func(round string) {
		var joined string
		e.step("the owner shares a terminal of theirs", func() error {
			created, err := e.apiOf(e.ownerAuth)(http.MethodPost, "/v1/machines/"+machine.id+"/terminal-sessions?workspace="+workspace, map[string]any{"name": "shared" + round})
			if err != nil {
				return err
			}
			joined, _ = created["id"].(string)
			return waitFor(time.Minute, func() error {
				out, err := e.pb(owner, "--workspace", workspace, "session", "share", joined, "--team", e2eTeam, "--all", "--role", "interactive")
				if err != nil {
					err = fmt.Errorf("%w: %s", err, lastBytes(out, 300))
				}
				return err
			})
		})
		// What a person types: a command that writes down when it ran.
		typed := func(name, command string) string {
			return `(sleep 8; while :; do printf 'date +%%s%%N >>/tmp/arrived-` + name + round + `\n' || exit; sleep 0.2; done) | script -qec '` + command + `' /dev/null`
		}
		receive := func(name string) string {
			return `while read -r l; do date +%s%N >>/tmp/arrived-` + name + round + `; done`
		}
		for name, command := range map[string]string{
			"terminal": typed("terminal", "pb connect "+host),
			"joined":   typed("joined", "pb session join "+joined),
			"exec":     `(` + lines + `) | pb exec ` + host + ` -- sh -c '` + receive("exec") + `'`,
			"ssh":      `(` + lines + `) | pb ssh ` + host + ` -- -o BatchMode=yes "` + receive("ssh") + `"`,
		} {
			if how.containers && name == "ssh" {
				continue
			}
			names = append(names, name+round)
			open++
			go func() {
				defer func() { closed <- struct{}{} }()
				started := time.Now()
				out, err := e.run(12*time.Minute, "docker", "exec", "-u", "pbt", "-e", "HOME=/home/pbt", "-e", "XDG_RUNTIME_DIR=/run/user/1000", "-e", "TERM=xterm",
					"-w", "/home/pbt", e.ctr(member), "bash", "-c", command+" 2>&1 | tail -c 400")
				t.Logf("%s%s closed after %s: %v %q", name, round, time.Since(started).Round(time.Millisecond), err, lastBytes(out, 300))
			}()
		}
	}
	arrived := func(name string) (time.Time, error) {
		out, err := e.shell(host, "tail -n 1 /tmp/arrived-"+name)
		if err != nil {
			return time.Time{}, err
		}
		ns, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
		return time.Unix(0, ns), err
	}
	arriving := func(names []string) {
		for _, name := range names {
			e.step("the member holds "+name+" open", func() error {
				return waitFor(90*time.Second, func() error {
					last, err := arrived(name)
					if err == nil && time.Since(last) > 3*time.Second {
						err = fmt.Errorf("the last line came at %s", last)
					}
					return err
				})
			})
		}
	}
	if how.relayed {
		e.step("only the relay is left", e.blockDirect)
	}
	start("-old")
	go func() {
		_, _ = e.run(12*time.Minute, "docker", "exec", "-u", "pbt", e.ctr(member), "bash", "-c", "while :; do curl -s -m 2 http://"+machine.address+":8080/ >/dev/null; sleep 0.2; done")
	}()
	arriving(names)
	time.Sleep(admission.DefaultLifetime + 20*time.Second)
	start("-new")
	if !how.containers {
		names = append(names, "web")
	}
	arriving(names)
	if how.relayed { // the member has a page of the computer open all the time: each save ends its session
		e.step("the policy is saved every two seconds while they work", func() error {
			from := time.Now()
			for i := range 8 {
				if err := policy(100 + i); err != nil {
					return err
				}
				time.Sleep(2 * time.Second)
			}
			time.Sleep(4 * time.Second) // a relay asks the server every three seconds whom to drop
			for _, name := range names {
				out, err := e.docker(host, "python3", "-c", longestGap, "/tmp/arrived-"+name, strconv.FormatInt(from.UnixNano(), 10))
				if err != nil {
					return err
				}
				gap, err := time.ParseDuration(strings.TrimSpace(out) + "ns")
				if err != nil {
					return err
				}
				t.Logf("%s: the longest gap while the policy was saved is %s", name, gap.Round(time.Millisecond))
				if gap > savedPolicyGap {
					t.Errorf("%s stood still for %s while the policy was saved, which changed nothing for the member", name, gap.Round(time.Millisecond))
				}
			}
			return nil
		})
	}
	e.step("the policy is saved ten times", func() error {
		for i := range 10 {
			if err := policy(i + 1); err != nil {
				return err
			}
		}
		return nil
	})
	if how.outage { // a relay refuses a grant from before a change it knows of: the computer needs the one of the last save
		saved := time.Now()
		e.step("the computer has the grant of the last save", func() error { return e.holdsCurrentGrant(host, machine.id) })
		t.Logf("the grant of the last save came %s after it", time.Since(saved).Round(time.Millisecond))
	}
	arriving(names)

	server := func(machine, action string) error {
		for _, rule := range [][]string{{"INPUT", "-s", e.gateway, "--sport"}, {"OUTPUT", "-d", e.gateway, "--dport"}} {
			if _, err := e.docker(machine, "iptables", action, rule[0], "-p", "tcp", rule[1], rule[2], rule[3], e.port, "-j", "DROP"); err != nil {
				return err
			}
		}
		return nil
	}
	// The member's pb hears of it too and would hang up by itself. The computer has to end everything without its help.
	e.step("the member's computer hears nothing from the server", func() error { return server(member, "-I") })
	if how.outage {
		e.step("the computer is without the server for a while", func() error {
			if err := server(host, "-I"); err != nil {
				return err
			}
			time.Sleep(45 * time.Second)
			return nil
		})
		arriving(names) // what ended by itself in the outage would prove nothing about the removal
		e.step("the computer has the server again", func() error { return server(host, "-D") })
	}
	var removed time.Time
	e.step("the member is removed", func() error {
		err := e.teamWrite(owner, "team", "remove", e2eTeam, e.who.Member.ID)
		removed = time.Now()
		return err
	})
	// Whatever is still open a minute later is late anyhow.
	late, stop := context.WithTimeout(t.Context(), time.Minute)
	defer stop()
	for range open {
		select {
		case <-closed:
		case <-late.Done():
		}
	}
	time.Sleep(3 * time.Second) // what was on its way, and the web requests
	for _, name := range names {
		last, err := arrived(name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		after := last.Sub(removed)
		t.Logf("%s: the last line arrived %s after the removal", name, after.Round(time.Millisecond))
		if after > removedMemberBound {
			t.Errorf("%s still reached the computer %s after the member was removed", name, after.Round(time.Millisecond))
		}
	}
}

// heldGrant prints the generation of the relay grants the computer holds for endpoint sys.argv[1], and the newest version of a
// right to it in them: what pb keeps for a restart without the server (cli/internal/config/peer_network.go).
const heldGrant = `import base64, json, pathlib, sys
held = (0, 0)
for path in pathlib.Path("/home/pbt").rglob("peer-network-relays-v1-*.json"):
    for token in json.loads(path.read_text())["relay_grants"]:
        part = token.split(".")[1]
        grant = json.loads(base64.urlsafe_b64decode(part + "=" * (-len(part) % 4)))
        if grant["endpoint_id"] == sys.argv[1]:
            rights = [m["resource_generation"] for m in grant.get("memberships") or [] if m["resource_kind"] == "machine_access"]
            held = max(held, (grant["generation"], max(rights, default=0)))
print(*held)`

// holdsCurrentGrant waits until the computer holds a relay grant made under the team's saved policy that no relay refuses.
func (e *e2eCore) holdsCurrentGrant(machine, id string) error {
	database, err := db.Open(config.Database{Driver: "postgres", DSN: os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")})
	if err != nil {
		return err
	}
	defer database.Close()
	current := func() error {
		out, err := e.docker(machine, "python3", "-c", heldGrant, id)
		if err != nil {
			return err
		}
		var generation, version, accepted, saved int64
		if _, err := fmt.Sscan(out, &generation, &version); err != nil {
			return fmt.Errorf("the grant on %s: %q: %w", machine, out, err)
		}
		if err := database.SQL().QueryRowContext(e.t.Context(), `SELECT n.relay_revocation_generation,p.version FROM paperboat.peer_network_identities n, paperboat.workspace_policies p
 WHERE n.endpoint_id=$1 AND p.team_id=$2`, id, e2eTeam).Scan(&accepted, &saved); err != nil {
			return err
		}
		if generation < accepted || version < saved {
			return fmt.Errorf("%s holds generation %d under policy version %d; relays accept from %d, saved is version %d", machine, generation, version, accepted, saved)
		}
		return nil
	}
	// Not waitFor: its growing pauses would be most of the time the caller logs.
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if err := current(); err == nil || time.Now().After(deadline) {
			return err
		}
	}
}

// startForeground starts a container whose main command is the daemon, as docs/site/machines.mdx has it, and waits until pb
// in it is signed in.
func (e *e2eCore) startForeground(name string) error {
	if err := e.startMachine(name); err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(e.work, "tokens.json"))
	if err != nil {
		return err
	}
	var tokens map[string]string
	if err := json.Unmarshal(raw, &tokens); err != nil {
		return err
	}
	if _, err := e.docker(name, "bash", "-c", `mv /home/pbt/pb /opt/pb && printf '#!/bin/sh\nexport PAPERBOAT_USER_MODE=1\nexec /opt/pb "$@"\n' >/usr/local/bin/pb && chmod 755 /usr/local/bin/pb`); err != nil {
		return err
	}
	if _, err := e.run(time.Minute, "docker", "exec", "-d", "-u", "pbt", "-e", "HOME=/home/pbt", "-w", "/home/pbt", "-e", "PAPERBOAT_USER_MODE=1", "-e", "PAPERBOAT_SSHD=off",
		"-e", "PAPERBOAT_CONTROL_URL="+e.serverURL(), "-e", "PAPERBOAT_ENROLLMENT_CREDENTIAL="+tokens[name], e.ctr(name),
		"bash", "-c", "exec /opt/pb daemon --foreground >/home/pbt/foreground.log 2>&1"); err != nil {
		return err
	}
	return waitFor(2*time.Minute, func() error {
		_, err := e.pb(name, "machine", "list", "--json")
		if err != nil {
			log, _ := e.shell(name, "tail -n 15 /home/pbt/foreground.log")
			err = fmt.Errorf("%w: %s", err, log)
		}
		return err
	})
}
