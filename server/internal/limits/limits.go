// Package limits is the one place that holds Paperboat's product limits: the ceilings a user can
// reach and is told about. Every server check site reads its value from here (For or ForPlan), and
// the billing overview reports them to the cli and console (GET /v1/billing/workspaces, "limits").
//
// Count limits that already had a self-hosted override (machines, publications, browser terminals,
// viewers, public TCP, SDK sessions, fair use) keep config.PlanLimits as the layer merged on top:
// config's defaults are built from the values here, and an operator's config still wins.
//
// Safety bounds (protocol sizes, DoS guards, retention, rate limits that protect the service rather
// than define a plan) are not product limits and stay at their sites; README.md lists each one.
package limits

import (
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

// Limits are one plan's product limits. A zero team limit means the plan has no teams of its own
// (free and pro): a personal workspace has no members, invitations or seats.
type Limits struct {
	// Plan count limits (config.PlanLimits default; config overrides).
	Machines                 int `json:"machines"`
	Publications             int `json:"publications"`
	BrowserTerminals         int `json:"browser_terminals"`
	ViewersPerSharedTerminal int `json:"viewers_per_shared_terminal"`
	// PublicTCP is per personal workspace on free/pro and per paid seat (pooled) on team.
	PublicTCP int `json:"public_tcp"`
	// PublicUDP is counted like PublicTCP, on its own.
	PublicUDP int `json:"public_udp"`

	// Teams.
	TeamMembers       int   `json:"team_members"`
	Invitations       int   `json:"invitations"`
	Seats             Range `json:"seats"`
	TeamsPerAccount   int   `json:"teams_per_account"`
	PendingInvites    int   `json:"pending_invites"`    // team inbox deliveries waiting for one recipient
	VaultMembers      int   `json:"vault_members"`      // members one team ENV vault operation carries
	VaultRotate       int   `json:"vault_rotate"`       // members one team ENV vault rotation re-wraps
	Variables         int   `json:"variables"`          // ENV names per scope manifest
	ActiveCredentials int   `json:"active_credentials"` // live inspector access credentials per capture

	// Workspace objects.
	Favorites              int `json:"favorites"`
	IPRuleEntries          int `json:"ip_rule_entries"`        // per allow list and per deny list
	AccessKeysPerTunnel    int `json:"access_keys_per_tunnel"` // access keys of one web tunnel or preview
	DomainsPerPreview      int `json:"domains_per_preview"`
	MachinesPerService     int `json:"machines_per_service"`
	ServiceBrowserPolicies int `json:"service_browser_policies"`
	PortNames              int `json:"port_names"`
}

func defaults(p Plan) Limits {
	l := Limits{
		ViewersPerSharedTerminal: 50,
		TeamsPerAccount:          128,
		PendingInvites:           128,
		VaultMembers:             10000, // the team member limit (user rule)
		VaultRotate:              10000,
		Variables:                128,
		ActiveCredentials:        128,
		Favorites:                5,
		IPRuleEntries:            256,
		AccessKeysPerTunnel:      10,
		DomainsPerPreview:        8,
		MachinesPerService:       128,
		ServiceBrowserPolicies:   32,
		PortNames:                512,
	}
	switch p {
	case Free:
		l.Machines, l.Publications, l.BrowserTerminals, l.PublicTCP, l.PublicUDP = 100, 10, 10, 0, 0
	case Pro:
		l.Machines, l.Publications, l.BrowserTerminals, l.PublicTCP, l.PublicUDP = 1000, 100, 100, 10, 10
	case Team:
		// Team machine/publication/terminal values are hidden safety ceilings (teams are advertised unlimited).
		l.Machines, l.Publications, l.BrowserTerminals, l.PublicTCP, l.PublicUDP = 10000, 10000, 1000, 10, 10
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
