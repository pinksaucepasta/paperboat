package policy

import (
	"slices"
	"testing"
)

// Who watches and who types in the terminals people share: without a rule their opener says; terminal_control gives or
// takes typing, a deny of terminal_watch takes both.
func TestSharedTerminalActions(t *testing.T) {
	src := `{"groups": {"group:devs": ["user:bo@example.test"]}, "tags": {"tag:testing": ["machine:runner"]}, "rules": [
		{"src": ["group:devs"], "dst": ["tag:testing"], "allow": ["terminal_control"]},
		{"src": ["user:cy@example.test"], "dst": ["machine:runner"], "deny": ["terminal_control"]},
		{"src": ["*"], "dst": ["machine:db1"], "allow": ["terminal_control", "*"]},
		{"src": ["user:cy@example.test"], "dst": ["machine:db1"], "deny": ["terminal_watch"]}],
	 "tests": [{"src": "user:bo@example.test", "dst": "machine:runner", "allow": ["terminal_control", "terminal_watch"]},
	           {"src": "user:cy@example.test", "dst": "machine:db1", "deny": ["terminal_control", "terminal_watch"]}]}`
	c := mustCompile(t, src, team())
	for _, x := range []struct {
		account, machine, action string
		want                     bool
		reason                   string
	}{
		{"bo", "m-runner", ActionTerminalControl, true, "rule"},
		{"bo", "m-runner", ActionTerminalWatch, true, "opener"},
		{"ana", "m-runner", ActionTerminalControl, false, "opener"},
		{"cy", "m-runner", ActionTerminalControl, false, "denied_by_rule"},
		{"cy", "m-runner", ActionTerminalWatch, true, "opener"},
		{"bo", "m-db1", ActionTerminalControl, true, "rule"},
		{"cy", "m-db1", ActionTerminalControl, false, "denied_by_rule"},
		{"cy", "m-db1", ActionTerminalWatch, false, "denied_by_rule"},
	} {
		if d := c.Decide(x.account, machine(x.machine), x.action, 0); d.Allowed != x.want || d.Reason != x.reason {
			t.Errorf("%s %s on %s: %+v, want %v %s", x.account, x.action, x.machine, d, x.want, x.reason)
		}
	}
	// The stored rows, which the server enforces, say the same: a deny of watching holds both.
	var denied []string
	for _, r := range c.Store().Rows {
		if r.Rule == 3 {
			denied = append(denied, r.Action)
		}
	}
	if !slices.Equal(denied, []string{ActionTerminalWatch, ActionTerminalControl}) {
		t.Errorf("rows of the watch deny: %v", denied)
	}
	inv := team()
	inv.Machines[2].Off = []string{ActionTerminalControl}
	c = mustCompile(t, `{"rules": [{"src": ["*"], "dst": ["machine:*"], "allow": ["terminal_control"]}]}`, inv)
	if c.Decide("bo", machine("m-web1"), ActionTerminalControl, 0).Allowed {
		t.Error("the home policy's deny for everyone holds in the team")
	}
}

func TestSharedTerminalActionsAreNotInTheStar(t *testing.T) {
	c := mustCompile(t, `{"rules": [{"src": ["*"], "dst": ["machine:runner"], "allow": ["*"]}, {"src": ["*"], "dst": ["machine:db1"], "deny": ["*"]}]}`, team())
	if d := c.Decide("bo", machine("m-runner"), ActionTerminalControl, 0); d.Allowed {
		t.Errorf(`allow "*" gives typing: %+v`, d)
	}
	if d := c.Decide("bo", machine("m-db1"), ActionTerminalWatch, 0); !d.Allowed {
		t.Errorf(`deny "*" takes watching: %+v`, d)
	}
}

func TestSharedTerminalActionErrors(t *testing.T) {
	for _, x := range []struct {
		src  string
		inv  Inventory
		want []string
	}{
		{`{"rules": [{"src": ["*"], "dst": ["machine:*"], "allow": ["terminal_watch"]}]}`, team(), []string{"/rules/0/allow/0 deny_only"}},
		{`{"rules": [{"src": ["*"], "dst": ["machine:*"], "allow": ["terminal_control"]}]}`, personal(), []string{"/rules/0/allow/0 team_only"}},
		{`{"rules": [{"src": ["*"], "dst": ["machine:*"], "deny": ["terminal_watch", "terminal_control"]}]}`, personal(), nil},
		{`{"rules": [{"src": ["*"], "dst": ["service:*"], "deny": ["terminal_control"]}]}`, team(), []string{"/rules/0/deny/0 action_not_for_target"}},
	} {
		if _, _, errs := Validate([]byte(x.src), x.inv, Limits{}); !slices.Equal(codes(errs), x.want) {
			t.Errorf("%s: %v, want %v", x.src, codes(errs), x.want)
		}
	}
	// A token or recipe joins shared terminals with terminal; a scope that names these would give nothing.
	c := mustCompile(t, `{}`, team())
	for _, action := range []string{ActionTerminalWatch, ActionTerminalControl} {
		scope := []ScopeEntry{{Dst: []string{"machine:runner"}, Allow: []string{action}}}
		if len(c.ValidateTokenScope(scope)) == 0 || len(c.ValidateScope(scope)) == 0 {
			t.Errorf("a scope with %s is accepted", action)
		}
	}
}
