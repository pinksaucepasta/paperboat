package policy

import "slices"

// Access is one effective permission in policy-file names, for explain answers and the
// access-change review.
type Access struct {
	Subject string   `json:"subject"` // "user:ana@example.test"
	Target  string   `json:"target"`  // "machine:db1"
	Action  string   `json:"action"`
	Ports   string   `json:"ports,omitempty"` // "80,443,1024-65535", "22,5432"
	Reason  string   `json:"reason"`          // owner or rule
	Rules   []string `json:"rules,omitempty"`
	// Except are what denies close inside a published network (WhatCan): "service:web1/cam", with ports when it is only
	// some of Ports ("service:web1/cam 22").
	Except []string `json:"except,omitempty"`
}

// Change is one access gained or lost by a policy change.
type Change struct {
	Change string `json:"change"` // gained or lost
	Access
}

func (c Compiled) access(g Grant) Access {
	a := Access{Subject: c.x.userLabel(g.Account), Target: c.x.targetLabel(g.Target), Action: g.Action, Reason: "rule", Rules: rulePaths([]Grant{g})}
	if g.Action == ActionPrivateAccess {
		a.Ports = portsLabel(g.Ports)
	}
	return a
}

func portsLabel(ps []PortRange) string {
	s := ""
	for i, p := range ps {
		if i > 0 {
			s += ","
		}
		s += p.String()
	}
	return s
}

// Changes lists the enforced access that differs between before and after: grants added,
// removed, or with different ports (shown as lost then gained). The owner's default access is
// listed only where a deny takes it away or gives it back.
func Changes(before, after Compiled) []Change {
	var out []Change
	b, a := before.unowned(before.Enforced()), after.unowned(after.Enforced())
	i, j := 0, 0
	for i < len(b) || j < len(a) {
		switch {
		case j == len(a) || (i < len(b) && grantLess(b[i], a[j])):
			out = append(out, Change{Change: "lost", Access: before.access(b[i])})
			i++
		case i == len(b) || grantLess(a[j], b[i]):
			out = append(out, Change{Change: "gained", Access: after.access(a[j])})
			j++
		default:
			if !slices.Equal(b[i].Ports, a[j].Ports) {
				out = append(out, Change{Change: "lost", Access: before.access(b[i])}, Change{Change: "gained", Access: after.access(a[j])})
			}
			i, j = i+1, j+1
		}
	}
	out = append(out, addressChanges(before, after, slices.Concat(b, a))...)
	for _, m := range after.x.inv.Machines {
		t := Target{Kind: "machine", ID: m.ID}
		for _, action := range MachineCapabilities {
			if !after.owns(m.PersonalOwner, t, action) {
				continue
			}
			was, is := before.Decide(m.PersonalOwner, t, action, 0).Allowed, after.Decide(m.PersonalOwner, t, action, 0).Allowed
			access := Access{Subject: after.x.userLabel(m.PersonalOwner), Target: after.x.targetLabel(t), Action: action, Reason: "owner"}
			if was != is {
				change := map[bool]string{true: "gained", false: "lost"}[is]
				out = append(out, Change{Change: change, Access: access})
			} else if was && action == ActionPrivateAccess {
				// a deny on some ports takes those ports from the owner (machine_policy_denies_port)
				if b, a := before.ownerPorts(m.PersonalOwner, t), after.ownerPorts(m.PersonalOwner, t); b != a {
					lost, gained := access, access
					lost.Ports, gained.Ports = b, a
					out = append(out, Change{Change: "lost", Access: lost}, Change{Change: "gained", Access: gained})
				}
			}
		}
	}
	return out
}

// deniesInside are account's denies about a part of the service t: addresses of it that a rule names, or something else
// published on the same machine whose target is in it. Each is a grant on that part of t.
func (c Compiled) deniesInside(account string, t Target) (out []Grant) {
	s := c.x.serviceIDs[t.ID]
	if t.Kind != "service" || s.Kind != "subnet" {
		return nil
	}
	whole := s.within(t.Range)
	for _, o := range c.x.byMachineSvc[s.MachineID] {
		for _, g := range findGrants(c.Denies, account, Target{Kind: "service", ID: o.ID}, ActionPrivateAccess) {
			part := o.within(g.Target.Range)
			if o.ID == s.ID && g.Target.Range == "" || !whole.closes(part) {
				continue
			}
			if o.Kind == "host_port" {
				g.Ports = subtractPorts(g.Ports, subtractPorts(allPorts, []PortRange{{From: o.Port, To: o.Port}}))
			}
			g.Target.ID, g.Target.Range = s.ID, part.Target
			if len(g.Ports) > 0 {
				out = append(out, g)
			}
		}
	}
	return out
}

// exceptions names what denies close inside t, which is open on the ports open.
func (c Compiled) exceptions(account string, t Target, open []PortRange) (out []string) {
	s := c.x.serviceIDs[t.ID]
	for _, g := range c.deniesInside(account, t) {
		closed := subtractPorts(open, subtractPorts(open, g.Ports))
		if len(closed) == 0 {
			continue
		}
		label := c.x.targetLabel(g.Target)
		for _, o := range c.x.byMachineSvc[s.MachineID] {
			if o.Kind == "host" && !o.Gone && o.Target == g.Target.Range {
				label = c.x.targetLabel(Target{Kind: "service", ID: o.ID})
			}
		}
		if !slices.Equal(closed, mergePorts(open)) {
			label += " " + portsLabel(closed)
		}
		if !slices.Contains(out, label) {
			out = append(out, label)
		}
	}
	return out
}

