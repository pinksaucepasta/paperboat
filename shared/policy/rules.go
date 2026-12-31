package policy

import (
	"slices"
	"strings"
)

// compileRule checks one rule and adds its grants to allow or deny. Every dst of a rule must
// be of one family (machines, tunnels, or ENV), and every action must apply to it.
func compileRule(c *collector, allow, deny *builder, x *index, groups map[string][]string, tags map[string][]string, p string, idx int, r Rule) {
	before := len(c.errs)
	list, denies := r.Actions()
	field := map[bool]string{false: "allow", true: "deny"}[denies]
	for _, f := range []struct {
		name string
		list []string
	}{{"src", r.Src}, {"dst", r.Dst}, {field, list}} {
		if len(f.list) == 0 {
			c.add(pointer(p, f.name), "empty", "%q must list at least one entry", f.name)
		}
	}
	accounts := ruleSubjects(c, x, groups, pointer(p, "src"), r.Src, denies)
	family, targets := ruleTargets(c, x, groups, tags, pointer(p, "dst"), r.Dst, denies)
	actions := ruleActions(c, x.inv.Team, family, pointer(p, field), list, denies)
	ports := rulePorts(c, p, family, actions, r.Ports, denies)
	if len(c.errs) > before {
		return
	}
	b := map[bool]*builder{false: allow, true: deny}[denies]
	for _, a := range accounts {
		for _, t := range targets {
			for _, action := range actions {
				b.add(a, t, action, ports, idx)
			}
		}
	}
}

// rulePorts checks a rule's ports. Without ports, an allow on machines covers 80, 443 and 1024 and above (as
// automatic private access does); an allow on services and a deny cover every port.
func rulePorts(c *collector, p, family string, actions []string, ports []PortRange, deny bool) []PortRange {
	if ports == nil {
		return defaultPorts(family, deny)
	}
	if !slices.Equal(actions, []string{ActionPrivateAccess}) {
		c.add(pointer(p, "ports"), "ports_need_private_access", "ports apply only when the actions are exactly [\"private_access\"]")
	}
	if len(ports) == 0 {
		c.add(pointer(p, "ports"), "empty", "\"ports\" must list at least one port; leave it out for the default")
	}
	return mergePorts(ports)
}

func defaultPorts(family string, deny bool) []PortRange {
	if deny || family == "service" {
		return allPorts
	}
	return slices.Clone(DefaultPrivatePorts)
}

