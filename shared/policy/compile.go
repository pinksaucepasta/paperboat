package policy

import (
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/tailscale/hujson"
)

// Grant is one compiled permission: an account may perform an action on a target. Rules
// lists the indexes of the rules that give (or, in Compiled.Denies, take away) it. Ports is
// set only for private_access.
type Grant struct {
	Account string      `json:"account"`
	Target  Target      `json:"target"`
	Action  string      `json:"action"`
	Ports   []PortRange `json:"ports,omitempty"`
	Rules   []int       `json:"rules"`
}

// Compiled is a validated policy expanded against one inventory. Every list is sorted and
// holds at most one entry per account (or token), target and action.
type Compiled struct {
	// Allows and Denies are what the allow and deny rules say, before one is taken from the
	// other; explain uses them to name the deciding rule.
	Allows []Grant
	Denies []Grant
	// Grants is Allows minus Denies: the access the policy gives.
	Grants             []Grant
	AllowPrivateAccess bool
	// ApproveNewMachines and RecordingAdminsOnly are the team's approve_new_machines and recording_start.
	ApproveNewMachines, RecordingAdminsOnly bool
	// TerminalSharing is the file's terminal_sharing.
	TerminalSharing string
	// addedBy are the machines of each added-by: target the file names, by the target's stored form (addedByKey);
	// approveExcept are the accounts whose machines do not wait.
	addedBy       map[string][]string
	approveExcept []string
	goneGroups    []string // IDs of the provider's groups the file names and the provider has no more
	// Scopes holds each scoped API token's scope, keyed by token ID, with Account empty.
	// A scope entry whose names no longer resolve matches nothing.
	Scopes map[string][]Grant
	// Reach holds each recipe's reach, keyed by recipe ID, with Account empty. An entry whose
	// names no longer resolve matches nothing.
	Reach  map[string][]Grant
	x      *index
	tags   map[string][]string
	groups map[string][]string
	rows   []Row
}

// Validate parses, checks against the inventory and limits, compiles, and runs the file's
// tests. A policy may be saved only when Errors is empty.
func Validate(src []byte, inv Inventory, limits Limits) (Document, Compiled, Errors) {
	if limits.MaxBytes > 0 && len(src) > limits.MaxBytes {
		return Document{}, Compiled{}, Errors{{Code: "too_large", Message: "the policy file is larger than the limit of " + bytesLabel(limits.MaxBytes)}}
	}
	d, errs := Parse(src)
	if len(errs) > 0 {
		return d, Compiled{}, errs
	}
	c, errs := Compile(d, inv, limits)
	named := &collector{errs: errs}
	checkRepositories(named, d, newIndex(inv))
	checkProviderGroups(named, d, newIndex(inv))
	checkConfigSyncTargets(named, src, d)
	if len(named.errs) > 0 {
		if v, err := hujson.Parse(src); err == nil { // Parse read it above
			return d, c, located(src, v, named.errs.sorted())
		}
		return d, c, named.errs.sorted()
	}
	return d, c, RunTests(d, c)
}

