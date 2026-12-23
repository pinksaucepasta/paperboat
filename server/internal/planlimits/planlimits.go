// Package planlimits enforces the per-plan count limits (user decision 2026-10-23): machines,
// previews and tunnels together, and console browser terminals. Free and Pro limit a personal
// workspace; Teams are advertised as unlimited and only meet a hidden per-team safety ceiling.
// Only live things count, existing ones keep working when a workspace is over, and only a new
// one is refused, inside the transaction that creates it.
package planlimits

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Kind names one counted resource.
type Kind string

const (
	Machines         Kind = "machines"
	Publications     Kind = "publications"
	BrowserTerminals Kind = "browser_terminals"
	// RawTunnels are concurrent tunnels with at least one public TCP or UDP route, each counted once whatever its routes; a
	// workspace on a self-hosted edge has only SelfHostedCeiling.
	RawTunnels Kind = "raw_tunnels"
)

// Product limit kinds the billing overview reports from package limits (see limits.Limits). Used is
// filled where the overview counts it (team_members, invitations, seats) and 0 otherwise.
const (
	TeamMembers       Kind = "team_members"
	Invitations       Kind = "invitations"
	TeamsPerAccount   Kind = "teams_per_account"
	PendingInvites    Kind = "pending_invites"
	VaultMembers      Kind = "vault_members"
	Variables         Kind = "variables"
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
		return "preview_limit_reached"
	case RawTunnels:
		return "raw_tunnels_limit_reached"
	default:
		return "browser_terminal_limit_reached"
	}
}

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

// TeamCeiling is the configured team plan limit of kind (config.PlanLimits.<kind>.TeamCeiling).
func TeamCeiling(kind Kind) int { return limitFor(current.Load().limits, kind, Team) }

// ViewersPerSharedTerminal is the viewer cap of one shared terminal session.
func ViewersPerSharedTerminal() int { return current.Load().limits.ViewersPerSharedTerminal }

// Scope is the workspace a resource belongs to: a team, or the account's personal workspace.
type Scope struct{ Account, Team string }

func (s Scope) workspaceID() string {
	if s.Team != "" {
		return "team:" + s.Team
	}
	return "personal:" + s.Account
}

// Usage is one kind's count against its limit; Limit is nil for Teams (advertised unlimited) and, for
// previews and tunnels and for TCP and UDP tunnels, for a workspace on its own (self-hosted) edges.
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

