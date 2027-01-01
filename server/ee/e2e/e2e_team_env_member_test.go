package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestE2ETeamEnvReachesAMember gives a member a team's variables the way a person does it: turn them on, set one, give the
// key (refused until a rule lets the member read), then the member's own computer has the value, a changed value and, once
// removed, nothing new. The owner's variables are unlocked on a second computer in between, as the console does.
func TestE2ETeamEnvReachesAMember(t *testing.T) {
	const owner, second, member = "e2e-a", "e2e-b", "e2e-d"
	e := startE2E(t, []string{owner, second, member})
	t.Cleanup(func() {
		if t.Failed() {
			e.diagnose()
		}
	})
	const name = "E2E_MEMBER_VALUE"
	pb := func(machine string, args ...string) error {
		out, err := e.pb(machine, args...)
		if err != nil {
			return fmt.Errorf("pb %s: %w: %s", strings.Join(args, " "), err, lastBytes(out, 400))
		}
		return nil
	}
	set := func(value string) error {
		_, err := e.pbStdin(owner, value, "/usr/local/bin/pb", "--workspace", e2eTeam, "env", "set", name, "--team", "--value-stdin", "--json")
		return err
	}
	has := func(value string) error {
		return waitFor(90*time.Second, func() error {
			return e.pbWant(value, member, "--workspace", e2eTeam, "env", "run", "--", "printenv", name)
		})
	}
	e.step("both people have a vault", func() error {
		for _, m := range []string{owner, second, member} {
			if _, err := e.pbStdin(m, "e2e "+e.id+" variables", "bash", "-c", "umask 077 && cat >/home/pbt/vault.pw"); err != nil {
				return err
			}
		}
		for _, m := range []string{owner, member} {
			if err := pb(m, "env", "init", "--password-file", "/home/pbt/vault.pw", "--recovery-file", "/home/pbt/vault.recovery", "--json"); err != nil {
				return err
			}
		}
		return pb(second, "env", "unlock", "--password-file", "/home/pbt/vault.pw", "--json")
	})
	e.step("the owner turns team variables on and sets one", func() error {
		if err := pb(owner, "env", "team", "create", e2eTeam, "--json"); err != nil {
			return err
		}
		return set("first")
	})
	grant := func() error { return pb(owner, "env", "team", "grant", e2eTeam, e.who.Member.ID) }
	e.step("a member without a rule does not get the key, and pb says why", func() error {
		if err := grant(); err == nil || !strings.Contains(err.Error(), "may not read the team's variables yet") {
			return fmt.Errorf("the refusal: %v", err)
		}
		return nil
	})
	e.step("a rule lets the member read, and the variables are unlocked elsewhere", func() error {
		if _, err := e.pbStdin(owner, `{"rules": [{"src": ["user:e2e2@example.test"], "dst": ["env:team"], "allow": ["env_read"]}]}`,
			"/usr/local/bin/pb", "--workspace", e2eTeam, "policy", "set", "-", "--yes"); err != nil {
			return err
		}
		return pb(second, "env", "unlock", "--password-file", "/home/pbt/vault.pw", "--json")
	})
	e.step("the owner gives the key, without unlocking again", grant)
	e.step("the member takes it", func() error {
		return pb(member, "env", "unlock", "--password-file", "/home/pbt/vault.pw", "--json")
	})
	e.step("the member's own computer waits for the team's approval, and pb says so", func() error {
		if err := pb(member, "--workspace", e2eTeam, "env", "run", "--", "true"); err == nil || !strings.Contains(err.Error(), "pb team machine share") {
			return fmt.Errorf("before the approval: %v", err)
		}
		var list struct{ Machines []struct{ ID, Alias string } }
		if err := e.pbJSON(&list, member, "--workspace", "personal", "machine", "list"); err != nil {
			return err
		}
		for _, m := range list.Machines {
			if m.Alias == member {
				if err := e.teamWrite(member, "team", "machine", "share", e2eTeam, m.ID); err != nil {
					return err
				}
				return e.teamWrite(owner, "team", "machine", "approve", e2eTeam, m.ID)
			}
		}
		return fmt.Errorf("%s is not listed: %+v", member, list)
	})
	e.step("the member has the value", func() error { return has("first") })
	e.step("a changed value arrives", func() error {
		if err := set("second"); err != nil {
			return err
		}
		return has("second")
	})
	e.step("a removed member gets no new value", func() error {
		if err := e.teamWrite(owner, "team", "remove", e2eTeam, e.who.Member.ID); err != nil {
			return err
		}
		if err := set("third"); err != nil {
			return err
		}
		for range 5 {
			out, err := e.pb(member, "--workspace", e2eTeam, "env", "run", "--", "printenv", name)
			if err == nil || strings.Contains(out, "third") || strings.Contains(out, "second") {
				return fmt.Errorf("after the removal pb env run ended with %v: %s", err, lastBytes(out, 300))
			}
			time.Sleep(3 * time.Second)
		}
		return nil
	})
}
