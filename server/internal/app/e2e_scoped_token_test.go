package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestE2EScopedToken signs a real pb in with a scoped API token, as a CI job does, and uses everything the scope gives: a
// shell, SSH, files and one port of a machine, and one published port of another machine. The rest of those machines, and
// the account's other machine, stay closed and unnamed. The peers pb may dial come from the same scope, so this is also
// the proof that a peer configuration cut to the scope still carries what the token may use.
func TestE2EScopedToken(t *testing.T) {
	const ci, inside, serving, outside = "e2e-a", "e2e-b", "e2e-c", "e2e-t"
	e := startE2E(t, []string{ci, inside, serving, outside})
	t.Cleanup(func() {
		if t.Failed() {
			e.diagnose()
		}
	})
	addresses := map[string]string{}
	var ids []string
	e.step("the machines' addresses", func() error {
		return waitFor(60*time.Second, func() error {
			var list struct {
				Machines []struct {
					ID, Alias  string
					AssignedIP string `json:"assigned_ip"`
				}
			}
			if err := e.pbJSON(&list, ci, "machine", "list"); err != nil {
				return err
			}
			for _, m := range list.Machines {
				addresses[m.Alias] = m.AssignedIP
				if m.Alias == outside {
					ids = []string{m.ID}
				}
			}
			if addresses[inside] == "" || addresses[serving] == "" || addresses[outside] == "" {
				return fmt.Errorf("addresses: %v", addresses)
			}
			return nil
		})
	})
	for _, machine := range []string{inside, serving, outside} {
		for _, port := range []string{"8080", "8081"} {
			e.step("a web server on "+machine+" port "+port, func() error { return e.serveMarker(machine, port, "web "+port+" on "+machine) })
		}
	}
	e.step("publish one port", func() error {
		return waitFor(60*time.Second, func() error {
			_, err := e.pb(ci, "service", "publish", serving, "8080", "--name", "web", "--json")
			return err
		})
	})
	curl := func(machine, port string) string {
		return "curl -fsS -m 10 http://" + addresses[machine] + ":" + port + "/"
	}
	works := func(what, want, command string) {
		t.Helper()
		started := time.Now()
		if err := waitFor(90*time.Second, func() error {
			out, err := e.shell(ci, command)
			if err == nil && !strings.Contains(out, want) {
				err = fmt.Errorf("printed %q, want %q", lastBytes(out, 300), want)
			}
			return err
		}); err != nil {
			t.Errorf("%s: %v", what, err)
			return
		}
		t.Logf("%s works (%s)", what, time.Since(started).Round(time.Millisecond))
	}
	type attempt struct{ what, want, command string }
	on := func(machine string) []attempt {
		return []attempt{
			{"exec on " + machine, "exec-42", "pb exec " + machine + " -- sh -c 'echo exec-$((6*7))'"},
			{"managed ssh to " + machine, "ssh-42", "pb ssh " + machine + " -- -o BatchMode=yes 'echo ssh-$((6*7))'"},
			{"a terminal on " + machine, "term-42", `(sleep 8; printf 'echo term-$((6*7))\n'; sleep 3; printf 'exit\n'; sleep 2) | timeout 30 script -qec 'pb connect ` + machine + `' /dev/null 2>&1`},
			{"sending a file to " + machine, "sent-42", "echo x >sent.txt && pb send sent.txt --to " + machine + " && echo sent-$((6*7))"},
		}
	}
	// With the owner's own sign-in everything works, so each refusal below is the scope's doing.
	for _, a := range append(on(outside), attempt{"a port outside", "web 8080 on " + outside, curl(outside, "8080")}, attempt{"the other port", "web 8081 on " + inside, curl(inside, "8081")},
		attempt{"the port beside the service", "web 8081 on " + serving, curl(serving, "8081")}) {
		works("signed in by the owner: "+a.what, a.want, a.command)
	}

	var token struct{ Secret string }
	e.step("create the token", func() error {
		scope, _ := json.Marshal([]map[string]any{
			{"dst": []string{"machine:" + inside}, "allow": []string{"terminal", "exec", "managed_ssh", "files"}},
			{"dst": []string{"machine:" + inside}, "allow": []string{"private_access"}, "ports": []string{"8080"}},
			{"dst": []string{"service:" + serving + "/web"}, "allow": []string{"private_access"}},
		})
		return e.pbJSON(&token, ci, "api-token", "create", "ci", "--expires", "1d", "--scope", string(scope))
	})
	e.step("sign in with the token", func() error {
		_, err := e.pbStdin(ci, token.Secret, "bash", "-c", `PAPERBOAT_API_TOKEN=$(cat) /usr/local/bin/pb login`)
		if err != nil {
			return fmt.Errorf("%s", strings.ReplaceAll(err.Error(), token.Secret, "[token]"))
		}
		return nil
	})

	for _, a := range append(on(inside), attempt{"the port in the scope", "web 8080 on " + inside, curl(inside, "8080")}, attempt{"the published port", "web 8080 on " + serving, curl(serving, "8080")}) {
		works("signed in with the token: "+a.what, a.want, a.command)
	}
	for _, a := range append(append(on(outside), on(serving)...), attempt{"a port outside", "web 8080 on " + outside, curl(outside, "8080")},
		attempt{"the other port", "web 8081 on " + inside, curl(inside, "8081")}, attempt{"the port beside the service", "web 8081 on " + serving, curl(serving, "8081")}) {
		out, err := e.shell(ci, a.command)
		if err == nil && strings.Contains(out, a.want) {
			t.Errorf("signed in with the token: %s is not refused: %s", a.what, lastBytes(out, 300))
			continue
		}
		t.Logf("signed in with the token: %s is refused: %s", a.what, lastBytes(strings.TrimSpace(fmt.Sprint(out, err)), 160))
	}
	for _, command := range []string{"pb machine list --json", "pb service ls --json", "pb status --json", "pb doctor"} {
		out, _ := e.shell(ci, command+" 2>&1")
		t.Logf("$ %s\n%s", command, lastBytes(out, 1500))
		for _, name := range append(ids, outside, e2eTeam) {
			if strings.Contains(out, name) {
				t.Errorf("signed in with the token, %s names %s", command, name)
			}
		}
	}
	// Still open after the refusals and a restart of the service, which asks for a new peer configuration.
	e.step("restart the service", func() error { _, err := e.docker(ci, "systemctl", "restart", "paperboatd"); return err })
	for _, a := range append(on(inside), attempt{"the port in the scope", "web 8080 on " + inside, curl(inside, "8080")}, attempt{"the published port", "web 8080 on " + serving, curl(serving, "8080")}) {
		works("after a restart: "+a.what, a.want, a.command)
	}
}
