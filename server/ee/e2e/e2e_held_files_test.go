package e2e

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// holdFilesForOfflineMachines sends to computers that are off. No storage is connected, so the files wait, sealed, on a
// machine that is on, and arrive by themselves once the computer is back: a file and a folder to one's own machine with
// the holder's service restarted in between, a teammate's after an approval, and nothing at all once the right is gone.
func (e *e2eCore) holdFilesForOfflineMachines() {
	a, b, team, member := e.machines[0], e.machines[1], e.machines[2], e.machines[3]
	daemon := func(machine, action string) error {
		_, err := e.pbBound(2*time.Minute, machine, "daemon", action, "--json")
		return err
	}
	// send is one pb send that has to wait; it returns the request.
	send := func(from, workspace string, args ...string) (id, status string, err error) {
		err = waitFor(90*time.Second, func() error { // until the server knows that the machine is off
			out, err := e.pbBound(80*time.Second, from, append([]string{"--workspace", workspace, "send", "--json", "--no-wait"}, args...)...)
			if err != nil {
				return err
			}
			var sent struct {
				Data struct {
					RequestID string `json:"request_id"`
					Status    string `json:"status"`
					Held      string `json:"held_machine_id"`
				} `json:"data"`
			}
			if err := json.Unmarshal([]byte(lastLines(strings.TrimSpace(out), 1)), &sent); err != nil {
				return fmt.Errorf("%w: %s", err, lastBytes(out, 300))
			}
			if sent.Data.Held == "" {
				return backoffStop{fmt.Errorf("the send does not wait on a machine: %s", lastBytes(out, 400))}
			}
			id, status = sent.Data.RequestID, sent.Data.Status
			return nil
		})
		return id, status, err
	}
	inbox := func(machine string) (string, error) {
		out, err := e.docker(machine, "bash", "-c", `cd /home/pbt/Downloads/Paperboat 2>/dev/null && find . -type f | sort | while read -r f; do printf '%s=%s\n' "$f" "$(cat "$f")"; done`)
		return strings.TrimSpace(out), err
	}
	arrives := func(machine string, want ...string) error {
		return waitFor(3*time.Minute, func() error {
			got, err := inbox(machine)
			if err != nil {
				return err
			}
			for _, line := range want {
				if strings.Count("\n"+got+"\n", "\n"+line+"\n") != 1 {
					return fmt.Errorf("the Inbox of %s has %q, want %q once", machine, got, line)
				}
			}
			return nil
		})
	}
	// stuck adds to err what holder has and what one more hand-over of request id says.
	stuck := func(err error, holder, id, to string) error {
		if err == nil {
			return nil
		}
		list, _ := e.pb(holder, "send", "list")
		const spool = `find / -xdev -type f -name '*.content' -printf '%p %s bytes\n' 2>/dev/null`
		kept, _ := e.docker(holder, "bash", "-c", spool)
		arrived, _ := e.docker(to, "bash", "-c", spool)
		pushed := "no sealed file"
		if path, _, found := strings.Cut(strings.TrimSpace(kept), " "); found {
			out, pushErr := e.pbBound(time.Minute, holder, "__push-held-files", "--json", id, path)
			pushed = fmt.Sprintf("%v: %s", pushErr, lastBytes(out, 1500))
		}
		time.Sleep(5 * time.Second)
		got, _ := inbox(to)
		return fmt.Errorf("%w\nsends: %s\nkept on %s: %s\nkept on %s: %s\na hand-over now: %s\nthen the Inbox has: %q", err, lastBytes(list, 600), holder, kept, to, arrived, pushed, got)
	}
	var first string
	e.step(fmt.Sprintf("held files: %s to %s, which is off", a, b), func() error {
		if _, err := e.docker(a, "sudo", "-u", "pbt", "bash", "-c", "cd /home/pbt && mkdir -p kept/deep && printf one >plan.txt && printf two >kept/deep/note.txt"); err != nil {
			return err
		}
		if err := daemon(b, "stop"); err != nil {
			return err
		}
		id, status, err := send(a, "personal", "plan.txt", "kept", "--to", b)
		if err == nil && status != "approved" {
			err = fmt.Errorf("send %s is %q, want approved: it is one's own machine", id, status)
		}
		first = id
		if err != nil {
			return err
		}
		out, err := e.pb(a, "send", "list")
		if err != nil || !strings.Contains(out, id) || !strings.Contains(out, "until "+b+" is back online") {
			return fmt.Errorf("pb send list: %v: %s", err, lastBytes(out, 400))
		}
		return nil
	})
	e.step(fmt.Sprintf("held files: %s goes on holding after a restart, and %s gets them once", a, b), func() error {
		if err := daemon(a, "stop"); err != nil {
			return err
		}
		if err := daemon(a, "start"); err != nil {
			return err
		}
		if err := daemon(b, "start"); err != nil {
			return err
		}
		if err := stuck(arrives(b, "./plan.txt=one", "./kept/deep/note.txt=two"), a, first, b); err != nil {
			return err
		}
		return waitFor(time.Minute, func() error {
			out, err := e.pb(a, "send", "list")
			if err != nil || !strings.Contains(out, "No sends are waiting") {
				return fmt.Errorf("pb send list after it arrived: %v: %s", err, lastBytes(out, 400))
			}
			left, err := e.docker(a, "bash", "-c", "find / -xdev -type f -size +0 -name '*.content' 2>/dev/null | wc -l")
			if err != nil || strings.TrimSpace(left) != "0" {
				return fmt.Errorf("%s still keeps the sealed files: %q, %v", a, left, err)
			}
			return nil
		})
	})
	// The team's machine is its owner's; the member's files need an approval there.
	var asked string
	e.step(fmt.Sprintf("held files: the member sends to %s, which is off, and the owner accepts", team), func() error {
		if _, err := e.docker(member, "sudo", "-u", "pbt", "bash", "-c", "cd /home/pbt && printf three >asked.txt && printf four >refused.txt"); err != nil {
			return err
		}
		if err := daemon(team, "stop"); err != nil {
			return err
		}
		id, status, err := send(member, e2eTeam, "asked.txt", "--to", team)
		if err == nil && status != "pending" {
			err = fmt.Errorf("send %s is %q, want pending", id, status)
		}
		if err != nil {
			return err
		}
		if _, err := e.pb(a, "--workspace", e2eTeam, "inbox", "approve", id, "--json"); err != nil {
			return err
		}
		if err := daemon(team, "start"); err != nil {
			return err
		}
		return stuck(arrives(team, "./asked.txt=three"), member, id, team)
	})
	e.step("held files: a right that ends while they wait ends the send", func() error {
		if err := daemon(team, "stop"); err != nil {
			return err
		}
		var err error
		if asked, _, err = send(member, e2eTeam, "refused.txt", "--to", team); err != nil {
			return err
		}
		if _, err := e.pb(a, "--workspace", e2eTeam, "inbox", "approve", asked, "--json"); err != nil {
			return err
		}
		if err := e.memberCapabilities(a, team, "terminal,exec"); err != nil {
			return err
		}
		if err := daemon(team, "start"); err != nil {
			return err
		}
		if err := waitFor(3*time.Minute, func() error {
			out, err := e.pb(member, "send", "status", asked)
			if err != nil || !strings.Contains(out, "ended before it arrived") {
				return fmt.Errorf("pb send status: %v: %s", err, lastBytes(out, 400))
			}
			return nil
		}); err != nil {
			return err
		}
		if got, err := inbox(team); err != nil || strings.Contains(got, "refused.txt") {
			return fmt.Errorf("the Inbox of %s has %q, %v", team, got, err)
		}
		return e.memberCapabilities(a, team, "terminal,exec,files")
	})
}

// memberCapabilities sets what the member may use on the team's machine.
func (e *e2eCore) memberCapabilities(from, machine, capabilities string) error {
	out, err := e.pb(from, "--workspace", e2eTeam, "machine", "list", "--json")
	if err != nil {
		return err
	}
	var listed struct{ Machines []struct{ ID, Alias string } }
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		return fmt.Errorf("machine list: %w: %s", err, lastBytes(out, 300))
	}
	for _, m := range listed.Machines {
		if m.Alias == machine {
			return e.teamWrite(from, "team", "machine", "grant", e2eTeam, m.ID, "--member", e.who.Member.ID, "--capability", capabilities)
		}
	}
	return fmt.Errorf("%s is not in the team's machine list", machine)
}
