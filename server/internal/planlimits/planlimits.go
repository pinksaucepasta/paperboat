// Package planlimits enforces the per-plan count limits (user decision 2026-10-23): machines,
// tunnels, and console browser terminals. Free and Pro limit a personal
// workspace; Teams are advertised as unlimited and only meet a hidden per-team safety ceiling.
// Only live things count, existing ones keep working when a workspace is over, and only a new
// one is refused, inside the transaction that creates it. The one exception is a personal workspace whose Pro ends: its
// tunnels are made to fit Free (tunnels.go, server/ee/billing/tunnel_limits.go).
package planlimits

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

// Kind names one counted resource.
type Kind string

const (
	Machines         Kind = "machines"
	Publications     Kind = "publications"
	BrowserTerminals Kind = "browser_terminals"
	// RawTunnels are concurrent tunnels with at least one public TCP or UDP route, each counted once whatever its routes.
	RawTunnels Kind = "raw_tunnels"
	// Names are the names on the global tunnel domain that the workspace's tunnels hold, running or paused: at most
	// twice the tunnels it may run.
	Names Kind = "tunnel_names"
)

// Product limit kinds the billing overview reports from package limits (see limits.Limits). Used is
// filled where the overview counts it (team_members, invitations, seats) and 0 otherwise.
const (
	TeamMembers       Kind = "team_members"
	Invitations       Kind = "invitations"
	TeamsPerAccount   Kind = "teams_per_account"
	PendingInvites    Kind = "pending_invites"
	VaultMembers      Kind = "vault_members"
	ActiveCredentials Kind = "active_credentials"
	VaultRotate       Kind = "vault_rotate"
)

// Plan is the plan a workspace's limits come from (see also None).
type Plan string

const (
	Free Plan = "free"
	Pro  Plan = "pro"
	Team Plan = "team"
)

// ErrLimitReached matches every LimitError.
var ErrLimitReached = errors.New("plan limit reached")

// LimitError refuses a new resource past its plan's limit.
type LimitError struct {
	Kind  Kind
	Plan  Plan
	Limit int
	Used  int
	// BillingURL is the console page to upgrade from; empty without a console origin.
	BillingURL string
}

func (e *LimitError) Error() string {
	if e.Plan == None {
		return fmt.Sprintf("this server allows %d %s per workspace", e.Limit, e.Kind)
	}
	return fmt.Sprintf("%s plan allows %d %s", e.Plan, e.Limit, e.Kind)
}
func (e *LimitError) Unwrap() error { return ErrLimitReached }

// Code is the typed API error code for the refused kind.
func (e *LimitError) Code() string {
	switch e.Kind {
	case Machines:
		return "machine_limit_reached"
	case Publications:
		return "tunnel_limit_reached"
	case RawTunnels:
		return "raw_tunnels_limit_reached"
	case Names:
		return "tunnel_names_limit_reached"
	default:
		return "browser_terminal_limit_reached"
	}
}

// settings are what the deployment configures; the plans' own limits are package limits'.
type settings struct {
	limits     config.PlanLimits
	billingURL string
}

var current atomic.Pointer[settings]

func init() { current.Store(&settings{limits: config.Default().Billing.Limits}) }

// Configure sets the deployment's limits and the console Billing page named in refusals.
func Configure(limits config.PlanLimits, billingURL string) {
	if limits.NoPlans {
		billingURL = "" // nothing to buy
	}
	current.Store(&settings{limits: limits, billingURL: billingURL})
}

// BillingURL is the console Billing page to upgrade from ("" when not configured).
func BillingURL() string { return current.Load().billingURL }

// TeamCeiling is a team's safety ceiling of kind.
func TeamCeiling(kind Kind) int { return limitFor(kind, Team) }

// Scope is the workspace a resource belongs to: a team, or the account's personal workspace.
type Scope struct{ Account, Team string }

func (s Scope) workspaceID() string {
	if s.Team != "" {
		return "team:" + s.Team
	}
	return "personal:" + s.Account
}

