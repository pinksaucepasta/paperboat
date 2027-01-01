package policy

import "slices"

// SeenBy is c as a member who may not read the policy knows the workspace: only the machines, tunnels and
// services they can reach, and only the tags those machines carry. Names are resolved against it (Target,
// TokenScopeRows, MachineIDs, Tags), so a thing they cannot reach answers exactly like one that does not exist. Access
// itself is still decided on c.
func (c Compiled) SeenBy(account string) Compiled {
	full, inv := c.x.inv, c.x.inv
	inv.Machines, inv.Resources, inv.Services = nil, nil, nil
	holds := map[string]bool{} // machines named by a service they reach
	for _, s := range full.Services {
		if !s.Gone && (c.Decide(account, Target{Kind: "service", ID: s.ID}, ActionPrivateAccess, 0).Allowed ||
			s.Kind == "port" && c.Decide(account, Target{Kind: "machine", ID: s.MachineID}, ActionPrivateAccess, s.Port).Allowed) {
			inv.Services = append(inv.Services, s)
			holds[s.MachineID] = true
		}
	}
	seen := map[string]bool{}
	for _, m := range full.Machines {
		if holds[m.ID] || m.PersonalOwner == account || c.reaches(account, Target{Kind: "machine", ID: m.ID}, seenActions) {
			inv.Machines = append(inv.Machines, m)
			seen[m.ID] = true
		}
	}
	for _, r := range full.Resources {
		if r.Owner == account || c.reaches(account, Target{Kind: "tunnel", ID: r.ID}, ResourceActions) {
			inv.Resources = append(inv.Resources, r)
		}
	}
	tags := map[string][]string{}
	for tag, machines := range c.tags {
		if own := slices.DeleteFunc(slices.Clone(machines), func(id string) bool { return !seen[id] }); len(own) > 0 {
			tags[tag] = own
		}
	}
	return Compiled{x: newIndex(inv), tags: tags, AllowPrivateAccess: c.AllowPrivateAccess}
}

// seenActions are the actions that make a machine reachable. Being recorded there does not, and publish_service is the
// managers' right, which Decide does not check. public_tunnel comes with tunnel_manage.
var seenActions = append(slices.Clone(MachineActions), ActionRecordingView, ActionExitNode)

func (c Compiled) reaches(account string, t Target, actions []string) bool {
	return slices.ContainsFunc(actions, func(a string) bool { return c.Decide(account, t, a, 0).Allowed })
}

// MachineIDs are the machines of the policy's workspace.
func (c Compiled) MachineIDs() []string {
	out := make([]string, len(c.x.inv.Machines))
	for i, m := range c.x.inv.Machines {
		out[i] = m.ID
	}
	return out
}

// Tags are the tags with their machines, by ID.
func (c Compiled) Tags() map[string][]string { return c.tags }
