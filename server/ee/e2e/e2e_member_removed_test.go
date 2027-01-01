package e2e

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/admission"
)

// removedMemberBound is how long what a removed member holds open may still reach the team's computer: a renewal of the
// signed network is spaced and spread over at most 2.5 s, and the rest is this harness and the request itself.
const removedMemberBound = 5 * time.Second

// TestE2EMemberRemoved removes a member from the team while they have everything open on the team's computer and measures
// when the last thing they did still arrived there. What they opened long ago, past the two minutes of its credential, and
// what they opened just now both end, also when the team's policy was saved many times right before.
func TestE2EMemberRemoved(t *testing.T) {
	const owner, host, member = "e2e-a", "e2e-t", "e2e-d"
	e := startE2E(t, []string{owner, host, member})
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
		if err := e.teamWrite(owner, "team", "machine", "transfer-to-team", e2eTeam, machine.id, "--yes"); err != nil {
			return err
		}
		return waitFor(time.Minute, func() error { return find(e2eTeam) })
	})
	policy := func(save int) error {
		source := fmt.Sprintf(`{"allow_private_access": true, "tags": {"tag:save-%d": []}, "rules": [{"src": ["user:e2e2@example.test"], "dst": ["machine:%s"],
			"allow": ["terminal", "exec", "managed_ssh", "files", "private_access"]}]}`, save, host)
		_, err := e.pbStdin(owner, source, "/usr/local/bin/pb", "--workspace", e2eTeam, "policy", "set", "-", "--yes")
		return err
	}
	e.step("the member may use it", func() error { return policy(0) })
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
	open := func(round string) []string {
		receive := func(name string) string {
			return `while read -r l; do date +%s%N >>/tmp/arrived-` + name + round + `; done`
		}
		for name, command := range map[string]string{
			"terminal": `(sleep 8; while :; do printf 'date +%%s%%N >>/tmp/arrived-terminal` + round + `\n' || exit; sleep 0.2; done) | script -qec 'pb connect ` + host + `' /dev/null`,
			"exec":     `(` + lines + `) | pb exec ` + host + ` -- sh -c '` + receive("exec") + `'`,
			"ssh":      `(` + lines + `) | pb ssh ` + host + ` -- -o BatchMode=yes "` + receive("ssh") + `"`,
		} {
			go func() {
				started := time.Now()
				out, err := e.run(12*time.Minute, "docker", "exec", "-u", "pbt", "-e", "HOME=/home/pbt", "-e", "XDG_RUNTIME_DIR=/run/user/1000", "-e", "TERM=xterm",
					"-w", "/home/pbt", e.ctr(member), "bash", "-c", command+" 2>&1 | tail -c 400")
				t.Logf("%s%s closed after %s: %v %q", name, round, time.Since(started).Round(time.Millisecond), err, lastBytes(out, 300))
			}()
		}
		return []string{"terminal" + round, "exec" + round, "ssh" + round}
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
	names := open("-old")
	go func() {
		_, _ = e.run(12*time.Minute, "docker", "exec", "-u", "pbt", e.ctr(member), "bash", "-c", "while :; do curl -s -m 2 http://"+machine.address+":8080/ >/dev/null; sleep 0.2; done")
	}()
	names = append(names, "web")
	arriving(names)
	time.Sleep(admission.DefaultLifetime + 20*time.Second)
	names = append(names, open("-new")...)
	arriving(names)
	e.step("the policy is saved ten times", func() error {
		for i := range 10 {
			if err := policy(i + 1); err != nil {
				return err
			}
		}
		return nil
	})
	arriving(names)

	var removed time.Time
	e.step("the member is removed", func() error {
		err := e.teamWrite(owner, "team", "remove", e2eTeam, e.who.Member.ID)
		removed = time.Now()
		return err
	})
	time.Sleep(60 * time.Second)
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