func ruleSubjects(c *collector, x *index, groups map[string][]string, p string, src []string, deny bool) []string {
	seen := map[string]bool{}
	var out []string
	add := func(a string) {
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	for i, e := range src {
		ep := pointer(p, i)
		kind, name, _ := strings.Cut(e, ":")
		switch {
		case e == "*":
			for _, m := range x.inv.Members {
				add(m.AccountID)
			}
		case kind == "user":
			if a, ok := resolveUser(c, ep, x, e, ""); ok {
				add(a)
			}
		case kind == "group":
			accounts := groupMembers(c, x, groups, ep, e, deny)
			if deny && x.countsUnlisted(e) {
				accounts = slices.Concat(accounts, x.inv.Unlisted)
			}
			for _, a := range accounts {
				if _, here := x.byAccount[a]; here { // the inventory may leave out who differs from another only by name
					add(a)
				}
			}
		case kind == "role":
			if !slices.Contains(Roles, name) {
				c.add(ep, "unknown_role", "roles are role:owner, role:admin (owners and admins), role:billing, role:auditor and role:member (everyone)")
				continue
			}
			for _, m := range x.inv.Members {
				if RoleMatches(name, m.Role) {
					add(m.AccountID)
				}
			}
		default:
			c.add(ep, "invalid_subject", "%q is not a subject; use user:<email>, group:<name>, role:<owner|admin|billing|auditor|member> or *", e)
		}
	}
	return out
}

// addedBy starts a target that covers the machines a member, or the members of a group, added to the team.
const addedBy = "added-by:"

// groupMembers are the accounts of group:<name>, which only a team has, for a rule that denies or anything else.
func groupMembers(c *collector, x *index, groups map[string][]string, p, name string, deny bool) []string {
	if isProviderGroup(name) {
		return providerMembers(c, x, p, name, deny)
	}
	members, ok := groups[name]
	if !x.inv.Team {
		c.add(p, "team_only", "groups are a team setting; in a personal workspace there is only you")
	} else if !ok {
		c.add(p, "unknown_group", "group %q is not defined in \"groups\"", name)
	}
	return members
}

// people are the accounts of user:<email> or group:<name>.
func people(c *collector, x *index, groups map[string][]string, p, who string, deny bool) []string {
	if strings.HasPrefix(who, "group:") {
		return groupMembers(c, x, groups, p, who, deny)
	}
	if a, ok := resolveUser(c, p, x, who, "name user:<email> or group:<name>"); ok {
		return []string{a}
	}
	return nil
}

// machinesAddedBy are the machines of an added-by: target; who is what follows it.
func machinesAddedBy(c *collector, x *index, groups map[string][]string, p, who string, deny bool) (ids []string) {
	if !x.inv.Team {
		c.add(p, "team_only", "added-by targets exist only in a team workspace; use machine:* for all your machines")
		return nil
	}
	var accounts []string
	if a, ok := x.adder(who); ok {
		accounts = []string{a}
	} else {
		accounts = people(c, x, groups, p, who, deny)
	}
	for _, m := range x.inv.Machines {
		if slices.Contains(accounts, m.AddedBy) {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

// addedByUnlisted are the machines that the people of Inventory.Unlisted added.
func (x *index) addedByUnlisted() (ids []string) {
	for _, m := range x.inv.Machines {
		if slices.Contains(x.inv.Unlisted, m.AddedBy) {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

// addedByKey is an added-by: target as it is stored: the account in place of the address, as in Internalize.
func addedByKey(x *index, target string) string {
	if who := strings.TrimPrefix(target, addedBy); isProviderGroup(who) {
		return addedBy + x.groupKey(who)
	}
	if a, ok := x.adder(strings.TrimPrefix(target, addedBy)); ok {
		return addedBy + "user:#" + a
	}
	return target
}

// ruleTargets returns the rule's family ("machine", "resource", "service" or "env") and its targets. groups is nil for a
// scope, which names machines and tags but not who added them.
func ruleTargets(c *collector, x *index, groups, tags map[string][]string, p string, dst []string, deny bool) (string, []Target) {
	family := ""
	seen := map[Target]bool{}
	var out []Target
	add := func(t Target) {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	for i, e := range dst {
		ep := pointer(p, i)
		kind, name, _ := strings.Cut(e, ":")
		f := ""
		switch kind {
		case "machine":
			f = "machine"
			if name == "*" {
				for _, m := range x.inv.Machines {
					add(Target{Kind: "machine", ID: m.ID})
				}
			} else if machineError(c, ep, x, name) == "" {
				m, _ := x.machine(name)
				add(Target{Kind: "machine", ID: m.ID})
			}
		case "tag":
			f = "machine"
			ids, ok := tags[e]
			if !ok {
				c.add(ep, "unknown_tag", "tag %q is not defined in \"tags\"", e)
			}
			for _, id := range ids {
				if _, app := x.apps[id]; !app { // an app hosts nothing a rule could give
					add(Target{Kind: "machine", ID: id})
				}
			}
		case "added-by":
			f = "machine"
			if groups == nil {
				c.add(ep, "invalid_target", "an API token or a recipe cannot name machines by who added them (%q); name the machines or a tag", e)
				continue
			}
			for _, id := range machinesAddedBy(c, x, groups, ep, name, deny) {
				add(Target{Kind: "machine", ID: id})
			}
			if deny && x.countsUnlisted(name) {
				for _, id := range x.addedByUnlisted() {
					add(Target{Kind: "machine", ID: id})
				}
			}
		case "tunnel":
			f = "resource"
			if r, ok := x.resources[e]; ok {
				add(Target{Kind: "tunnel", ID: r.ID})
			} else {
				c.add(ep, "unknown_tunnel", "tunnel %q is not in this workspace", name)
			}
		case "service":
			f = "service"
			ss, within, machine, code := x.serviceTarget(name)
			if within != "" {
				name = strings.TrimSuffix(name, "/"+within)
			}
			switch code {
			case "":
				for _, s := range ss {
					if s.Gone && !deny {
						c.add(ep, "unknown_service", "%q is not published; publish it, then name the service", e)
						continue
					}
					if within != "" {
						if problem := s.rangeProblem(within); problem != "" {
							c.add(ep, "invalid_address", "%q: %s", e, problem)
							continue
						}
					}
					add(Target{Kind: "service", ID: s.ID, Range: within})
				}
			case "invalid_target":
				c.add(ep, code, "a service target is service:<machine>/<name>, service:<machine>/<network>/<IP or range>, service:<machine>/* or service:*")
			case "unknown_service":
				c.add(ep, code, "machine %q publishes no service %q", machine, name[len(machine)+1:])
			default:
				machineError(c, ep, x, machine)
			}
		case "env":
			f = "env"
			if !x.inv.Team {
				c.add(ep, "team_only", "env:team exists only in a team workspace")
			} else if name != "team" {
				c.add(ep, "unknown_env_scope", "the ENV target is env:team")
			} else {
				add(Target{Kind: "env", ID: x.inv.TeamID})
			}
		default:
			c.add(ep, "invalid_target", "%q is not a target; use machine:<alias>, machine:*, tag:<name>, added-by:user:<email>, added-by:group:<name>, tunnel:<name>, service:<machine>/<name> or env:team", e)
			continue
		}
		if family == "" {
			family = f
		} else if f != family {
			c.add(ep, "mixed_targets", "one rule's dst must be all machines (also by tag or who added them), all tunnels, all services, or env:team; split it into two rules")
		}
	}
	return family, out
}

func ruleActions(c *collector, team bool, family, p string, allow []string, deny bool) []string {
	valid := map[string][]string{"machine": slices.Concat(MachineActions, RecordingActions, NetworkActions, SharedTerminalActions, UpkeepActions), "resource": ResourceActions,
		"service": ServiceActions, "env": ENVActions}[family]
	var out []string
	for i, a := range allow {
		ep := pointer(p, i)
		switch {
		case a == "*" && family == "machine":
			out = append(out, expandAction(a, deny)...)
		case (slices.Contains(RecordingActions, a) || a == ActionMachineManage) && family == "machine" && !team:
			c.add(ep, "team_only", "%q exists only in a team workspace", a)
		case a == ActionPublishService && family == "machine" && !deny:
			c.add(ep, "deny_only", "machine managers may publish services already; a rule can only deny publish_service")
		case a == ActionPublicTunnel && family == "machine" && !deny:
			c.add(ep, "deny_only", "tunnel_manage allows public tunnels already; a rule can only deny public_tunnel")
		case a == ActionTerminalWatch && family == "machine" && !deny:
			c.add(ep, "deny_only", "whoever a terminal is shared with may watch it already; a rule can only deny terminal_watch")
		case a == ActionTerminalControl && family == "machine" && !deny && !team:
			c.add(ep, "team_only", "an allow of terminal_control is for terminals shared with a team; in a personal workspace a rule can only deny it")
		case a == ActionExitNode && family == "machine" && deny:
			c.add(ep, "allow_only", "exit_node is allowed by rules only; leave a member out of the allow rule instead")
		case slices.Contains(valid, a):
			out = append(out, expandAction(a, deny)...)
		case family == "":
			// dst already failed; the action cannot be checked against it.
		case knownAction(a) || a == "*":
			c.add(ep, "action_not_for_target", "%q does not apply to these targets; they allow: %s", a, strings.Join(valid, ", "))
		default:
			c.add(ep, "unknown_action", "unknown action %q; actions are %s", a, strings.Join(slices.Concat(MachineActions, RecordingActions, NetworkActions, SharedTerminalActions, UpkeepActions, ENVActions), ", "))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func knownAction(a string) bool {
	return slices.Contains(MachineActions, a) || slices.Contains(RecordingActions, a) || slices.Contains(NetworkActions, a) || slices.Contains(SharedTerminalActions, a) || slices.Contains(UpkeepActions, a) || slices.Contains(ENVActions, a)
}

// Roles are the role:<name> subjects. Roles give admin rights only; machine use comes from rules.
var Roles = []string{"owner", "admin", "billing", "auditor", "member"}

// RoleMatches reports whether a member with role has the role subject name: role:member is
// every member, role:admin owners and admins, the others match exactly. The server's SQL check
// (workspace_policy_rule_ports) uses the same rule.
func RoleMatches(name, role string) bool {
	return name == "member" || name == role || (name == "admin" && role == "owner")
}