// Compile checks every name in d against inv and the limits, then expands the rules into
// grants and the inventory's token scopes. It does not run the file's tests.
func Compile(d Document, inv Inventory, limits Limits) (Compiled, Errors) {
	c := &collector{}
	x := newIndex(inv)
	checkLimits(c, d, limits)
	groups := map[string][]string{}
	if inv.Team {
		groups = compileGroups(c, d, x)
	} else if d.Groups != nil {
		c.add("/groups", "team_only", "groups are a team setting; in a personal workspace there is only you")
	}
	tags := compileTags(c, d, x)
	if d.AllowPrivateAccess != nil && !inv.Team {
		c.add("/allow_private_access", "team_only", "allow_private_access is a team setting; in a personal workspace it is always on")
	}
	if d.HoldFiles != "" && !inv.Team {
		c.add("/hold_files", "team_only", "hold_files is a team setting; in a personal workspace your machines always hold files for each other")
	}
	if d.ApproveNewMachines != nil && !inv.Team {
		c.add("/approve_new_machines", "team_only", "approve_new_machines is a team setting; machines in a personal workspace are yours")
	}
	if d.RecordingStart != "" && !inv.Team {
		c.add("/recording_start", "team_only", "recording_start is a team setting; in a personal workspace only you start recordings")
	}
	for i, r := range d.ConfigSync {
		if r.AllowOtherRepository != nil && !inv.Team {
			c.add(pointer("/config_sync", i, "allow_other_repository"), "team_only", "allow_other_repository is a team setting; in a personal workspace you choose for your machines")
		}
		if r.Start != "" && !inv.Team {
			c.add(pointer("/config_sync", i, "start"), "team_only", "start is a team setting; on your own machines you start config sync yourself")
		}
	}
	var except []string
	if d.ApproveNewMachines != nil {
		for i, e := range d.ApproveNewMachines.Except {
			except = append(except, people(c, x, groups, pointer("/approve_new_machines/except", i), e, false)...)
		}
	}
	allow, deny := newBuilder(), newBuilder()
	for i, r := range d.Rules {
		compileRule(c, allow, deny, x, groups, tags, pointer("/rules", i), i, r)
	}
	compileConfigSync(c, d, x, groups, tags)
	if len(c.errs) > 0 {
		return Compiled{x: x}, c.errs.sorted()
	}
	var rows []Row
	for i, r := range d.Rules {
		rows = append(rows, symbolicRows(x, i, r)...)
	}
	sortRows(rows)
	addedBy := addedByTargets(d, x, groups)
	ofProvider, gone := x.providerRows(d)
	maps.Copy(groups, ofProvider)
	out := Compiled{Allows: allow.list(), Denies: deny.list(), x: x, tags: tags, groups: groups, rows: rows,
		AllowPrivateAccess: !inv.Team || (d.AllowPrivateAccess != nil && *d.AllowPrivateAccess),
		ApproveNewMachines: d.ApproveNewMachines == nil || !d.ApproveNewMachines.Off, RecordingAdminsOnly: d.RecordingStart == RecordingStartAdmins, TerminalSharing: d.TerminalShares(),
		addedBy: addedBy, approveExcept: except, goneGroups: gone}
	out.Grants = subtract(out.Allows, out.Denies)
	out.Scopes = map[string][]Grant{}
	for _, t := range inv.Tokens {
		out.Scopes[t.ID], _ = out.compileScope(t.Scope, false)
	}
	out.Reach = map[string][]Grant{}
	for _, r := range inv.Recipes {
		out.Reach[r.ID] = nil
		if len(r.Reach) > 0 {
			out.Reach[r.ID], _ = out.compileScope(r.Reach, true)
		}
	}
	return out, nil
}

// ValidateScope checks a recipe's reach against this policy's workspace; a recipe is created or
// changed only when it returns no errors. A tag no machine carries yet is accepted (reachTags).
// Paths are relative to the scope list.
func (c Compiled) ValidateScope(scope []ScopeEntry) Errors {
	_, errs := c.compileScope(scope, true)
	return errs
}

// ValidateTokenScope checks an API token scope; unlike a reach, every tag must exist (unknown_tag).
func (c Compiled) ValidateTokenScope(scope []ScopeEntry) Errors {
	_, errs := c.compileScope(scope, false)
	return errs
}

func (c Compiled) compileScope(scope []ScopeEntry, reach bool) ([]Grant, Errors) {
	tags := c.tags
	e := &collector{}
	b := newBuilder()
	if len(scope) == 0 {
		e.add("", "empty", "a scope lists at least one {dst, allow} entry; leave the scope out for full access")
	}
	for i, s := range scope {
		p := pointer("", i)
		before := len(e.errs)
		if len(s.Dst) == 0 || len(s.Allow) == 0 {
			e.add(p, "empty", "a scope entry needs dst and allow")
		}
		if reach {
			tags = reachTags(c.tags, s.Dst)
		}
		family, targets := ruleTargets(e, c.x, nil, tags, pointer(p, "dst"), s.Dst, false)
		actions := ruleActions(e, c.x.inv.Team, family, pointer(p, "allow"), s.Allow, false)
		if slices.Contains(actions, ActionTerminalControl) {
			e.add(pointer(p, "allow"), "action_not_for_target", "a token or recipe joins shared terminals with \"terminal\"; terminal_control is for rules only")
		}
		if slices.Contains(actions, ActionMachineManage) {
			e.add(pointer(p, "allow"), "action_not_for_target", "a token or recipe does not look after machines; machine_manage is for rules only")
		}
		ports := rulePorts(e, p, family, actions, s.Ports, false)
		if len(e.errs) > before {
			continue
		}
		for _, t := range targets {
			for _, a := range actions {
				b.add("", t, a, ports, i)
			}
		}
	}
	return b.list(), e.errs.sorted()
}