// addressChanges are the ports gained and lost at addresses of a network that a deny closes, without those in listed.
func addressChanges(before, after Compiled, listed []Grant) (out []Change) {
	var denies []Grant
	for _, c := range []Compiled{before, after} {
		for _, s := range c.x.inv.Services {
			if s.Kind != "subnet" {
				continue
			}
			for _, m := range c.x.inv.Members {
				denies = append(denies, c.deniesInside(m.AccountID, Target{Kind: "service", ID: s.ID})...)
			}
		}
	}
	slices.SortFunc(denies, func(a, b Grant) int {
		if grantLess(a, b) {
			return -1
		}
		if grantLess(b, a) {
			return 1
		}
		return 0
	})
	same := func(a, b Grant) bool { return a.Account == b.Account && a.Target == b.Target }
	for _, g := range slices.CompactFunc(denies, same) {
		if slices.ContainsFunc(listed, func(l Grant) bool { return same(l, g) }) {
			continue
		}
		b, a := before.openPorts(g.Account, g.Target), after.openPorts(g.Account, g.Target)
		if b == a {
			continue
		}
		access := Access{Subject: after.x.userLabel(g.Account), Target: after.x.targetLabel(g.Target), Action: g.Action, Reason: "rule"}
		if after.owns(g.Account, g.Target, g.Action) {
			access.Reason = "owner"
		}
		for _, c := range []Change{{Change: "lost", Access: access}, {Change: "gained", Access: access}} {
			if c.Ports = map[string]string{"lost": b, "gained": a}[c.Change]; c.Ports != "" {
				out = append(out, c)
			}
		}
	}
	return out
}

// openPorts labels the ports account reaches at the addresses of t.
func (c Compiled) openPorts(account string, t Target) string {
	var open []PortRange
	if c.owns(account, t, ActionPrivateAccess) {
		open = allPorts
	} else if c.AllowPrivateAccess {
		open = ports(c.matching(c.Allows, account, t, ActionPrivateAccess))
	}
	return portsLabel(subtractPorts(open, ports(append(c.matching(c.Denies, account, t, ActionPrivateAccess), c.sameTargetDenies(account, t, 0)...))))
}

// ownerPorts labels the ports the owner keeps for private access on their machine: every port minus their denies.
func (c Compiled) ownerPorts(owner string, t Target) string {
	return portsLabel(subtractPorts(allPorts, ports(c.matching(c.Denies, owner, t, ActionPrivateAccess))))
}

// unowned drops the grants the owner guardrail gives anyway: they never change with the policy.
func (c Compiled) unowned(gs []Grant) []Grant {
	out := make([]Grant, 0, len(gs))
	for _, g := range gs {
		if !c.owns(g.Account, g.Target, g.Action) {
			out = append(out, g)
		}
	}
	return out
}

// WhoCan lists every member allowed action on t, or on some addresses of it, with the reason. A published port is also
// reached through what is allowed on its machine.
func (c Compiled) WhoCan(t Target, action string) []Access {
	var out []Access
	port, onMachine := 0, Target{}
	if s := c.x.serviceIDs[t.ID]; t.Kind == "service" && s.Kind == "port" && action == ActionPrivateAccess {
		port, onMachine = s.Port, Target{Kind: "machine", ID: s.MachineID}
	}
	for _, m := range c.x.inv.Members {
		targets := parts(c.Grants, m.AccountID, t, action)
		if port != 0 {
			targets = append(targets, onMachine)
		}
		for _, t := range targets {
			d := c.decide(m.AccountID, t, action, port)
			if !d.Allowed {
				continue
			}
			a := Access{Subject: c.x.userLabel(m.AccountID), Target: c.x.targetLabel(t), Action: action, Reason: d.Reason, Rules: d.Rules}
			if action == ActionPrivateAccess && d.Reason == "rule" {
				a.Ports = portsLabel(subtractPorts(ports(c.matching(c.Allows, m.AccountID, t, action)), ports(c.matching(c.Denies, m.AccountID, t, action))))
			}
			out = append(out, a)
		}
	}
	return out
}

// WhatCan lists everything a member may do: owner access on their own machines and the host and subnet services they
// published, then the enforced grants (without what a shared machine's own policy turns off).
func (c Compiled) WhatCan(account string) []Access {
	var out []Access
	for _, m := range c.x.inv.Machines {
		t := Target{Kind: "machine", ID: m.ID}
		for _, action := range MachineActions {
			if c.Decide(account, t, action, 0).Reason == "owner" {
				out = append(out, Access{Subject: c.x.userLabel(account), Target: c.x.targetLabel(t), Action: action, Reason: "owner"})
			}
		}
	}
	for _, s := range c.x.inv.Services {
		if t := (Target{Kind: "service", ID: s.ID}); !s.Gone && c.Decide(account, t, ActionPrivateAccess, 0).Reason == "owner" {
			out = append(out, Access{Subject: c.x.userLabel(account), Target: c.x.targetLabel(t), Action: ActionPrivateAccess, Reason: "owner", Except: c.exceptions(account, t, allPorts)})
		}
	}
	for _, g := range c.Enforced() {
		if g.Account == account && !(g.Target.Kind == "machine" && c.x.byMachineID[g.Target.ID].off(account, g.Action)) {
			a := c.access(g)
			a.Except = c.exceptions(account, g.Target, g.Ports)
			out = append(out, a)
		}
	}
	return out
}

// User resolves "user:<email>" to an account ID in this compiled policy's workspace.
func (c Compiled) User(name string) (string, bool) { return c.x.user(name) }

// Target resolves "machine:<alias>", "tunnel:<name>" or "env:team".
func (c Compiled) Target(name string) (Target, bool) { return c.x.target(name) }
