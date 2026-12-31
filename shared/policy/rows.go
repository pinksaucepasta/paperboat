package policy

import (
	"maps"
	"slices"
	"sort"
	"strings"
)

// Row is one rule entry as the server stores it for enforcement: subjects and targets stay
// symbolic (a role, every member, a group, a tag, every machine) so that members joining and
// machines being shared need no recompilation; the server's SQL check resolves them per
// request with the same meaning as Decide. Account, machine and resource names are resolved to
// IDs. Groups and Tags list their members by ID.
type Row struct {
	Rule        int         `json:"rule"`
	Deny        bool        `json:"deny"`
	SubjectKind string      `json:"subject_kind"`           // all, role, account or group
	SubjectID   string      `json:"subject_id"`             // "", owner/admin/member, account ID, group name
	TargetKind  string      `json:"target_kind"`            // all_machines, machine, tag, tunnel, service, machine_services, all_services or env
	TargetID    string      `json:"target_id"`              // "", machine ID, tag name or added-by: target, resource ID, service ID, team ID
	TargetRange string      `json:"target_range,omitempty"` // service: the addresses of the network it is about, "" for all
	Action      string      `json:"action"`
	Ports       []PortRange `json:"ports"` // private_access only; other actions every port
}

// Stored is what the server writes for one policy version.
type Stored struct {
	Rows               []Row
	Groups             map[string][]string // group name → account IDs
	Tags               map[string][]string // tag name → machine IDs, and each added-by: target's (Compiled.addedBy)
	ApproveExcept      []string            // the accounts whose new machines do not wait
	GoneGroups         []string            // IDs of the provider's groups that are named and gone (ProviderGroup.Gone)
	AllowPrivateAccess bool
}

// Store returns the enforcement form of a compiled policy.
func (c Compiled) Store() Stored {
	tags := maps.Clone(c.tags)
	maps.Copy(tags, c.addedBy)
	return Stored{Rows: c.rows, Groups: c.groups, Tags: tags, ApproveExcept: c.approveExcept, GoneGroups: c.goneGroups, AllowPrivateAccess: c.AllowPrivateAccess}
}

func symbolicRows(x *index, idx int, r Rule) []Row {
	list, deny := r.Actions()
	var actions []string
	for _, a := range list {
		actions = append(actions, expandAction(a, deny)...)
	}
	family := ""
	if len(r.Dst) > 0 && strings.HasPrefix(r.Dst[0], "service:") {
		family = "service" // one rule names one family (compileRule)
	}
	ports := defaultPorts(family, deny)
	if r.Ports != nil {
		ports = mergePorts(r.Ports)
	}
	type subject struct{ kind, id string }
	var subjects []subject
	for _, s := range r.Src {
		if !deny && x.goneGroup(s) {
			continue
		}
		kind, id := symbolicSubject(x, s)
		subjects = append(subjects, subject{kind, id})
	}
	if deny && slices.ContainsFunc(r.Src, x.countsUnlisted) {
		subjects = append(subjects, subject{"group", UnlistedGroup})
	}
	type target struct{ kind, id, within string }
	var targets []target
	for _, d := range r.Dst {
		if !deny && x.goneGroup(d) {
			continue
		}
		kind, id, within := symbolicTarget(x, d)
		targets = append(targets, target{kind, id, within})
	}
	if deny && slices.ContainsFunc(r.Dst, x.countsUnlisted) {
		targets = append(targets, target{"tag", addedBy + UnlistedGroup, ""})
	}
	var out []Row
	for _, s := range subjects {
		for _, t := range targets {
			for _, a := range actions {
				row := Row{Rule: idx, Deny: deny, SubjectKind: s.kind, SubjectID: s.id, TargetKind: t.kind, TargetID: t.id, TargetRange: t.within, Action: a, Ports: allPorts}
				if a == ActionPrivateAccess {
					row.Ports = ports
				}
				out = append(out, row)
			}
		}
	}
	return out
}

func symbolicSubject(x *index, s string) (string, string) {
	if s == "*" {
		return "all", ""
	}
	kind, name, _ := strings.Cut(s, ":")
	switch kind {
	case "user":
		a, _ := x.user(s)
		return "account", a
	case "group":
		return "group", x.groupKey(s)
	}
	return "role", name
}

func symbolicTarget(x *index, d string) (kind, id, within string) {
	switch {
	case d == "machine:*":
		return "all_machines", "", ""
	case strings.HasPrefix(d, "tag:"):
		return "tag", d, ""
	case strings.HasPrefix(d, addedBy):
		return "tag", addedByKey(x, d), ""
	case d == "service:*":
		return "all_services", "", ""
	case strings.HasPrefix(d, "service:") && strings.HasSuffix(d, "/*"):
		m, _ := x.machine(strings.TrimSuffix(strings.TrimPrefix(d, "service:"), "/*"))
		return "machine_services", m.ID, ""
	}
	t, _ := x.target(d)
	return t.Kind, t.ID, t.Range
}

func sortRows(rows []Row) {
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Rule < rows[j].Rule })
}

// TokenScopeRows is ScopeRows for an API token scope, whose tags must all exist.
func (c Compiled) TokenScopeRows(scope []ScopeEntry) ([]Row, Errors) {
	if errs := c.ValidateTokenScope(scope); len(errs) > 0 {
		return nil, errs
	}
	return c.ScopeRows(scope)
}

// ScopeRows is the enforcement form of a recipe's reach, like Store for rules: machines by
// ID, tags and every machine by name. A scope narrows; an entry without ports covers for
// private_access what an allow rule without them does (the creator's own ports still apply).
func (c Compiled) ScopeRows(scope []ScopeEntry) ([]Row, Errors) {
	if errs := c.ValidateScope(scope); len(errs) > 0 {
		return nil, errs
	}
	var out []Row
	for i, e := range scope {
		for _, row := range symbolicRows(c.x, i, Rule{Src: []string{"*"}, Dst: e.Dst, Allow: e.Allow, Ports: e.Ports}) {
			row.SubjectKind, row.SubjectID = "recipe", ""
			out = append(out, row)
		}
	}
	return out, nil
}