// CheckTx refuses one more resource of kind when the scope's plan limit is already met. It
// takes a transaction-scoped advisory lock per workspace and kind, so concurrent creations in one
// workspace cannot each claim the last place, whatever locks the caller holds.
func CheckTx(ctx context.Context, tx *db.Tx, scope Scope, kind Kind) error {
	set := current.Load()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,$2))`, lockKey(scope, kind), lockSeed); err != nil {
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
			return checkOwnPortsTx(ctx, tx, scope, plan, set)
		}
		seats, err := paidSeatsTx(ctx, tx, scope)
		if err != nil {
			return err
		}
		limit = rawTunnelLimit(set.limits, plan, seats)
	case kind == Publications:
		// A workspace on its own edges has no plan limit here, only the internal ceiling that protects the database. Browser terminals
		// are not exempt: they always go through Paperboat's edges, so the plan's limit applies to every workspace.
		own, err := ownEdgesTx(ctx, tx, scope)
		if err != nil {
			return err
		}
		if limit = limitFor(set.limits, kind, plan); own {
			limit = set.limits.SelfHostedCeiling
		}
	default:
		limit = limitFor(set.limits, kind, plan)
	}
	override, overridden, err := OverrideTx(ctx, tx, scope.workspaceID(), kind)
	if err != nil {
		return err
	}
	limit, _ = effective(override, overridden, limit)
	used, err := countTx(ctx, tx, scope, kind)
	if err != nil {
		return err
	}
	if used >= limit {
		return &LimitError{Kind: kind, Plan: plan, Limit: limit, Used: used, BillingURL: set.billingURL}
	}
	return nil
}

// CheckRawTunnelTx admits one more public TCP or UDP route on a tunnel (or its first, on a tunnel not made yet): a tunnel that
// already has one is counted, so another uses nothing. On the workspace's own edges the ceiling on held ports always applies.
func CheckRawTunnelTx(ctx context.Context, tx *db.Tx, scope Scope, tunnelID string) error {
	own, err := ownEdgesTx(ctx, tx, scope)
	if err != nil {
		return err
	}
	if !own {
		if counted, err := hasRawRouteTx(ctx, tx, tunnelID); err != nil || counted {
			return err
		}
	}
	return CheckTx(ctx, tx, scope, RawTunnels)
}

// CheckRawTunnelBackTx admits a tunnel's public TCP and UDP ports coming back: the paused or expired tunnel runs again, or (resumes false) one
// of its disabled routes is enabled. None of these is counted, so without this check pausing makes room
// for more than the plan has. Its numbers were held all along, so the ceiling of a workspace on its own edges does not apply.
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
	set := current.Load()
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
				limit, u.Granted = effective(override, overridden, rawTunnelLimit(set.limits, plan, seats))
				u.Limit = &limit
			}
		case own && kind == Publications:
			u.SelfHosted = true
		case overridden:
			limit, _ := effective(override, overridden, 0)
			u.Limit, u.Granted = &limit, true
		case plan != Team:
			limit := limitFor(set.limits, kind, plan)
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

// checkOwnPortsTx bounds the port numbers a workspace on its own edges holds, TCP and UDP together and stopped tunnels
// included: no plan limit applies there, but a team's edges share their numbers with its members' personal workspaces.
func checkOwnPortsTx(ctx context.Context, tx *db.Tx, scope Scope, plan Plan, set *settings) error {
	var held int
	if err := tx.QueryRow(ctx, `SELECT count(DISTINCT c.port) FROM paperboat.tunnel_public_ports c JOIN paperboat.tunnels t ON t.id=c.tunnel_id
 WHERE c.released_at IS NULL AND (($2::text<>'' AND t.owner_team_id=$2) OR ($2::text='' AND t.account_id=$1 AND t.owner_team_id IS NULL))`, scope.Account, scope.Team).Scan(&held); err != nil {
		return err
	}
	if held >= set.limits.SelfHostedCeiling {
		return &LimitError{Kind: RawTunnels, Plan: plan, Limit: set.limits.SelfHostedCeiling, Used: held, BillingURL: set.billingURL}
	}
	return nil
}

// paidSeatsTx is how many seats a team pays for; 0 for a personal workspace.
func paidSeatsTx(ctx context.Context, tx *db.Tx, scope Scope) (seats int, err error) {
	if scope.Team == "" {
		return 0, nil
	}
	err = tx.QueryRow(ctx, `SELECT coalesce((SELECT quantity FROM billing_workspaces WHERE team_id=$1 AND team_paid_entitled($1)),0)`, scope.Team).Scan(&seats)
	return seats, err
}

// rawTunnelLimit is the limit of RawTunnels: per plan for a personal workspace, per paid seat (pooled) for a team. A workspace
// on its own edges has only the internal ceiling (checkOwnPortsTx).
func rawTunnelLimit(limits config.PlanLimits, plan Plan, seats int) int {
	l := limits.RawTunnels
	switch plan {
	case None:
		return limits.SelfHostedCeiling
	case Team:
		return seats * l.TeamPerSeat
	case Pro:
		return l.Pro
	}
	return l.Free
}

// Advertised is each count limit a workspace has on a product; nil is unlimited. RawTunnels is per seat for a team.
func Advertised(scope Scope, product string) map[Kind]*int {
	l, plan := current.Load().limits, planOf(scope, product)
	out := map[Kind]*int{}
	for _, kind := range []Kind{Machines, Publications, BrowserTerminals} {
		out[kind] = nil
		if plan != Team {
			out[kind] = new(limitFor(l, kind, plan))
		}
	}
	out[RawTunnels] = new(rawTunnelLimit(l, plan, 1))
	return out
}

func limitFor(l config.PlanLimits, kind Kind, plan Plan) int {
	p := l.Machines
	switch kind {
	case Publications:
		p = l.Publications
	case BrowserTerminals:
		p = l.BrowserTerminals
	}
	switch plan {
	case Pro:
		return p.Pro
	case Team, None:
		return p.TeamCeiling
	}
	return p.Free
}

// planTx is Team for a team scope, Pro while the personal workspace has a paid Pro period
// (including a renewal grace), Free otherwise; None on a server without billing.
func planTx(ctx context.Context, tx *db.Tx, scope Scope) (Plan, error) {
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

// countSQL is one kind's live count as a scalar subquery over $1 account, $2 team, $3 workspace id.
func countSQL(kind Kind) (string, error) {
	switch kind {
	case Machines:
		return `(SELECT count(*) FROM live_user_machines WHERE
 CASE WHEN $2<>'' THEN owner_team_id=$2 ELSE user_id=$1 AND owner_team_id IS NULL AND seat_state='occupied' END)`, nil
	case Publications:
		// Live only (user rule): a preview or tunnel counts while it serves from a live machine. A
		// stopped, expired or deleted one never counts, nor one whose machine is offline or revoked.
		return `((SELECT count(*) FROM preview_leases p JOIN user_machines m ON m.id=p.owner_machine_id
  WHERE p.terminal_state='active' AND p.stopped_at IS NULL AND p.lease_deadline>now()
  AND NOT EXISTS(SELECT 1 FROM preview_handovers h WHERE h.preview_id=p.id) -- made permanent: its tunnel counts
  AND m.online AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND
  CASE WHEN $2<>'' THEN p.owner_team_id=$2 ELSE p.account_id=$1 AND p.owner_team_id IS NULL END) +
 (SELECT count(*) FROM tunnels t JOIN user_machines m ON m.id=t.created_by_host_id
  WHERE t.desired_state='active' AND t.deleted_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>now())
  AND m.online AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND
  CASE WHEN $2<>'' THEN t.owner_team_id=$2 ELSE t.account_id=$1 AND t.owner_team_id IS NULL END))`, nil
	case RawTunnels:
		// Active tunnels on a live machine (the Publications liveness rule) with a public TCP or UDP route.
		return `(SELECT count(DISTINCT t.id) FROM tunnel_routes r JOIN tunnels t ON t.id=r.tunnel_id JOIN user_machines m ON m.id=t.created_by_host_id
  WHERE r.protocol IN ('tcp','udp') AND r.deleted_at IS NULL AND r.desired_state='active'
  AND t.desired_state='active' AND t.deleted_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>now())
  AND m.online AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND
  CASE WHEN $2<>'' THEN t.owner_team_id=$2 ELSE t.account_id=$1 AND t.owner_team_id IS NULL END)`, nil
	case BrowserTerminals:
		// Open console terminals: distinct terminal sessions with a live edge admission, so a
		// reconnect or a shared terminal's viewers never count twice.
		// Attached right now: the edge's control connection renews attached_until and ends it on close.
		return `(SELECT count(DISTINCT resource_id) FROM native_usage_authorities WHERE workspace_id=$3
 AND resource_kind='terminal' AND edge_node_id IS NOT NULL AND coalesce(attached_until,expires_at)>now())`, nil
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