// Usage is one kind's count against its limit; Limit is nil for Teams (advertised unlimited) and, for
// tunnels and for TCP and UDP tunnels, for a workspace on its own (self-hosted) edges.
type Usage struct {
	Used  int  `json:"used"`
	Limit *int `json:"limit"`
	// Min is a range's lower bound (seats); Limit is then its upper bound.
	Min *int `json:"min,omitempty"`
	// SelfHosted says the kind is not limited because the workspace runs its own edges (Limit is nil).
	SelfHosted bool `json:"self_hosted,omitempty"`
	// Granted says the limit is an operator's override, not the plan's.
	Granted bool `json:"granted,omitempty"`
}

// lockSeed and lockKey name the one lock per workspace and kind (hashtextextended(lockKey, lockSeed)).
const lockSeed = 7311

func lockKey(scope Scope, kind Kind) string { return scope.workspaceID() + "/" + string(kind) }

// InTxHolding runs fn in a serializable transaction (db.InTxUnderSessionLock) that holds the workspace's kind lock
// from before its snapshot, so creations in one workspace queue instead of failing serialization: CheckTx inside fn
// takes the same lock again at once.
func InTxHolding(ctx context.Context, store *db.DB, scope Scope, kind Kind, fn func(context.Context, *db.Tx) error) error {
	return store.InTxUnderSessionLock(ctx, lockKey(scope, kind), lockSeed, fn)
}

