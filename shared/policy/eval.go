package policy

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Decision answers one access question.
type Decision struct {
	Allowed bool `json:"allowed"`
	// Reason is owner, manager (publish_service), opener (who shares the terminal decides), admin and not_team_owned (machine_manage), rule, denied_by_rule, no_rule, port_not_allowed, private_access_off,
	// outside_token_scope, outside_recipe_reach or unknown_subject.
	Reason string `json:"reason"`
	// Rules are the JSON Pointers of the rules that decided ("/rules/2"): the deny rules for
	// denied_by_rule, otherwise the allow rules that match.
	Rules []string `json:"rules,omitempty"`
}

var allPorts = []PortRange{{From: 1, To: 65535}}

// Enforced is the access to show: Grants without private_access when the team switch is off.
func (c Compiled) Enforced() []Grant {
	out := make([]Grant, 0, len(c.Grants))
	for _, g := range c.Grants {
		if c.AllowPrivateAccess || g.Action != ActionPrivateAccess {
			out = append(out, g)
		}
	}
	return out
}

// owns is the owner default, which only a full-port deny on a machine service takes away: a personal machine's owner may
// do everything on it in the personal workspace and use it as an exit node in any workspace, the owner of a
// tunnel, or of the personal machine it runs on, may always inspect and replay it, the publisher of a service that is
// not a port of the machine may reach it, and the team owner keeps the team ENV.
func (c Compiled) owns(account string, t Target, action string) bool {
	if slices.Contains(RecordingActions, action) {
		return false
	}
	inspector := action == ActionInspect || action == ActionReplay
	switch t.Kind {
	case "machine":
		m, ok := c.x.byMachineID[t.ID]
		return ok && m.PersonalOwner == account && (!c.x.inv.Team || inspector || action == ActionExitNode)
	case "service":
		// A port service is a name only: reaching the port stays the machine's private_access.
		s, ok := c.x.serviceIDs[t.ID]
		return ok && s.Kind != "port" && s.Publisher == account && action == ActionPrivateAccess
	case "env":
		// The team owner always keeps the team ENV, as today (a vault needs a key holder).
		m, ok := c.x.byAccount[account]
		return ok && m.Role == "owner" && (action == ActionENVRead || action == ActionENVWrite)
	case "tunnel":
		r, ok := c.x.resourceIDs[t.ID]
		if !ok || !inspector {
			return false
		}
		m := c.x.byMachineID[r.MachineID]
		return r.Owner == account || (m.PersonalOwner != "" && m.PersonalOwner == account)
	}
	return false
}

// matching returns the grants in gs that answer (account, t, action): the target's own, and
// for a tunnel also the grant on the machine it runs on.
func (c Compiled) matching(gs []Grant, account string, t Target, action string) []Grant {
	out := covering(gs, account, t, action)
	if t.Kind == "tunnel" {
		if r, ok := c.x.resourceIDs[t.ID]; ok {
			out = append(out, covering(gs, account, Target{Kind: "machine", ID: r.MachineID}, action)...)
		}
	}
	return out
}

// DefaultPrivateAccess is what the rules say to account about DefaultPrivatePorts on a machine, which are what allowing
// private_access there without ports opens: given when every one of them is allowed and none denied, denied when a deny
// takes them all, so that allowing would open nothing.
func (c Compiled) DefaultPrivateAccess(account, machine string) (given, denied bool) {
	t := Target{Kind: "machine", ID: machine}
	allows, denies := ports(c.matching(c.Allows, account, t, ActionPrivateAccess)), ports(c.matching(c.Denies, account, t, ActionPrivateAccess))
	covered := func(by []PortRange) bool { return len(subtractPorts(DefaultPrivatePorts, by)) == 0 }
	return covered(subtractPorts(allows, denies)), covered(denies)
}

// parts are t itself and the addresses inside it that gs name: who reaches some addresses of a network reaches a part of it.
func parts(gs []Grant, account string, t Target, action string) []Target {
	out := []Target{t}
	for _, g := range findGrants(gs, account, t, action) {
		if r := g.Target.Range; r != "" && r != t.Range && (t.Range == "" || rangeHolds(t.Range, r)) {
			out = append(out, g.Target)
		}
	}
	return out
}

