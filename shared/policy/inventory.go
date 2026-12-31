package policy

import (
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

// Inventory is what a policy is compiled against: the workspace's current members, machines,
// tunnels, API tokens and recipes. The server builds it inside the transaction that saves or
// recompiles the policy.
type Inventory struct {
	// Team is false for a personal workspace (one member, the owner).
	Team bool
	// TeamID is the env:team target's ID in a team workspace.
	TeamID  string
	Members []Member
	// Left are the people who left the team and added machines it still has. Only an added-by: target names them: they are
	// nobody's subject, and get nothing back by joining again.
	Left     []Member
	Machines []Machine
	// Apps are a personal workspace's signed-in apps (ID, Alias). An app hosts nothing: no rule, owner default or
	// access change is about one, and only "tags" may name it.
	Apps      []Machine
	Resources []Resource
	// Services are the published services (one name on one machine) of the workspace's machines.
	Services []Service
	// Repositories are the config sync repositories the workspace connected.
	Repositories []Repository
	// ProviderGroups are the groups of the team's identity provider, and those the stored file still names after they are gone.
	// Accounts and Left are filled in for the groups that the files in question name (ProviderGroupIDs).
	ProviderGroups []ProviderGroup
	// Unlisted are the people whose groups the provider left out at sign-in. A rule that denies something about a group named at
	// sign-in is about them too; one that allows is not.
	Unlisted []string
	// UnlistedLeft are those who left the team meanwhile (ProviderGroup.Left).
	UnlistedLeft []string
	// Domains are the team's verified domains, in lowercase.
	Domains []string
	// KeepsGroups: the file is not one somebody writes, so a group that is gone does not refuse it (checkProviderGroups).
	KeepsGroups bool
	// Tokens are the workspace's API tokens that have a scope; an unscoped token acts as its
	// creator and needs no entry.
	Tokens []Token
	// Recipes are the workspace's recipes whose reach a question is asked under.
	Recipes []Recipe
}

type Member struct {
	AccountID string
	Email     string
	// Name is for people to read; no decision uses it.
	Name string
	// Role is owner, admin or member.
	Role string
}

type Machine struct {
	ID    string
	Alias string
	// PersonalOwner is the account that owns a personal machine; empty for a team-owned one.
	PersonalOwner string
	// AddedBy is the account that added the machine, also of a team-owned one.
	AddedBy string
	// Off lists the actions the machine's own personal policy turns off there for everyone, read in a
	// team workspace (the server's machine_policy_denies); a personal workspace sees its own denies.
	Off []string
	// OwnerOff lists those it turns off for PersonalOwner, whom it can also name by role, group or account.
	OwnerOff []string
}

// off is whether the machine's own personal policy turns action off for account.
func (m Machine) off(account, action string) bool {
	return slices.Contains(m.Off, action) || m.PersonalOwner != "" && account == m.PersonalOwner && slices.Contains(m.OwnerOff, action)
}

// Resource is a tunnel, the target of inspect and replay.
type Resource struct {
	ID        string
	Name      string
	MachineID string
	Owner     string
}

// Service is a published service: a name on a machine for one of its ports (kind port), for a LAN host or range
// reached through it (kind host or subnet) or for one port of such a host (kind host_port, named <name>.<host> under a published one). It is the target of service: rules.
type Service struct {
	ID        string
	Name      string
	MachineID string
	Kind      string // port, host, subnet or host_port
	Port      int    // kind port: the machine's port it names; host_port: the host's
	Target    string // all others: the address, DNS name or range
	// Gone: unpublished, but a stored deny names it. The deny goes on holding for its port or target, which is its name in
	// the file from then on (service:<machine>/192.168.1.5), so that publishing it again is no way around the deny.
	Gone bool
	// Publisher is the account that published it; it may reach its own host and subnet services (owner default).
	Publisher string
}

// goneName is what a rule calls a service that is no longer published. No service can have this name.
func (s Service) goneName() string {
	switch s.Kind {
	case "port":
		return strconv.Itoa(s.Port)
	case "host_port":
		return net.JoinHostPort(s.Target, strconv.Itoa(s.Port))
	}
	return s.Target
}

// closes reports whether a deny on s closes o too: the same port or target under another name, or a host or
// range in s's range. One on a host_port closes that port alone (sameTargetDenies).
func (s Service) closes(o Service) bool {
	if s.Kind == "port" || o.Kind == "port" {
		return s.Kind == o.Kind && s.Port == o.Port
	}
	if s.Kind != "subnet" && o.Kind == "subnet" {
		return false // the rest of the range stays open; the host itself is refused where it is reached
	}
	if strings.EqualFold(s.Target, o.Target) {
		return true
	}
	if inner, err := netip.ParsePrefix(o.Target); err == nil {
		outer, err := netip.ParsePrefix(s.Target)
		return err == nil && outer.Bits() <= inner.Bits() && outer.Contains(inner.Addr())
	}
	ip, err := netip.ParseAddr(o.Target)
	return err == nil && lanaddr.Covers(s.Target, ip)
}

// within is what an address or range (Target.Range) of the network s is, to compare with other services; "" is s itself.
func (s Service) within(r string) Service {
	if r != "" {
		s.Kind, s.Target = "host", r
		if strings.Contains(r, "/") {
			s.Kind = "subnet"
		}
	}
	return s
}

// rangeHolds reports whether every address of inner is in outer; both are Target.Range, and an inner "" is the whole network.
func rangeHolds(outer, inner string) bool {
	return inner != "" && Service{}.within(outer).closes(Service{}.within(inner))
}

// rangeProblem says why a rule cannot name r inside s, "" when it can.
func (s Service) rangeProblem(r string) string {
	if s.Kind != "subnet" {
		return "only a Network has addresses to name; name this " + map[string]string{"host": "Device", "port": "App", "host_port": "App"}[s.Kind] + " alone"
	}
	inner, err := netip.ParsePrefix(r)
	want := inner.Masked().String()
	if ip, ipErr := netip.ParseAddr(r); ipErr == nil {
		ip = ip.Unmap()
		inner, want, err = netip.PrefixFrom(ip, ip.BitLen()), ip.WithZone("").String(), nil
	} else if inner.IsSingleIP() {
		want = inner.Addr().String()
	}
	network, networkErr := netip.ParsePrefix(s.Target)
	switch {
	case err != nil:
		return strconv.Quote(r) + " is not an IP address or a range like 10.0.0.0/28"
	case networkErr != nil || inner.Bits() < network.Bits() || !network.Contains(inner.Addr()):
		return r + " is not inside the Network's range " + s.Target
	case r != want:
		return "write " + r + " as " + want
	}
	return ""
}

// Token is an API token with a scope. A token acts as the member who created it; its scope
// narrows that access to the listed actions on the listed targets and never widens it.
type Token struct {
	ID      string
	Creator string
	Scope   []ScopeEntry
}

// Recipe is a recipe's reach (PLAN F26): its machines act as the member who created it, and
// the reach narrows that access to the listed actions on the listed targets, never widening
// it. An empty reach reaches nothing.
type Recipe struct {
	ID      string
	Creator string
	Reach   []ScopeEntry
}

// ScopeEntry is one part of an API token's scope or one [[reach]] entry of a recipe, in the policy file's names:
// {"dst": ["tag:ci"], "allow": ["exec"]}. Ports narrow private_access as in a rule.
type ScopeEntry struct {
	Dst   []string    `json:"dst" required:"true" ref:"target" minItems:"1" doc:"The targets the entry covers: machine:<alias>, machine:*, tag:<name>, tunnel:<name>, service:<machine>/<name>, service:<machine>/<network>/<IP or range>, service:<machine>/*, service:* or env:team." examples:"[[\"tag:ci\"], [\"machine:*\"]]"`
	Allow []string    `json:"allow" required:"true" ref:"scopeAction" minItems:"1" doc:"The actions allowed on those targets; * means every machine action." examples:"[[\"exec\", \"files\"], [\"*\"]]"`
	Ports []PortRange `json:"ports,omitempty" minItems:"1" doc:"The ports the entry covers, only when allow is exactly [\"private_access\"]." examples:"[[5432, \"8000-8100\"]]"`
}

// Limits bound a policy. The values come from the server configuration (one place, the same
// for every plan); a zero field means that check is off.
type Limits struct {
	MaxBytes          int
	MaxRules          int
	MaxTags           int
	MaxGroups         int
	MaxEntriesPerList int
	MaxTests          int
}

var nameExpression = lazyre.New(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// ValidName reports whether s is a valid tag or group name (the part after the prefix):
// lowercase letters, digits, '.', '_' and '-', up to 63 characters.
func ValidName(s string) bool { return nameExpression.MatchString(s) }

// Target is what an access question is about.
type Target struct {
	Kind string `json:"kind"` // machine, tunnel, service or env
	ID   string `json:"id"`
	// Range narrows a service target to one address or range of a network ("192.168.1.50", "192.168.1.0/28"): the rule is
	// about those addresses, whichever device holds them.
	Range string `json:"range,omitempty"`
}

// index is the inventory keyed by the names a policy file uses.
type index struct {
	inv          Inventory
	byEmail      map[string]Member
	byAccount    map[string]Member
	left         map[string]Member    // Inventory.Left by "user:<email>" and by "user:#<account>"
	byName       map[string][]Machine // alias and owner-email/alias
	byMachineID  map[string]Machine
	apps         map[string]Machine   // by ID
	appNames     map[string][]Machine // by name
	resources    map[string]Resource  // "tunnel:<name>"
	resourceIDs  map[string]Resource  // by ID
	byMachineSvc map[string][]Service // services by machine ID
	serviceIDs   map[string]Service
	gone         map[string]Service // unpublished services a deny still names, by "<machine>/<goneName>"

	repositories    []Repository // connected ones, and their names in the same order
	repositoryNames []string
}

func newIndex(inv Inventory) *index {
	x := &index{inv: inv, byEmail: map[string]Member{}, byAccount: map[string]Member{}, left: map[string]Member{}, byName: map[string][]Machine{},
		byMachineID: map[string]Machine{}, resources: map[string]Resource{}, resourceIDs: map[string]Resource{},
		byMachineSvc: map[string][]Service{}, serviceIDs: map[string]Service{}, gone: map[string]Service{},
		apps: map[string]Machine{}, appNames: map[string][]Machine{}}
	for _, m := range inv.Members {
		x.byEmail[strings.ToLower(m.Email)] = m
		x.byAccount[m.AccountID] = m
	}
	for _, m := range inv.Left {
		x.left["user:"+strings.ToLower(m.Email)], x.left["user:#"+m.AccountID] = m, m
	}
	for _, m := range inv.Machines {
		x.byMachineID[m.ID] = m
	}
	for _, m := range inv.Machines {
		x.byName[m.Alias] = append(x.byName[m.Alias], m)
		if q := x.qualified(m); q != "" {
			x.byName[q] = append(x.byName[q], m)
		}
	}
	for _, r := range inv.Repositories {
		if !r.Gone {
			x.repositories, x.repositoryNames = append(x.repositories, r), append(x.repositoryNames, r.Name)
		}
	}
	for _, a := range inv.Apps {
		x.apps[a.ID] = a
		x.appNames[a.Alias] = append(x.appNames[a.Alias], a)
	}
	for _, r := range inv.Resources {
		x.resources["tunnel:"+r.Name] = r
		x.resourceIDs[r.ID] = r
	}
	for _, s := range inv.Services {
		x.byMachineSvc[s.MachineID] = append(x.byMachineSvc[s.MachineID], s)
		x.serviceIDs[s.ID] = s
		if s.Gone {
			x.gone[x.machineName(x.byMachineID[s.MachineID])+"/"+s.goneName()] = s
		}
	}
	return x
}

func (x *index) userLabel(account string) string {
	if m, ok := x.byAccount[account]; ok {
		return "user:" + strings.ToLower(m.Email)
	}
	return "account:" + account
}

func (x *index) targetLabel(t Target) string {
	switch t.Kind {
	case "machine":
		if m, ok := x.byMachineID[t.ID]; ok {
			return "machine:" + x.machineName(m)
		}
	case "tunnel":
		if r, ok := x.resourceIDs[t.ID]; ok {
			return "tunnel:" + r.Name
		}
	case "service":
		if s, ok := x.serviceIDs[t.ID]; ok {
			name := s.Name
			if s.Gone {
				name = s.goneName()
			}
			if t.Range != "" {
				name += "/" + t.Range
			}
			return "service:" + x.machineName(x.byMachineID[s.MachineID]) + "/" + name
		}
	case "env":
		return "env:team"
	}
	return t.Kind + ":" + t.ID
}

// user resolves "user:<email>" to an account ID.
func (x *index) user(s string) (string, bool) {
	email, ok := strings.CutPrefix(s, "user:")
	if !ok {
		return "", false
	}
	m, ok := x.byEmail[strings.ToLower(email)]
	return m.AccountID, ok
}

// adder is user for who added a machine, who may have left the team since.
func (x *index) adder(s string) (string, bool) {
	if a, ok := x.user(s); ok {
		return a, true
	}
	m, ok := x.left[strings.ToLower(s)]
	return m.AccountID, ok && !strings.HasPrefix(s, "user:#")
}

// target resolves a single dst ("machine:db1", "tunnel:<name>", "env:team").
func (x *index) target(s string) (Target, bool) {
	kind, name, _ := strings.Cut(s, ":")
	switch kind {
	case "machine":
		m, code := x.machine(name)
		return Target{Kind: "machine", ID: m.ID}, code == ""
	case "tunnel":
		r, ok := x.resources[s]
		return Target{Kind: kind, ID: r.ID}, ok
	case "service":
		ss, within, machine, code := x.serviceTarget(name)
		if code != "" || len(ss) != 1 || name == "*" || strings.HasSuffix(name, "/*") || machine == "" || within != "" && ss[0].rangeProblem(within) != "" {
			return Target{}, false
		}
		return Target{Kind: "service", ID: ss[0].ID, Range: within}, true
	case "env":
		return Target{Kind: "env", ID: x.inv.TeamID}, name == "team" && x.inv.Team
	}
	return Target{}, false
}

// serviceTarget is services for a target that may go on, after one service's name, with what is named inside it: an IP
// ("db1/lan/10.0.0.5") or a range ("db1/lan/10.0.0.0/28"). within is that part, not checked yet (Service.rangeProblem).
func (x *index) serviceTarget(name string) (out []Service, within, machine, code string) {
	out, machine, code = x.services(name)
	if code != "unknown_machine" {
		return out, "", machine, code
	}
	cut := len(name)
	for range 2 { // a range holds one '/' itself
		if cut = strings.LastIndexByte(name[:cut], '/'); cut <= 0 {
			break
		}
		head, tail := name[:cut], name[cut+1:]
		_, ipErr := netip.ParseAddr(tail)
		_, rangeErr := netip.ParsePrefix(tail)
		in, m, c := x.services(head)
		if c != "" && (c == "invalid_target" || ipErr != nil && rangeErr != nil) {
			continue
		}
		if head == "*" || strings.HasSuffix(head, "/*") {
			return nil, "", m, "invalid_target"
		}
		return in, tail, m, c
	}
	return out, "", machine, code
}

// services resolves a service target after "service:": "*" (every service), "<machine>/*" (the machine's services)
// or "<machine>/<name>". The machine name may itself hold a '/' (owner email/alias), so the service name is after the
// last one. machine is the machine part as written; code is "" or the error code (invalid_target, unknown_service or
// a machine's code).
func (x *index) services(name string) (out []Service, machine, code string) {
	if name == "*" {
		return slices.DeleteFunc(slices.Clone(x.inv.Services), func(s Service) bool { return s.Gone }), "", ""
	}
	if s, ok := x.gone[name]; ok {
		return []Service{s}, x.machineName(x.byMachineID[s.MachineID]), ""
	}
	i := strings.LastIndex(name, "/")
	if i <= 0 || i == len(name)-1 {
		return nil, "", "invalid_target"
	}
	machine, svc := name[:i], name[i+1:]
	m, code := x.machine(machine)
	if code != "" {
		return nil, machine, code
	}
	for _, s := range x.byMachineSvc[m.ID] {
		if !s.Gone && (svc == "*" || s.Name == svc) {
			out = append(out, s)
		}
	}
	if svc != "*" && len(out) == 0 {
		return nil, machine, "unknown_service"
	}
	return out, machine, ""
}

// qualified is "<owner email>/<alias>" for a personal machine whose owner is a member: the
// policy name of a shared machine whose alias another machine of the team also uses (aliases
// are unique per owner, not per team).
func (x *index) qualified(m Machine) string {
	if o, ok := x.byAccount[m.PersonalOwner]; ok && m.PersonalOwner != "" {
		return strings.ToLower(o.Email) + "/" + m.Alias
	}
	return ""
}

// machineName is the alias, except for a personal machine whose alias another machine of the
// workspace also has: that one is "<owner email>/<alias>". A team-owned machine (team aliases
// are unique) always keeps its plain alias.
func (x *index) machineName(m Machine) string {
	if len(x.byName[m.Alias]) > 1 {
		if q := x.qualified(m); q != "" {
			return q
		}
	}
	return m.Alias
}

// machine resolves a machine name (after "machine:"); code is "" or the error code.
func (x *index) machine(name string) (Machine, string) {
	if a, b, ok := strings.Cut(name, "/"); ok {
		name = strings.ToLower(a) + "/" + b
	}
	ms := x.byName[name]
	if len(ms) > 1 {
		var team []Machine
		for _, m := range ms {
			if m.PersonalOwner == "" {
				team = append(team, m)
			}
		}
		if len(team) == 1 {
			ms = team
		}
	}
	switch {
	case len(ms) == 0:
		return Machine{}, "unknown_machine"
	case len(ms) > 1:
		return Machine{}, "ambiguous_machine"
	}
	return ms[0], ""
}

// tagged resolves a name in "tags": a machine, else an app by its ID or its name.
func (x *index) tagged(name string) (Machine, string) {
	m, code := x.machine(name)
	if code != "unknown_machine" {
		return m, code
	}
	if a, ok := x.apps[name]; ok {
		return a, ""
	}
	switch apps := x.appNames[name]; len(apps) {
	case 0:
		return m, code
	case 1:
		return apps[0], ""
	}
	return Machine{}, "ambiguous_app"
}

// appName is the policy-file name of an app: its name, or its ID when a machine or another app is called that.
func (x *index) appName(a Machine) string {
	if m, code := x.tagged(a.Alias); code == "" && m.ID == a.ID && a.Alias != "*" && !strings.HasPrefix(a.Alias, "#") {
		return a.Alias
	}
	return a.ID
}

// MachineName is the policy-file name of a machine ("db1", or "ana@example.test/laptop" when
// two machines of the workspace are called laptop) or of an app (appName).
func (inv Inventory) MachineName(id string) string {
	x := newIndex(inv)
	if a, ok := x.apps[id]; ok {
		return x.appName(a)
	}
	return x.machineName(x.byMachineID[id])
}

// MachineNames is MachineName for every machine of the inventory, by ID. It builds the index once:
// MachineName in a loop rebuilt it per machine, quadratic in the workspace (17 s per team read at
// 1000 machines).
func (inv Inventory) MachineNames() map[string]string {
	x := newIndex(inv)
	out := make(map[string]string, len(inv.Machines))
	for _, m := range inv.Machines {
		out[m.ID] = x.machineName(m)
	}
	return out
}