// lockTx takes the workspace's lock of each kind until the transaction ends.
func lockTx(ctx context.Context, tx *db.Tx, scope Scope, kinds ...Kind) error {
	for _, kind := range kinds {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,$2))`, lockKey(scope, kind), lockSeed); err != nil {
			return err
		}
	}
	return nil
}

// CheckTx refuses one more resource of kind when the scope's plan limit is already met. It
// takes a transaction-scoped advisory lock per workspace and kind, so concurrent creations in one
// workspace cannot each claim the last place, whatever locks the caller holds.
func CheckTx(ctx context.Context, tx *db.Tx, scope Scope, kind Kind) error {
	return checkTx(ctx, tx, scope, kind, 1, 0)
}

// CheckNewTunnelTx is CheckTx for a new tunnel with that many addresses.
func CheckNewTunnelTx(ctx context.Context, tx *db.Tx, scope Scope, addresses int) error {
	return checkTx(ctx, tx, scope, Publications, addresses, 0)
}

// CheckNamesTx admits that many more names on the global tunnel domain.
func CheckNamesTx(ctx context.Context, tx *db.Tx, scope Scope, names int) error {
	return checkTx(ctx, tx, scope, Names, names, 0)
}

// WatchAddressesTx is called before a change that may give a tunnel another address; the function it returns, called after
// it, refuses the change when the tunnel runs and what it added is over the plan's limit.
func WatchAddressesTx(ctx context.Context, tx *db.Tx, scope Scope, tunnelID string) (check func() error, err error) {
	if err := lockTx(ctx, tx, scope, Publications); err != nil { // before every other lock of the change, as when a tunnel is made
		return nil, err
	}
	const running = `SELECT ` + tunnelWeight + ` FROM ` + countTunnels + ` AND t.id=$1`
	var before int
	err = tx.QueryRow(ctx, running, tunnelID).Scan(&before)
	if errors.Is(err, pgx.ErrNoRows) {
		return func() error { return nil }, nil // resuming it checks
	}
	return func() error {
		var after int
		if err := tx.QueryRow(ctx, running, tunnelID).Scan(&after); err != nil || after <= before {
			return err
		}
		return checkTx(ctx, tx, scope, Publications, after-before, after-before)
	}, err
}

// checkTx is CheckTx for more than one at once, of which counted are already there.
func checkTx(ctx context.Context, tx *db.Tx, scope Scope, kind Kind, more, counted int) error {
	set := current.Load()
	if err := lockTx(ctx, tx, scope, kind); err != nil {
		return err
	}
	plan, err := planTx(ctx, tx, scope)
	if err != nil {
		return err
	}
	var limit int
	switch {
	case kind == RawTunnels:
		own, err := ownEdgesTx(ctx, tx, scope)
		if err != nil {
			return err
		}
		if own {
			return nil // the region's port numbers are the only bound
		}
		seats, err := paidSeatsTx(ctx, tx, scope)
		if err != nil {
			return err
		}
		limit = rawTunnelLimit(plan, seats)
	case kind == Publications || kind == Names:
		if kind == Names && plan == None {
			return nil // a server without plans
		}
		// A workspace on its own edges has no limit here, on any plan. Browser terminals are not exempt: they always go through
		// Paperboat's edges, so the plan's limit applies to every workspace.
		own, err := ownEdgesTx(ctx, tx, scope)
		if err != nil || own {
			return err
		}
		limit = limitFor(Publications, plan)
	default:
		limit = limitFor(kind, plan)
	}
	from := kind
	if kind == Names {
		from = Publications
	}
	override, overridden, err := OverrideTx(ctx, tx, scope.workspaceID(), from)
	if err != nil {
		return err
	}
	limit, _ = effective(override, overridden, limit)
	if kind == Names {
		limit *= 2
	}
	used, err := countTx(ctx, tx, scope, kind)
	if err != nil {
		return err
	}
	if used -= counted; used+more > limit {
		return &LimitError{Kind: kind, Plan: plan, Limit: limit, Used: used, BillingURL: set.billingURL}
	}
	return nil
}

// CheckRawTunnelTx admits one more public TCP or UDP route on a tunnel (or its first, on a tunnel not made yet): a tunnel that
// already has one is counted, so another uses nothing. A workspace on its own edges has no limit.
func CheckRawTunnelTx(ctx context.Context, tx *db.Tx, scope Scope, tunnelID string) error {
	if counted, err := hasRawRouteTx(ctx, tx, tunnelID); err != nil || counted {
		return err
	}
	return CheckTx(ctx, tx, scope, RawTunnels)
}

// CheckTunnelBackTx admits a tunnel that runs again: a paused one resumed, or an expired one given a new end. Neither is counted
// until then. A refusal for its TCP or UDP ports goes first, since stopping another tunnel would not help it.
func CheckTunnelBackTx(ctx context.Context, tx *db.Tx, scope Scope, tunnelID string) error {
	if err := lockTx(ctx, tx, scope, Publications); err != nil { // before the lock of RawTunnels, as when a tunnel is made
		return err
	}
	if err := CheckRawTunnelBackTx(ctx, tx, scope, tunnelID, true); err != nil {
		return err
	}
	var weight int
	if err := tx.QueryRow(ctx, `SELECT `+tunnelWeight+` FROM tunnels t WHERE t.id=$1`, tunnelID).Scan(&weight); err != nil {
		return err
	}
	return checkTx(ctx, tx, scope, Publications, weight, 0)
}

// CheckRawTunnelBackTx admits a tunnel's public TCP and UDP ports coming back: the paused or expired tunnel runs again, or (resumes false) one
// of its disabled routes is enabled. None of these is counted, so without this check pausing makes room
// for more than the plan has.
func CheckRawTunnelBackTx(ctx context.Context, tx *db.Tx, scope Scope, tunnelID string, resumes bool) error {
	own, err := ownEdgesTx(ctx, tx, scope)
	if err != nil || own {
		return err
	}
	// Resuming adds the tunnel when it has such a route; enabling one adds it when it has no other.
	if has, err := hasRawRouteTx(ctx, tx, tunnelID); err != nil || has != resumes {
		return err
	}
	return CheckTx(ctx, tx, scope, RawTunnels)
}

// hasRawRouteTx reports whether a tunnel has an active public TCP or UDP route.
func hasRawRouteTx(ctx context.Context, tx *db.Tx, tunnelID string) (has bool, err error) {
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tunnel_routes WHERE tunnel_id=$1 AND protocol IN ('tcp','udp')
 AND deleted_at IS NULL AND desired_state='active')`, tunnelID).Scan(&has)
	return has, err
}