// sameTargetDenies are the denies that close a target under its other names: a deny on a service naming a port closes the
// port of the machine, one on the machine closes the services that name it, and one on a host or subnet, or on addresses of
// a subnet, closes every service for the same target or a host in the range.
func (c Compiled) sameTargetDenies(account string, t Target, port int) (out []Grant) {
	machine := t.ID
	if t.Kind == "service" {
		s, ok := c.x.serviceIDs[t.ID]
		if ok && s.Kind != "port" {
			for _, o := range c.x.byMachineSvc[s.MachineID] {
				for _, g := range findGrants(c.Denies, account, Target{Kind: "service", ID: o.ID}, ActionPrivateAccess) {
					if (o.ID != s.ID || g.Target.Range != "") && o.within(g.Target.Range).closes(s.within(t.Range)) {
						if o.Kind == "host_port" {
							if !portsContain(g.Ports, o.Port) {
								continue
							}
							g.Ports = []PortRange{{From: o.Port, To: o.Port}}
						}
						out = append(out, g)
					}
				}
			}
			return out
		}
		if !ok || (port != 0 && port != s.Port) {
			return nil
		}
		machine, port = s.MachineID, s.Port
	} else if t.Kind != "machine" || port == 0 {
		return nil
	}
	holding := func(t Target) {
		for _, g := range c.matching(c.Denies, account, t, ActionPrivateAccess) {
			if portsContain(g.Ports, port) {
				g.Ports = allPorts // for the service it is the whole of it
				out = append(out, g)
			}
		}
	}
	if t.Kind == "service" {
		holding(Target{Kind: "machine", ID: machine})
	}
	for _, s := range c.x.byMachineSvc[machine] {
		if s.Kind == "port" && s.Port == port && s.ID != t.ID {
			holding(Target{Kind: "service", ID: s.ID})
		}
	}
	return out
}

func ports(gs []Grant) []PortRange {
	var out []PortRange
	for _, g := range gs {
		out = append(out, g.Ports...)
	}
	return mergePorts(out)
}

func portsContain(ps []PortRange, port int) bool {
	for _, p := range ps {
		if p.contains(port) {
			return true
		}
	}
	return false
}

// Decide answers whether a member may perform action on t: an explicit deny on a machine
// service, then the owner default, then any other deny, then an allow, else denied. A deny beats
// the owner of a personal machine too: the policy is the one way to turn a service off on a
// machine (the owner can still edit the policy, so nobody locks themselves out). port is used for
// private_access; 0 asks whether any port is allowed. Guardrails outside the policy (suspension,
// membership state, entitlement) are the server's.
// A service a shared machine's own personal policy turns off (Machine.Off) is off in a team too.
// A network, or a range of one, is allowed when any address in it is, as port 0 is with any port.
func (c Compiled) Decide(account string, t Target, action string, port int) Decision {
	return c.decideIn(nil, "", account, t, action, port)
}

// decideIn is Decide within a token's scope or a recipe's reach, whose refusals say outside; "" is no scope.
func (c Compiled) decideIn(scope []Grant, outside, account string, t Target, action string, port int) Decision {
	var first Decision
	scoped := action
	if action == ActionPublicTunnel {
		scoped = ActionTunnelManage // a scope cannot name the deny-only action
	}
	for i, part := range append(parts(c.Allows, account, t, action), parts(scope, "", t, action)[1:]...) {
		d := c.decide(account, part, action, port)
		if d.Allowed && outside != "" {
			in := c.matching(scope, "", part, scoped)
			if len(in) == 0 || (action == ActionPrivateAccess && port != 0 && !portsContain(ports(in), port)) {
				d = Decision{Reason: outside}
			}
		}
		if d.Allowed {
			return d
		}
		if i == 0 {
			first = d
		}
	}
	return first
}