func bytesLabel(n int) string {
	if n%1024 == 0 {
		return strconv.Itoa(n/1024) + " KiB"
	}
	return strconv.Itoa(n) + " bytes"
}

func checkLimits(c *collector, d Document, l Limits) {
	over := func(path string, n, max int, what string) {
		if max > 0 && n > max {
			c.add(path, "limit", "%d %s; the limit is %d", n, what, max)
		}
	}
	over("/rules", len(d.Rules), l.MaxRules, "rules")
	over("/tags", len(d.Tags), l.MaxTags, "tags")
	over("/groups", len(d.Groups), l.MaxGroups, "groups")
	over("/tests", len(d.Tests), l.MaxTests, "tests")
	over("/config_sync", len(d.ConfigSync), l.MaxRules, "config_sync rules")
	if d.ApproveNewMachines != nil {
		over("/approve_new_machines/except", len(d.ApproveNewMachines.Except), l.MaxEntriesPerList, "entries")
	}
	for i, r := range d.ConfigSync {
		over(pointer("/config_sync", i, "dst"), len(r.Dst), l.MaxEntriesPerList, "entries")
	}
	for name, entries := range d.Groups {
		over(pointer("/groups", name), len(entries), l.MaxEntriesPerList, "entries")
	}
	for name, entries := range d.Tags {
		over(pointer("/tags", name), len(entries), l.MaxEntriesPerList, "entries")
	}
	for i, r := range d.Rules {
		over(pointer("/rules", i, "src"), len(r.Src), l.MaxEntriesPerList, "entries")
		over(pointer("/rules", i, "dst"), len(r.Dst), l.MaxEntriesPerList, "entries")
	}
}

func compileGroups(c *collector, d Document, x *index) map[string][]string {
	out := map[string][]string{}
	for name, entries := range d.Groups {
		p := pointer("/groups", name)
		g, ok := strings.CutPrefix(name, "group:")
		if !ok || !ValidName(g) {
			c.add(p, "invalid_name", "a group is named group:<name> (lowercase letters, digits, '.', '_', '-')")
			continue
		}
		var accounts []string
		for i, e := range entries {
			if a, ok := resolveUser(c, pointer(p, i), x, e, "a group holds user:<email> entries"); ok {
				accounts = append(accounts, a)
			}
		}
		out[name] = accounts
	}
	return out
}

func compileTags(c *collector, d Document, x *index) map[string][]string {
	out := map[string][]string{}
	for name, entries := range d.Tags {
		p := pointer("/tags", name)
		t, ok := strings.CutPrefix(name, "tag:")
		if !ok || !ValidName(t) {
			c.add(p, "invalid_name", "a tag is named tag:<name> (lowercase letters, digits, '.', '_', '-')")
			continue
		}
		var machines []string
		for i, e := range entries {
			ep := pointer(p, i)
			alias, ok := strings.CutPrefix(e, "machine:")
			if !ok || alias == "*" {
				c.add(ep, "not_allowed_in_tag", "a tag holds machine:<alias> entries, not %q", e)
				continue
			}
			switch m, code := x.tagged(alias); code {
			case "":
				machines = append(machines, m.ID)
			case "ambiguous_app":
				c.add(ep, "ambiguous_machine", "two apps are called %q; write machine:<app ID> (`pb ls --wide` shows the IDs)", alias)
			default:
				machineError(c, ep, x, alias)
			}
		}
		out[name] = machines
	}
	return out
}