// CheckBrowserTerminalTx admits one console browser connection to a terminal session: one
// already open in a browser (a reconnect, or another viewer of a shared terminal) is always
// admitted; a newly opened one counts against the plan's open browser terminals.
func CheckBrowserTerminalTx(ctx context.Context, tx *db.Tx, scope Scope, terminalSessionID string) error {
	var open bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM native_usage_authorities WHERE workspace_id=$1 AND resource_kind='terminal'
 AND resource_id=$2 AND edge_node_id IS NOT NULL AND coalesce(attached_until,expires_at)>now())`, scope.workspaceID(), terminalSessionID).Scan(&open); err != nil {
		return err
	}
	if open {
		return nil
	}
	return CheckTx(ctx, tx, scope, BrowserTerminals)
}

// UsageTx reports every kind for the scope, for the billing overview.
func UsageTx(ctx context.Context, tx *db.Tx, scope Scope) (map[Kind]Usage, error) {
	overview, err := OverviewTx(ctx, tx, scope)
	return overview.Usage, err
}

// Overview is what a workspace may use and uses.
type Overview struct {
	Usage map[Kind]Usage
	// Gated says that the Free plan's browser sign-in gate applies to the workspace (paperboat.workspace_navigation_gated;
	// the resource arguments name no publication, so this is the workspace's own answer, with no placement exemption).
	// Team workspaces are never gated.
	Gated bool
	// Seats is the operator's seat override of a team, when one runs.
	Seats *int
	// SSO and SCIM are AddonsTx's answer for a team.
	SSO, SCIM bool
}

// OverviewTx reads the scope's Overview in one statement.
func OverviewTx(ctx context.Context, tx *db.Tx, scope Scope) (Overview, error) {
	kinds := []Kind{Machines, Publications, BrowserTerminals, RawTunnels}
	query := `SELECT CASE WHEN $2::text<>'' THEN '' ELSE coalesce((SELECT w.product_code FROM billing_workspaces w
 WHERE w.user_id=$1 AND w.team_id IS NULL AND billing_workspace_paid_until(w)>now()),'') END,
CASE WHEN $2::text<>'' THEN false ELSE paperboat.workspace_navigation_gated('','',$1,NULL) END,
` + ownEdgesSQL + `,
(SELECT coalesce(jsonb_object_agg(kind,amount),'{}') FROM (SELECT DISTINCT ON (kind) kind,amount FROM billing_workspace_grants
 WHERE workspace_id=$3 AND ` + runningGrant + ` ORDER BY kind,created_at DESC) g),
