// Package limits is the one place that holds Paperboat's product limits: the ceilings a user can
// reach and is told about. Every server check site reads its value from here (For or ForPlan), and
// the billing overview reports them to the cli and console (GET /v1/billing/workspaces, "limits").
//
// A PlanSet is what an admin can change in the admin panel. The values here only start it: the hosted server keeps it in
// the database (server/ee/billing, plans.go) and gives every process the current one through Apply.
//
// Safety bounds (protocol sizes, DoS guards, retention, rate limits that protect the service rather
// than define a plan) are not product limits and stay at their sites; README.md lists each one.
package limits

import (
	"math"
	"sync"

	"github.com/pinksaucepasta/paperboat/shared/clientcaps"
	"github.com/pinksaucepasta/paperboat/shared/edgelimits"
)

// TB is the part of testing.TB SetForTest needs (no testing import in production code).
type TB interface {
	Helper()
	Cleanup(func())
}

// Plan is a billing plan, as planlimits.Plan names it (free, pro, team).
type Plan string

const (
	Free Plan = "free"
	Pro  Plan = "pro"
	Team Plan = "team"
)

// Range is an inclusive [Min, Max] count.
type Range struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// PlanSet is what a plan includes. Counts refuse only a new one: what exists keeps working when a limit gets lower.
type PlanSet struct {
	// TrafficBytes is the public traffic a month through our edges and relays together; for a team, for each seat, shared.
	TrafficBytes int64 `json:"traffic_bytes"`
	// A team's machines, publications (tunnels) and browser terminals are safety ceilings: teams are advertised as unlimited.
	Machines         int `json:"machines"`
	Publications     int `json:"publications"`
	BrowserTerminals int `json:"browser_terminals"`
	// RawTunnels (tunnels with public TCP or UDP) is per personal workspace on free/pro and per paid seat (pooled) on team.
	RawTunnels               int `json:"raw_tunnels"`
	ViewersPerSharedTerminal int `json:"viewers_per_shared_terminal"`
	// RelayMbit is one account's speed through our relays, SlowMbit a workspace's speed once its traffic is used up.
	RelayMbit float64 `json:"relay_mbit"`
	SlowMbit  float64 `json:"slow_mbit"`
}

// SlowBytesPerSecond is SlowMbit as the edges count it.
func (s PlanSet) SlowBytesPerSecond() int64 { return int64(math.Round(s.SlowMbit * 125_000)) }

// Valid refuses what would break a customer or overflow a sum: nothing is unlimited, and no traffic at all is a choice.
func (s PlanSet) Valid() bool {
	count := func(n, least int) bool { return n >= least && n <= 1_000_000 }
	return s.TrafficBytes >= 0 && s.TrafficBytes <= 100_000_000_000_000 &&
		count(s.Machines, 1) && count(s.Publications, 1) && count(s.BrowserTerminals, 1) && count(s.RawTunnels, 0) && count(s.ViewersPerSharedTerminal, 1) &&
		s.SlowMbit >= 0.01 && s.RelayMbit >= s.SlowMbit && s.RelayMbit <= 100_000
}

// AtLeast says that s includes everything o does, or more.
func (s PlanSet) AtLeast(o PlanSet) bool {
	return s.TrafficBytes >= o.TrafficBytes && s.Machines >= o.Machines && s.Publications >= o.Publications && s.BrowserTerminals >= o.BrowserTerminals &&
		s.RawTunnels >= o.RawTunnels && s.ViewersPerSharedTerminal >= o.ViewersPerSharedTerminal && s.RelayMbit >= o.RelayMbit && s.SlowMbit >= o.SlowMbit
}

// Limits are one plan's product limits. A zero team limit means the plan has no teams of its own
// (free and pro): a personal workspace has no members, invitations or seats.
type Limits struct {
	PlanSet

	// Teams.
	TeamMembers       int   `json:"team_members"`
	Invitations       int   `json:"invitations"`
	Seats             Range `json:"seats"`
	TeamsPerAccount   int   `json:"teams_per_account"`
	PendingInvites    int   `json:"pending_invites"`    // team inbox deliveries waiting for one recipient
	VaultMembers      int   `json:"vault_members"`      // members one team ENV vault operation carries
	VaultRotate       int   `json:"vault_rotate"`       // members one team ENV vault rotation re-wraps
	Variables         int   `json:"variables"`          // live ENV variables in one place (personal, one machine, one team)
	ActiveCredentials int   `json:"active_credentials"` // live inspector access credentials per capture

	// Workspace objects.
	Favorites                 int `json:"favorites"`
	IPRuleEntries             int `json:"ip_rule_entries"`        // per allow list and per deny list
	AccessKeysPerTunnel       int `json:"access_keys_per_tunnel"` // access keys of one web tunnel
	DomainsPerTemporaryTunnel int `json:"domains_per_temporary_tunnel"`
	MachinesPerService        int `json:"machines_per_service"`
	ServiceBrowserPolicies    int `json:"service_browser_policies"`
	PortNames                 int `json:"port_names"`
}