func resolveUser(c *collector, path string, x *index, e, what string) (string, bool) {
	if !strings.HasPrefix(e, "user:") {
		c.add(path, "invalid_subject", "%s, not %q", what, e)
		return "", false
	}
	a, ok := x.user(e)
	if !ok {
		c.add(path, "unknown_user", "%q is not a member of this workspace", strings.TrimPrefix(e, "user:"))
	}
	return a, ok
}

type grantKey struct {
	account string
	target  Target
	action  string
}

type builder struct{ grants map[grantKey]*Grant }

func newBuilder() *builder { return &builder{grants: map[grantKey]*Grant{}} }

func (b *builder) add(account string, t Target, action string, ports []PortRange, rule int) {
	k := grantKey{account, t, action}
	g, ok := b.grants[k]
	if !ok {
		g = &Grant{Account: account, Target: t, Action: action}
		b.grants[k] = g
	}
	if !slices.Contains(g.Rules, rule) {
		g.Rules = append(g.Rules, rule)
		slices.Sort(g.Rules)
	}
	if action == ActionPrivateAccess {
		g.Ports = mergePorts(append(g.Ports, ports...))
	}
}

func (b *builder) list() []Grant {
	out := make([]Grant, 0, len(b.grants))
	for _, g := range b.grants {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool { return grantLess(out[i], out[j]) })
	return out
}

func grantLess(a, b Grant) bool {
	ka := [...]string{a.Account, a.Target.Kind, a.Target.ID, a.Action, a.Target.Range}
	kb := [...]string{b.Account, b.Target.Kind, b.Target.ID, b.Action, b.Target.Range}
	return slices.Compare(ka[:], kb[:]) < 0
}

// findGrants are the grants on t's machine, tunnel, service or ENV, whichever addresses of a network they name.
func findGrants(gs []Grant, account string, t Target, action string) []Grant {
	want := Grant{Account: account, Target: Target{Kind: t.Kind, ID: t.ID}, Action: action}
	from := sort.Search(len(gs), func(i int) bool { return !grantLess(gs[i], want) })
	to := from
	for to < len(gs) && gs[to].Account == account && gs[to].Target.Kind == t.Kind && gs[to].Target.ID == t.ID && gs[to].Action == action {
		to++
	}
	return gs[from:to]
}

// covering are the grants that hold for all of t: those naming no addresses, or a range t's are in.
func covering(gs []Grant, account string, t Target, action string) (out []Grant) {
	for _, g := range findGrants(gs, account, t, action) {
		if g.Target.Range == "" || rangeHolds(g.Target.Range, t.Range) {
			out = append(out, g)
		}
	}
	return out
}

// subtract removes denied access from allowed access: a whole grant, or for private_access
// the denied ports. An allow of some addresses of a network that a wider one gives anyway is left out.
func subtract(allows, denies []Grant) []Grant {
	out := make([]Grant, 0, len(allows))
	for _, g := range allows {
		denied := covering(denies, g.Account, g.Target, g.Action)
		if g.Action != ActionPrivateAccess {
			if len(denied) == 0 {
				out = append(out, g)
			}
			continue
		}
		wider := slices.DeleteFunc(covering(allows, g.Account, g.Target, g.Action), func(w Grant) bool { return w.Target == g.Target })
		g.Ports = subtractPorts(g.Ports, ports(denied))
		if len(subtractPorts(g.Ports, ports(wider))) > 0 {
			out = append(out, g)
		}
	}
	return out
}

// mergePorts sorts and joins overlapping or adjacent ranges.
func mergePorts(ps []PortRange) []PortRange {
	if len(ps) == 0 {
		return nil
	}
	ps = slices.Clone(ps)
	sort.Slice(ps, func(i, j int) bool { return ps[i].From < ps[j].From })
	out := []PortRange{ps[0]}
	for _, p := range ps[1:] {
		last := &out[len(out)-1]
		if p.From <= last.To+1 {
			last.To = max(last.To, p.To)
		} else {
			out = append(out, p)
		}
	}
	return out
}