CASE WHEN $2::text<>'' THEN coalesce((SELECT quantity FROM billing_workspaces WHERE team_id=$2 AND team_paid_entitled($2)),0) ELSE 0 END,
CASE WHEN $2::text<>'' THEN ` + paidAddonSQL("$2") + ` ELSE '' END`
	for _, kind := range kinds {
		sub, err := countSQL(kind)
		if err != nil {
			return Overview{}, err
		}
		query += ",\n" + sub
	}
	var out Overview
	var product, addon string
	var own bool
	var overrides map[Kind]int64
	var seats int
	used := make([]int, len(kinds))
	if err := tx.QueryRow(ctx, query, scope.Account, scope.Team, scope.workspaceID()).Scan(&product, &out.Gated, &own, &overrides, &seats, &addon, &used[0], &used[1], &used[2], &used[3]); err != nil {
		return Overview{}, err
	}
	plan := planOf(scope, product)
	if scope.Team != "" {
		if override, ok := overrides[Seats]; ok {
			n := seatsOf(override)
			out.Seats = &n
		}
		out.SSO, out.SCIM = addonsOf(addon, overrides)
	}
	out.Usage = make(map[Kind]Usage, len(kinds))
	for i, kind := range kinds {
		u := Usage{Used: used[i]}
		override, overridden := overrides[kind]
		switch {
		case plan == None && !overridden: // nothing to show: the ceilings stay hidden, as a team's do
		case kind == RawTunnels:
			// Per plan, and per paid seat for a team; nil when the workspace's tunnel edge is self-hosted.
			if u.SelfHosted = own; !own {
				var limit int
				limit, u.Granted = effective(override, overridden, rawTunnelLimit(plan, seats))
				u.Limit = &limit
			}
		case own && kind == Publications:
			u.SelfHosted = true
		case overridden:
			limit, _ := effective(override, overridden, 0)
			u.Limit, u.Granted = &limit, true
		case plan != Team:
			limit := limitFor(kind, plan)
			u.Limit = &limit
		}
		out.Usage[kind] = u
	}
	return out, nil
}

const ownEdgesSQL = `paperboat.workspace_edge_mode($1,NULLIF($2,''))='self-hosted-only'`

// ownEdgesTx reports whether every edge of the workspace is self-hosted (its pool policy is self-hosted-only): what goes through its
// own edges is not Paperboat's to limit.
func ownEdgesTx(ctx context.Context, tx *db.Tx, scope Scope) (own bool, err error) {
	err = tx.QueryRow(ctx, `SELECT `+ownEdgesSQL, scope.Account, scope.Team).Scan(&own)
	return own, err
}

// paidSeatsTx is how many seats a team pays for; 0 for a personal workspace.
func paidSeatsTx(ctx context.Context, tx *db.Tx, scope Scope) (seats int, err error) {
	if scope.Team == "" {
		return 0, nil
	}
	err = tx.QueryRow(ctx, `SELECT coalesce((SELECT quantity FROM billing_workspaces WHERE team_id=$1 AND team_paid_entitled($1)),0)`, scope.Team).Scan(&seats)
	return seats, err
}

// rawTunnelLimit is the limit of RawTunnels: per plan for a personal workspace, per paid seat (pooled) for a team. On a
// server without plans it is as many as a region has port numbers.
func rawTunnelLimit(plan Plan, seats int) int {
	if plan == None {
		return edgeports.PublicTCPMax - edgeports.PublicTCPMin + 1
	}
	limit := included(plan).RawTunnels
	if plan == Team {
		return seats * limit
	}
	return limit
}

// Advertised is each count limit a workspace has on a product; nil is unlimited. RawTunnels is per seat for a team.
func Advertised(scope Scope, product string) map[Kind]*int {
	plan := planOf(scope, product)
	out := map[Kind]*int{}
	for _, kind := range []Kind{Machines, Publications, BrowserTerminals} {
		out[kind] = nil
		if plan != Team {
			out[kind] = new(limitFor(kind, plan))
		}
	}
	out[RawTunnels] = new(rawTunnelLimit(plan, 1))
	return out
}

// included is what the plan includes now.
func included(plan Plan) limits.PlanSet {
	if plan == None {
		plan = Team // the safety ceilings
	}
	return limits.ForPlan(limits.Plan(plan)).PlanSet
}

func limitFor(kind Kind, plan Plan) int {
	l := included(plan)
	switch kind {
	case Publications:
		return l.Publications
	case BrowserTerminals:
		return l.BrowserTerminals
	}
	return l.Machines
}

// planTx is Team for a team scope, Pro while the personal workspace has a paid Pro period
// (including a renewal grace), Free otherwise; None on a server without billing.
func planTx(ctx context.Context, tx queryer, scope Scope) (Plan, error) {
	if scope.Team != "" || NoPlans() {
		return planOf(scope, ""), nil
	}
	var product string
	err := tx.QueryRow(ctx, `SELECT coalesce((SELECT w.product_code FROM billing_workspaces w
 WHERE w.user_id=$1 AND w.team_id IS NULL AND billing_workspace_paid_until(w)>now()),'')`, scope.Account).Scan(&product)
	if err != nil {
		return "", err
	}
	return planOf(scope, product), nil
}

func planOf(scope Scope, product string) Plan {
	switch {
	case NoPlans():
		return None
	case scope.Team != "":
		return Team
	case strings.HasPrefix(product, "pro-"):
		return Pro
	default:
		return Free
	}
}

// What counts, as a FROM clause with its WHERE. A tunnel counts while it is on (user rule 2026-12-26): a paused, expired or
// deleted one does not, nor a temporary one whose lease ended, nor one whose machine was removed for good. Whether its machine
// is online plays no part.
const (
	// A tunnel that has not ended: it is on or paused.
	standingTunnel = `t.deleted_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>now()) AND ` + endpoints.UnlapsedTunnel + ` AND m.revoked_at IS NULL AND m.deleted_at IS NULL`
	liveTunnel     = `t.desired_state='active' AND ` + standingTunnel
	countTunnels   = `tunnels t JOIN user_machines m ON m.id=t.created_by_host_id WHERE ` + liveTunnel
	// Every address of a tunnel counts as a tunnel (user rule 2026-12-29), on the global tunnel domain and on people's own ones; a
	// wildcard is one, and paths at one address are one.
	tunnelWeight = `greatest(1,(SELECT count(*) FROM (
  SELECT coalesce(ar.match_hostname,substring(t.stable_endpoint from 9)) FROM tunnel_routes ar WHERE ar.tunnel_id=t.id AND ar.deleted_at IS NULL AND ar.match_type IN ('managed','catch_all') AND ar.protocol NOT IN ('tcp','udp')
  UNION SELECT ad.hostname FROM tunnel_domains ad WHERE ad.tunnel_id=t.id AND ad.deleted_at IS NULL) address))::int`
	countNames = `managed_hostnames n JOIN tunnels t ON n.resource_kind='tunnel' AND t.id=n.resource_id JOIN user_machines m ON m.id=t.created_by_host_id WHERE ` + standingTunnel
	// Active tunnels with a public TCP or UDP route.
	countRawTunnels = `tunnel_routes r JOIN tunnels t ON t.id=r.tunnel_id JOIN user_machines m ON m.id=t.created_by_host_id
  WHERE r.protocol IN ('tcp','udp') AND r.deleted_at IS NULL AND r.desired_state='active' AND ` + liveTunnel
	// Open console terminals: distinct terminal sessions with a live edge admission, so a reconnect or a shared terminal's viewers
	// never count twice. Attached right now: the edge's control connection renews attached_until and ends it on close.
	countTerminals = `native_usage_authorities WHERE resource_kind='terminal' AND edge_node_id IS NOT NULL AND coalesce(attached_until,expires_at)>now()`
	ownTunnel      = ` AND CASE WHEN $2<>'' THEN t.owner_team_id=$2 ELSE t.account_id=$1 AND t.owner_team_id IS NULL END`
)

// countSQL is one kind's live count as a scalar subquery over $1 account, $2 team, $3 workspace id.
func countSQL(kind Kind) (string, error) {
	switch kind {
	case Machines:
		return `(SELECT count(*) FROM live_user_machines WHERE
 CASE WHEN $2<>'' THEN owner_team_id=$2 ELSE user_id=$1 AND owner_team_id IS NULL AND seat_state='occupied' END)`, nil
	case Publications:
		return `(SELECT coalesce(sum(` + tunnelWeight + `),0)::int FROM ` + countTunnels + ownTunnel + `)`, nil
	case Names:
		return `(SELECT count(*) FROM ` + countNames + ownTunnel + `)`, nil
	case RawTunnels:
		return `(SELECT count(DISTINCT t.id) FROM ` + countRawTunnels + ownTunnel + `)`, nil
	case BrowserTerminals:
		return `(SELECT count(DISTINCT resource_id) FROM ` + countTerminals + ` AND workspace_id=$3)`, nil
	default:
		return "", fmt.Errorf("unknown plan limit kind %q", kind)
	}
}

func countTx(ctx context.Context, tx *db.Tx, scope Scope, kind Kind) (int, error) {
	query, err := countSQL(kind)
	if err != nil {
		return 0, err
	}
	var n int
	err = tx.QueryRow(ctx, `SELECT `+query+` FROM (SELECT $1::text,$2::text,$3::text) AS params`, scope.Account, scope.Team, scope.workspaceID()).Scan(&n)
	return n, err
}