// decide is Decide for the whole of t.
func (c Compiled) decide(account string, t Target, action string, port int) Decision {
	if _, ok := c.x.byAccount[account]; !ok {
		return Decision{Reason: "unknown_subject"}
	}
	if m, ok := c.x.byMachineID[t.ID]; ok && t.Kind == "machine" && m.off(account, action) {
		return Decision{Reason: "denied_by_rule"}
	}
	if s := c.x.serviceIDs[t.ID]; t.Kind == "service" && s.Kind == "host_port" && action == ActionPrivateAccess {
		if port != 0 && port != s.Port {
			return Decision{Reason: "port_not_allowed"}
		}
		port = s.Port
	}
	allows, denies := c.matching(c.Allows, account, t, action), c.matching(c.Denies, account, t, action)
	if action == ActionPrivateAccess {
		denies = append(denies, c.sameTargetDenies(account, t, port)...)
	}
	if action == ActionPublishService && t.Kind == "machine" {
		// Machine managers may publish (the server checks who manages); a deny in the machine's home policy takes it.
		// A team policy is not the home policy of a shared personal machine: Off carries that one's deny for everyone.
		if len(denies) > 0 && !(c.x.inv.Team && c.x.byMachineID[t.ID].PersonalOwner != "") {
			return Decision{Reason: "denied_by_rule", Rules: rulePaths(denies)}
		}
		return Decision{Allowed: true, Reason: "manager"}
	}
	if action == ActionPublicTunnel && t.Kind == "machine" {
		if len(denies) > 0 {
			return Decision{Reason: "denied_by_rule", Rules: rulePaths(denies)}
		}
		// On a personal machine shared with the team only its owner opens tunnels to everyone.
		if owner := c.x.byMachineID[t.ID].PersonalOwner; owner != "" && owner != account {
			return Decision{Reason: "no_rule"}
		}
		return c.decide(account, t, ActionTunnelManage, port)
	}
	if action == ActionMachineManage && t.Kind == "machine" {
		switch role := c.x.byAccount[account].Role; {
		case c.x.byMachineID[t.ID].PersonalOwner != "":
			return Decision{Reason: "not_team_owned"}
		case role == "owner" || role == "admin": // they manage the team's machines; a deny does not lock them out
			return Decision{Allowed: true, Reason: "admin"}
		}
	}
	denied := len(denies) > 0 && (action != ActionPrivateAccess || (port != 0 && portsContain(ports(denies), port)))
	// The owner loses a service on their machine to a deny, as the server decides it: private_access on one port to a
	// deny covering that port (machine_policy_denies_port), any port (port 0) only to one covering every port. The
	// publisher of a service loses it the same way.
	ownerDenied := len(denies) > 0 && (t.Kind == "machine" || t.Kind == "service") && action != ActionInspect && action != ActionReplay &&
		(action != ActionPrivateAccess || (port != 0 && portsContain(ports(denies), port)) || len(subtractPorts(allPorts, ports(denies))) == 0)
	if c.owns(account, t, action) {
		if !ownerDenied {
			return Decision{Allowed: true, Reason: "owner"}
		}
		return Decision{Reason: "denied_by_rule", Rules: rulePaths(denies)}
	}
	if denied {
		return Decision{Reason: "denied_by_rule", Rules: rulePaths(denies)}
	}
	if len(allows) == 0 && t.Kind == "machine" && slices.Contains(SharedTerminalActions, action) {
		return Decision{Allowed: action == ActionTerminalWatch, Reason: "opener"}
	}
	if len(allows) == 0 {
		return Decision{Reason: "no_rule"}
	}
	paths := rulePaths(allows)
	if action == ActionPrivateAccess {
		open := subtractPorts(ports(allows), ports(denies))
		switch {
		case !c.AllowPrivateAccess:
			return Decision{Reason: "private_access_off", Rules: paths}
		case len(open) == 0:
			return Decision{Reason: "denied_by_rule", Rules: rulePaths(denies)}
		case port != 0 && !portsContain(open, port):
			return Decision{Reason: "port_not_allowed", Rules: paths}
		}
	}
	return Decision{Allowed: true, Reason: "rule", Rules: paths}
}