func subtractPorts(a, b []PortRange) []PortRange {
	out := mergePorts(a)
	for _, d := range mergePorts(b) {
		var next []PortRange
		for _, p := range out {
			if d.To < p.From || d.From > p.To {
				next = append(next, p)
				continue
			}
			if p.From < d.From {
				next = append(next, PortRange{From: p.From, To: d.From - 1})
			}
			if p.To > d.To {
				next = append(next, PortRange{From: d.To + 1, To: p.To})
			}
		}
		out = next
	}
	return out
}

// machineError reports an unknown or ambiguous machine name and returns its code.
func machineError(c *collector, path string, x *index, name string) string {
	_, code := x.machine(name)
	switch code {
	case "unknown_machine":
		c.add(path, code, "machine %q is not in this workspace", name)
	case "ambiguous_machine":
		c.add(path, code, "two machines are called %q; write machine:<owner email>/%s", name, name)
	}
	return code
}

// reachTags is tags plus every well-formed tag a reach names that no machine carries yet: like a
// tag declared in Tailscale's tagOwners before any node has it, it matches nothing until a
// machine is tagged (a CI recipe's tag:ci may be created after the agent recipe that reaches it).
func reachTags(tags map[string][]string, dst []string) map[string][]string {
	out := tags
	for _, d := range dst {
		name, ok := strings.CutPrefix(d, "tag:")
		if _, known := tags[d]; !ok || known || !ValidName(name) {
			continue
		}
		if len(out) == len(tags) {
			out = maps.Clone(tags)
			if out == nil {
				out = map[string][]string{}
			}
		}
		out[d] = nil
	}
	return out
}

var configSyncBranch = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,254}$`)

// compileConfigSync checks config_sync targets (machine:*, a defined tag or who added the machine) and that the repository
// can be a name. Whether one with the name is connected is asked when somebody saves the file (checkRepositories).
func compileConfigSync(c *collector, d Document, x *index, groups, tags map[string][]string) {
	for i, r := range d.ConfigSync {
		p := pointer("/config_sync", i)
		if len(r.Dst) == 0 {
			c.add(pointer(p, "dst"), "required", "a config_sync rule needs at least one target")
		}
		for j, t := range r.Dst {
			if who, ok := strings.CutPrefix(t, addedBy); ok {
				machinesAddedBy(c, x, groups, pointer(p, "dst", j), who, false)
			} else if _, ok := tags[t]; t != "machine:*" && !ok {
				c.add(pointer(p, "dst", j), "unknown_target", "config_sync targets are machine:*, a tag defined in \"tags\", added-by:user:<email> or added-by:group:<name>, not %q", t)
			}
		}
		if u := r.Repository; strings.TrimSpace(u) == "" || len(u) > 512 || strings.ContainsFunc(u, unicode.IsControl) {
			c.add(pointer(p, "repository"), "unknown_repository", "repository is the name of a connected config sync repository, like \"acme/config\"")
		}
		if r.Branch != "" && (!configSyncBranch.MatchString(r.Branch) || strings.Contains(r.Branch, "..") || strings.HasSuffix(r.Branch, "/") || strings.HasSuffix(r.Branch, ".lock")) {
			c.add(pointer(p, "branch"), "invalid_branch", "branch is a Git branch name")
		}
	}
}

// addedByTargets are the machines of every added-by: target of the rules and config_sync, by addedByKey.
func addedByTargets(d Document, x *index, groups map[string][]string) map[string][]string {
	out := map[string][]string{}
	add := func(dst []string, deny bool) {
		for _, t := range dst {
			if who, ok := strings.CutPrefix(t, addedBy); ok {
				// Of a provider's group that is gone, a deny still knows the machines and an allow none.
				if key, ids := addedByKey(x, t), machinesAddedBy(&collector{}, x, groups, "", who, deny); len(ids) >= len(out[key]) {
					out[key] = ids
				}
			}
		}
	}
	for _, r := range d.Rules {
		_, deny := r.Actions()
		add(r.Dst, deny)
		if deny && slices.ContainsFunc(r.Dst, x.countsUnlisted) {
			out[addedBy+UnlistedGroup] = x.addedByUnlisted()
		}
	}
	for _, r := range d.ConfigSync {
		add(r.Dst, false)
	}
	return out
}