func defaults(p Plan) Limits {
	l := Limits{
		TeamsPerAccount:           128,
		PendingInvites:            128,
		VaultMembers:              10000, // the team member limit (user rule)
		VaultRotate:               10000,
		Variables:                 128,
		ActiveCredentials:         128,
		Favorites:                 5,
		IPRuleEntries:             256,
		AccessKeysPerTunnel:       10,
		DomainsPerTemporaryTunnel: 8,
		MachinesPerService:        128,
		ServiceBrowserPolicies:    32,
		PortNames:                 512,
	}
	switch p {
	case Free:
		l.PlanSet = PlanSet{TrafficBytes: 5_000_000_000, Machines: 100, Publications: 10, BrowserTerminals: 10, RawTunnels: 0, ViewersPerSharedTerminal: 50, RelayMbit: 10, SlowMbit: 0.512}
	case Pro:
		l.PlanSet = PlanSet{TrafficBytes: 100_000_000_000, Machines: 1000, Publications: 100, BrowserTerminals: 100, RawTunnels: 10, ViewersPerSharedTerminal: 50, RelayMbit: 100, SlowMbit: 1}
	case Team:
		l.PlanSet = PlanSet{TrafficBytes: 100_000_000_000, Machines: 10000, Publications: 10000, BrowserTerminals: 1000, RawTunnels: 10, ViewersPerSharedTerminal: 50, RelayMbit: 100, SlowMbit: 1}
		l.TeamMembers, l.Invitations, l.Seats = 10000, 10000, Range{Min: 1, Max: 10000}
	}
	return l
}

var (
	mu      sync.RWMutex
	current = map[Plan]Limits{Free: defaults(Free), Pro: defaults(Pro), Team: defaults(Team)}
)

// ForPlan returns plan's limits; an unknown plan gets free's.
func ForPlan(p Plan) Limits {
	mu.RLock()
	defer mu.RUnlock()
	if l, ok := current[p]; ok {
		return l
	}
	return current[Free]
}

// Apply makes sets the plans' current ones in this process.
func Apply(sets map[Plan]PlanSet) {
	mu.Lock()
	defer mu.Unlock()
	for plan, set := range sets {
		l := current[plan]
		l.PlanSet = set
		current[plan] = l
	}
}

// Teams returns the team plan's limits: every team-scoped check (members, invitations, seats,
// vault, inbox) runs on a team workspace, and a team workspace is always on the team plan.
func Teams() Limits { return ForPlan(Team) }

// Default returns the built-in limits of plan, ignoring any test override.
func Default(p Plan) Limits { return defaults(p) }

// Client-enforced caps (phase B): the server owns them here and sends them to clients at
// clientcaps.Path; edge pacing goes to every edge in the heartbeat answer (EdgeIngress).
var (
	clientMu sync.RWMutex
	client   = clientcaps.Default()
)

// Client returns the caps clients enforce locally (host runtime, recipe, tunnel route, list paging).
func Client() clientcaps.Caps {
	clientMu.RLock()
	defer clientMu.RUnlock()
	return client
}

// EdgeIngress is the free-tier edge pacing (request and byte rates) every Paperboat edge is sent;
// config.EdgeIngressLimits remains the self-hosted override layer.
func EdgeIngress() edgelimits.IngressLimits { return edgelimits.Default() }

// SetForTest changes plan's limits for the rest of t and restores them on cleanup. Tests that call it
// must not run in parallel with other tests that read the same limit.
func SetForTest(t TB, p Plan, change func(*Limits)) {
	t.Helper()
	mu.Lock()
	before := current[p]
	l := before
	change(&l)
	current[p] = l
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		current[p] = before
		mu.Unlock()
	})
}

// SetClientForTest changes the client caps for the rest of t.
func SetClientForTest(t TB, change func(*clientcaps.Caps)) {
	t.Helper()
	clientMu.Lock()
	before := client
	change(&client)
	clientMu.Unlock()
	t.Cleanup(func() {
		clientMu.Lock()
		client = before
		clientMu.Unlock()
	})
}