// DecideToken answers for a request made with an API token: the token acts as its creator,
// and a scoped token (one in Inventory.Tokens) also needs its scope to cover the request.
func (c Compiled) DecideToken(token, creator string, t Target, action string, port int) Decision {
	scope, scoped := c.Scopes[token]
	if !scoped {
		return c.Decide(creator, t, action, port)
	}
	return c.decideIn(scope, "outside_token_scope", creator, t, action, port)
}

// DecideRecipe answers for a request of a recipe machine: it acts as the recipe's creator, and
// the recipe's reach (Inventory.Recipes) must also cover the request.
func (c Compiled) DecideRecipe(recipe, creator string, t Target, action string, port int) Decision {
	return c.decideIn(c.Reach[recipe], "outside_recipe_reach", creator, t, action, port)
}

func rulePaths(gs []Grant) []string {
	var idx []int
	for _, g := range gs {
		idx = append(idx, g.Rules...)
	}
	slices.Sort(idx)
	idx = slices.Compact(idx)
	out := make([]string, len(idx))
	for i, r := range idx {
		out[i] = pointer("/rules", r)
	}
	return out
}

// RunTests runs the file's tests against c. Each failure names the test entry.
func RunTests(d Document, c Compiled) Errors {
	e := &collector{}
	for i, t := range d.Tests {
		p := pointer("/tests", i)
		s, ok := c.x.user(t.Src)
		if !ok {
			e.add(pointer(p, "src"), "unknown_subject", "%q is not a member of this workspace (a test names one user:<email>)", t.Src)
		}
		tg, tok := c.x.target(t.Dst)
		if !tok {
			e.add(pointer(p, "dst"), "unknown_target", "%q is not a machine, tunnel, service or env:team of this workspace", t.Dst)
		}
		if !ok || !tok {
			continue
		}
		for _, f := range []struct {
			field string
			list  []string
			want  bool
		}{{"allow", t.Allow, true}, {"deny", t.Deny, false}} {
			for j, a := range f.list {
				action, port, valid := testAction(a)
				if !valid {
					e.add(pointer(p, f.field, j), "unknown_action", "unknown action %q (use private_access:<port> for one port)", a)
					continue
				}
				got := c.Decide(s, tg, action, port)
				if got.Allowed != f.want {
					e.add(pointer(p, f.field, j), "test_failed", "expected %s to be %s %s on %s, but the policy says %s",
						t.Src, map[bool]string{true: "allowed", false: "denied"}[f.want], a, t.Dst, describe(got))
				}
			}
		}
	}
	return e.errs.sorted()
}

func testAction(a string) (string, int, bool) {
	name, port, hasPort := strings.Cut(a, ":")
	known := knownAction(name)
	if !hasPort {
		return name, 0, known
	}
	n, err := strconv.Atoi(port)
	return name, n, known && name == ActionPrivateAccess && err == nil && n >= 1 && n <= 65535
}

func describe(d Decision) string {
	switch d.Reason {
	case "owner":
		return "allowed (owner)"
	case "manager":
		return "allowed (machine managers may publish)"
	case "admin":
		return "allowed (owners and admins manage the team's machines)"
	case "not_team_owned":
		return "denied (the machine is a member's own)"
	case "opener":
		return map[bool]string{true: "allowed", false: "denied"}[d.Allowed] + " (no rule; who shares the terminal decides)"
	case "rule":
		return "allowed by " + strings.Join(d.Rules, ", ")
	case "no_rule":
		return "denied (no rule matches)"
	case "port_not_allowed":
		return "denied (that port is not in " + strings.Join(d.Rules, ", ") + ")"
	case "denied_by_rule":
		return "denied by " + strings.Join(d.Rules, ", ")
	case "private_access_off":
		return "denied (allow_private_access is false)"
	}
	return fmt.Sprintf("denied (%s)", d.Reason)
}
