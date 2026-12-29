package nativeprivateaccess

import (
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// networkSource is the access session source of a LAN service grant (the service) or an exit grant (the machine).
func networkSource(in Request) (kind, id string) {
	if in.ResourceKind == "machine_lan_service" {
		return "lan_service", in.ServiceID
	}
	return "exit", in.ResourceID
}

// sessionPort is the port an access session names: an exit node's names none, for the port is where the person went.
func sessionPort(sourceKind string, port int) sql.NullInt64 {
	return sql.NullInt64{Int64: int64(port), Valid: sourceKind != "exit"}
}

// serviceTargetHolds reports whether address (host:port, already shape-checked) is a target of a published service:
// a host service's own host, or an address inside a subnet service's range. Any port: the service's port list only
// decides local listeners and never limits a grant (policy decides the port). A host_port is its one TCP port (only) of that host.
func serviceTargetHolds(kind, target string, only int, protocol, address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil || target == "" {
		return false
	}
	ip, ipErr := netip.ParseAddr(host)
	switch kind {
	case wire.KindHostPort:
		return protocol == wire.TCP && port == strconv.Itoa(only) && serviceTargetHolds(wire.KindHost, target, 0, protocol, address)
	case wire.KindHost:
		if want, err := netip.ParseAddr(target); err == nil {
			return ipErr == nil && ip.Unmap() == want.Unmap()
		}
		return host == target
	case wire.KindSubnet:
		// The contract's widest ranges (IPv4 /16, IPv6 /48) hold here too, so a stored range can never stand in for
		// an exit node.
		prefix, err := netip.ParsePrefix(target)
		wide := prefix.Bits() < 16 || (prefix.Addr().Is6() && prefix.Bits() < 48)
		return err == nil && !wide && ipErr == nil && prefix.Contains(ip.Unmap())
	}
	return false
}

// deniedTargets are the targets on the machine that a deny in the policy actor comes by (team, "" for the personal
// workspace) closes on port. A deny on a host or subnet closes it through every wider route too: the subnet that holds
// it, another service on the same address, and the machine's exit node. A deny on a subnet closes every host in it, also
// one published on its own.
func deniedTargets(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, actor, team, machine string, port int) (denied []string, err error) {
	var raw []byte
	err = q.QueryRowContext(ctx, `SELECT coalesce(json_agg(DISTINCT target),'[]') FROM paperboat.service_denies($1,nullif($2,''),$3,$4) WHERE kind<>'port'`, actor, team, machine, port).Scan(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &denied)
	}
	return denied, err
}

// targetDenied reports whether address (host:port) is one of denied. A name is resolved only on the publishing machine,
// which checks the address it finds against the same targets (Current.Denied).
func targetDenied(address string, denied []string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return true
	}
	ip, ipErr := netip.ParseAddr(host)
	return slices.ContainsFunc(denied, func(target string) bool {
		return strings.EqualFold(target, host) || ipErr == nil && lanaddr.Covers(target, ip)
	})
}

// resolveNetwork authorizes a grant to a published LAN service or through an exit node, as resolveMachineService does
// for a port of the machine itself: one grant per CLI session at a time, READ COMMITTED, deadlocks replayed, and the
// authority re-read at every use (machine_service_session_allowed).
func (r *SQLResolver) resolveNetwork(ctx context.Context, in Request, refused *refusal) (Target, error) {
	release, err := r.sessions.enter(ctx, in.UserID+"\x00"+in.CLIClientSessionID)
	if err != nil {
		return Target{}, err
	}
	defer release()
	var out Target
	inserted := false // kept over a replay: what follows the commit is then still done
	err = db.RetrySerializable(ctx, func() (e error) {
		*refused = refusal{}
		out, e = r.resolveNetworkAttempt(ctx, in, &inserted, refused)
		return e
	})
	return out, err
}

func (r *SQLResolver) resolveNetworkAttempt(ctx context.Context, in Request, inserted *bool, refused *refusal) (target Target, returnErr error) {
	protocol, port, e := wire.ParseRoute(in.RouteID)
	_, targetPort, splitErr := net.SplitHostPort(in.TargetAddress)
	if e != nil || splitErr != nil || targetPort != strconv.Itoa(port) || in.Protocol != protocol || !validRequest(in) {
		return Target{}, ErrInvalid
	}
	tx, e := r.database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if e != nil {
		return Target{}, e
	}
	defer func() {
		returnErr = preserveNativeSQLTransactionCleanup(returnErr, tx.Rollback())
	}()
	var locked string
	if e := tx.QueryRowContext(ctx, `SELECT id FROM paperboat.cli_client_sessions WHERE id=$1 AND user_id=$2 FOR NO KEY UPDATE`, in.CLIClientSessionID, in.UserID).Scan(&locked); e != nil {
		return Target{}, mapResolveError(e)
	}
	sourceKind, sourceID := networkSource(in)
	var rows *sql.Rows
	var subnetHost netip.Addr
	var kind, lanAddress string // lanAddress: the host inside a subnet, which a rule may name
	if sourceKind == "lan_service" {
		var target string
		var only int
		e = tx.QueryRowContext(ctx, `SELECT kind,target,coalesce(port,0) FROM paperboat.machine_port_names WHERE id=$1 AND machine_id=$2 AND kind<>'port'`, in.ServiceID, in.ResourceID).Scan(&kind, &target, &only)
		if pureNativeRejection(e, sql.ErrNoRows) {
			return Target{}, ErrServiceNotPublished
		}
		if e != nil {
			return Target{}, e
		}
		if !serviceTargetHolds(kind, target, only, protocol, in.TargetAddress) {
			refused.reason = "policy"
			return Target{}, ErrDenied
		}
		if kind == wire.KindSubnet {
			host, _, _ := net.SplitHostPort(in.TargetAddress)
			if subnetHost, e = netip.ParseAddr(host); e != nil {
				return Target{}, ErrInvalid
			}
			lanAddress = subnetHost.Unmap().String()
		}
		if e = authorizeSDKService(ctx, tx, in, port, lanAddress); e != nil {
			if e == ErrDenied {
				refused.reason = scopeReason(ctx)
			}
			return Target{}, e
		}
		rows, e = tx.QueryContext(ctx, `SELECT source_kind,source_id,source_generation,coalesce(team_id,'') FROM paperboat.machine_lan_service_authorities($1,$2,$3,$4,nullif($5,'')) ORDER BY team_id NULLS FIRST`, in.UserID, in.ResourceID, in.ServiceID, port, lanAddress)
	} else {
		if e = auth.AuthorizeAPITokenSession(ctx, tx, in.UserID, in.CLIClientSessionID, in.ResourceID, "exit_node", 0); e != nil {
			refused.reason = refusalReason(e)
			return Target{}, sdkScopeError(e)
		}
		if e = auth.AuthorizeRecipeSession(ctx, tx, in.UserID, in.CLIClientSessionID, in.ResourceID, "exit_node", 0); e != nil {
			refused.reason = refusalReason(e)
			return Target{}, sdkScopeError(e)
		}
		rows, e = tx.QueryContext(ctx, `SELECT source_kind,source_id,source_generation,coalesce(team_id,'') FROM paperboat.machine_exit_authorities($1,$2) WHERE $3='' OR coalesce(team_id,'personal')=$3 ORDER BY team_id NULLS FIRST`, in.UserID, in.ResourceID, in.Workspace)
	}
	if e != nil {
		return Target{}, e
	}
	authority, e := pickAuthority(rows)
	if e == ErrDenied && sourceKind == "lan_service" {
		e = lanServiceDenial(ctx, tx, in.UserID, in.ResourceID, in.ServiceID, lanAddress, port)
		if e == ErrDeniedByRule && lanAddress != "" {
			// The rule closes one address of a network that a team otherwise opens to the actor: the refusal is that team's.
			var team string
			err := tx.QueryRowContext(ctx, `SELECT coalesce(team_id,'') FROM paperboat.machine_lan_service_authorities($1,$2,$3,$4) ORDER BY team_id NULLS FIRST LIMIT 1`, in.UserID, in.ResourceID, in.ServiceID, port).Scan(&team)
			if err != nil && err != sql.ErrNoRows {
				return Target{}, err
			}
			if team != "" {
				refused.workspace = "team:" + team
			}
		}
	} else if e == ErrDenied {
		e = machineservices.SSODueTx(ctx, tx, in.UserID, in.ResourceID, "", "", 0, ErrDenied)
	}
	if e != nil {
		refused.reason = refusalReason(e)
		return Target{}, e
	}
	if denied, e := deniedTargets(ctx, tx, in.UserID, authority.TeamID, in.ResourceID, port); e != nil {
		return Target{}, e
	} else if targetDenied(in.TargetAddress, denied) {
		refused.reason = "policy"
		if authority.TeamID != "" {
			refused.workspace = "team:" + authority.TeamID
		}
		return Target{}, ErrDeniedByRule
	}
	if _, token := auth.SDKSessionFromContext(ctx); token {
		scope, _ := workspace.FromContext(ctx)
		if authority.TeamID != scope.TeamID {
			refused.reason = "outside_token_scope"
			return Target{}, ErrDenied
		}
	}
	if subnetHost.IsValid() {
		if e = machineservices.UseSubnetHostTx(ctx, tx, in.ResourceID, in.ServiceID, subnetHost.Unmap(), protocol, port); e != nil {
			return Target{}, e
		}
	}
	now := r.now()
	out := Target{AccountID: in.AccountID, UserID: in.UserID, ResourceKind: in.ResourceKind, ResourceID: in.ResourceID, MachineID: in.ResourceID, RouteID: in.RouteID, Protocol: protocol, TargetScheme: protocol, TargetAddress: in.TargetAddress, PolicyGeneration: authority.Generation}
	// The machine's current announcement fences the grant to this installation and boot, as for a machine service.
	e = tx.QueryRowContext(ctx, `SELECT m.environment_id,s.installation_generation,s.boot_id,s.generation FROM paperboat.user_machines m JOIN paperboat.machine_service_snapshots s ON s.machine_id=m.id AND s.installation_generation=m.installation_generation JOIN paperboat.control_environments env ON env.id=m.environment_id AND env.owner_user_id=m.user_id AND env.desired_state='active' AND env.revoked_at IS NULL WHERE m.id=$1 AND m.online AND m.state='online' AND s.expires_at>$2 AND EXISTS(SELECT 1 FROM paperboat.cli_client_sessions c WHERE c.id=$3 AND c.user_id=$4 AND c.state='active' AND c.revoked_at IS NULL)`, in.ResourceID, now, in.CLIClientSessionID, in.UserID).Scan(&out.EnvironmentID, &out.InstallationGeneration, &out.BootID, &out.AnnouncementGeneration)
	if e != nil {
		return Target{}, mapResolveError(e)
	}
	out.ResourceGeneration = out.InstallationGeneration
	out.RouteGeneration = out.PolicyGeneration
	out.TargetGeneration = out.AnnouncementGeneration
	tokenOperation := ""
	if _, token := auth.SDKSessionFromContext(ctx); token {
		tokenOperation = in.OperationID
	}
	e = tx.QueryRowContext(ctx, `SELECT id FROM paperboat.user_machine_access_sessions WHERE user_id=$1 AND user_machine_id=$2 AND cli_client_session_id=$3 AND machine_service_port IS NOT DISTINCT FROM $4 AND machine_service_source_kind=$5 AND machine_service_source_id=$6 AND machine_service_source_generation=$7 AND team_id IS NOT DISTINCT FROM nullif($8,'') AND state='active' AND revoked_at IS NULL AND expires_at>$9 AND ($10='' OR operation_id=$10) AND machine_service_team_fence=paperboat.machine_service_team_fence(user_id,user_machine_id,machine_service_source_kind,machine_service_source_id,team_id) ORDER BY created_at DESC LIMIT 1`, in.UserID, in.ResourceID, in.CLIClientSessionID, sessionPort(sourceKind, port), sourceKind, sourceID, authority.Generation, authority.TeamID, now, tokenOperation).Scan(&out.AccessSessionID)
	if pureNativeRejection(e, sql.ErrNoRows) {
		if token, ok := auth.SDKSessionFromContext(ctx); ok {
			if err := planlimits.CheckSDKCount(ctx, func(ctx context.Context, q string, args ...any) planlimits.SDKRow {
				return tx.QueryRowContext(ctx, q, args...)
			}, in.UserID, token); err != nil {
				return Target{}, err
			}
		}
		*inserted = true
		out.AccessSessionID = "session_" + uuid.NewString()
		_, e = tx.ExecContext(ctx, `INSERT INTO paperboat.user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,expires_at,team_id,capabilities,operation_id,machine_service_port,machine_service_source_kind,machine_service_source_id,machine_service_source_generation,machine_service_team_fence) VALUES('control_plane_signed',$1,$2,$3,$4,$5,'',$6,nullif($7,''),ARRAY['private_access'],$8,$9,$10,$11,$12,paperboat.machine_service_team_fence($3,$2,$10,$11,nullif($7,'')))`, out.AccessSessionID, in.ResourceID, in.UserID, out.EnvironmentID, in.CLIClientSessionID, admission.Deadline(now, r.AdmissionLifetime), authority.TeamID, in.OperationID, sessionPort(sourceKind, port), sourceKind, sourceID, authority.Generation)
	}
	if e != nil {
		return Target{}, e
	}
	if e = tx.Commit(); e != nil {
		return Target{}, e
	}
	if *inserted {
		if e = r.announceSession(ctx, out.MachineID, authority.TeamID, in.UserID); e != nil {
			return Target{}, e
		}
	}
	return out, nil
}

// pickAuthority is machineservices.ResolveTx's choice over rows ordered personal first: the personal workspace wins,
// and more than one team is ambiguous (callers must not silently choose a tenant).
func pickAuthority(rows *sql.Rows) (out machineservices.Authority, resultErr error) {
	defer func() {
		if e := rows.Close(); e != nil && resultErr == nil {
			resultErr = e
		}
	}()
	seen := false
	for rows.Next() {
		var a machineservices.Authority
		if e := rows.Scan(&a.SourceKind, &a.SourceID, &a.Generation, &a.TeamID); e != nil {
			return machineservices.Authority{}, e
		}
		if !seen {
			out, seen = a, true
		}
		if out.TeamID != "" && a.TeamID != out.TeamID {
			return machineservices.Authority{}, ErrDenied
		}
	}
	if e := rows.Err(); e != nil {
		return machineservices.Authority{}, e
	}
	if !seen {
		return machineservices.Authority{}, ErrDenied
	}
	return out, nil
}

// lanServiceDenial names why no authority allows a LAN service grant: a service: rule of a team that has not turned
// private access on is all that stands in the way (ErrTeamPrivateAccessOff, as for machine ports), a deny covers the port
// (ErrDeniedByRule), policy lets the actor reach the service on other ports but not this one (ErrPortNotAllowed), or
// only the team's SSO sign-in is missing (teams.ErrSSORequired); else ErrDenied. lanAddress is the host inside a subnet.
func lanServiceDenial(ctx context.Context, tx *sql.Tx, actor, machine, service, lanAddress string, port int) error {
	var off, denied, otherPorts bool
	e := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.team_resource_bindings b JOIN paperboat.workspace_policies w ON w.team_id=b.team_id AND NOT w.allow_private_access
	 JOIN paperboat.teams t ON t.team_id=b.team_id JOIN paperboat.team_members member ON member.team_id=b.team_id AND member.account_id=$1 AND member.active
	 WHERE b.resource_kind='machine' AND b.resource_id=$2 AND b.active AND paperboat.team_machine_bound_for($1,b.team_id,$2)
	 AND NOT isempty(paperboat.service_policy_ports($1,w.id,CASE WHEN t.owner_account=$1 THEN 'owner' ELSE member.role END,$3,$2,false,nullif($5,'')))),
	 EXISTS(SELECT 1 FROM (SELECT NULL::text AS team UNION ALL SELECT b.team_id FROM paperboat.team_resource_bindings b WHERE b.resource_kind='machine' AND b.resource_id=$2 AND b.active) w
	  CROSS JOIN LATERAL paperboat.service_denies($1,w.team,$2,$4) d JOIN paperboat.machine_port_names n ON n.id=$3 AND paperboat.service_target_closes(d.kind,d.target,NULL,paperboat.service_range_kind(nullif($5,''),n.kind),coalesce(nullif($5,''),n.target),NULL)),
	 coalesce((SELECT bool_or(paperboat.service_reach_allowed($1,w.team,$3,NULL,nullif($5,''))) AND NOT bool_or(paperboat.service_reach_allowed($1,w.team,$3,$4,nullif($5,'')))
	  FROM (SELECT NULL::text AS team UNION ALL SELECT b.team_id FROM paperboat.team_resource_bindings b WHERE b.resource_kind='machine' AND b.resource_id=$2 AND b.active) w), false)`,
		actor, machine, service, port, lanAddress).Scan(&off, &denied, &otherPorts)
	switch {
	case e != nil:
		return e
	case off:
		return machineservices.ErrTeamPrivateAccessOff
	case denied:
		return ErrDeniedByRule
	case otherPorts:
		return ErrPortNotAllowed
	}
	return machineservices.SSODueTx(ctx, tx, actor, machine, service, lanAddress, port, ErrDenied)
}

// authorizeSDKService checks an API token's scope or a recipe's reach for a LAN service, as auth.AuthorizeAPITokenSession
// and auth.AuthorizeRecipeSession do for a machine (a recipe machine reaches its own machine's services unasked).
func authorizeSDKService(ctx context.Context, tx *sql.Tx, in Request, port int, lanAddress string) error {
	scope, selected := workspace.FromContext(ctx)
	if token, ok := auth.APITokenFromContext(ctx); ok {
		var allowed bool
		if !selected {
			return ErrDenied
		}
		if e := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.cli_client_sessions c JOIN paperboat.api_tokens t ON t.id=c.api_token_id
		 WHERE c.id=$1 AND c.user_id=$2 AND c.state='active' AND c.revoked_at IS NULL AND t.id=$3 AND t.account_id=$2 AND t.team_id IS NOT DISTINCT FROM nullif($4,'')
		 AND paperboat.api_token_scope_allows_service(t.id,$5,$6,nullif($7,'')))`, in.CLIClientSessionID, in.UserID, token, scope.TeamID, in.ServiceID, port, lanAddress).Scan(&allowed); e != nil {
			return e
		}
		if !allowed {
			return ErrDenied
		}
	}
	if recipe, check := auth.RecipeReachCheck(ctx, in.ResourceID); check {
		var allowed bool
		if !selected {
			return ErrDenied
		}
		if e := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.cli_client_sessions c JOIN paperboat.recipes r ON r.id=c.recipe_id
		 WHERE c.id=$1 AND c.user_id=$2 AND c.state='active' AND c.revoked_at IS NULL AND r.id=$3 AND r.account_id=$2 AND r.team_id IS NOT DISTINCT FROM nullif($4,'')
		 AND paperboat.recipe_reach_allows_service(r.id,$5,$6,nullif($7,'')))`, in.CLIClientSessionID, in.UserID, recipe, scope.TeamID, in.ServiceID, port, lanAddress).Scan(&allowed); e != nil {
			return e
		}
		if !allowed {
			return ErrDenied
		}
	}
	return nil
}

// scopeReason says which of the two limits a session without a person's full rights ran into.
func scopeReason(ctx context.Context) string {
	if _, ok := auth.APITokenFromContext(ctx); ok {
		return "outside_token_scope"
	}
	return "outside_recipe_reach"
}

func sdkScopeError(e error) error {
	if e == auth.ErrOutsideTokenScope || e == auth.ErrOutsideReach {
		return ErrDenied
	}
	return e
}

// networkCurrent is MachineServiceCurrent for a LAN service or exit grant: the session's own authority is still current
// (published, ports, policy, fences), also for this very address of a subnet, the machine's announcement fences are the
// binding's, and the binding's target is still a target of that service (or, for an exit, an address an exit may dial).
func (r *SQLResolver) networkCurrent(ctx context.Context, in Request, session string, expected Target) (Current, error) {
	protocol, port, e := wire.ParseRoute(in.RouteID)
	host, targetPort, splitErr := net.SplitHostPort(expected.TargetAddress)
	if e != nil || splitErr != nil || targetPort != strconv.Itoa(port) || !mint.ValidNativeTarget(in.ResourceKind, expected.TargetAddress) {
		return Current{}, ErrDenied
	}
	sourceKind := "exit"
	if in.ResourceKind == "machine_lan_service" {
		sourceKind = "lan_service"
	}
	lanAddress := "" // a name is no address of a subnet: serviceTargetHolds refuses it there
	if ip, e := netip.ParseAddr(host); e == nil {
		lanAddress = ip.Unmap().String()
	}
	var current, online bool
	var expiry time.Time
	var kind, target, team, published, network string
	var only int
	e = r.database.QueryRowContext(ctx, `SELECT paperboat.machine_service_session_allowed(a.id) AND (coalesce(n.kind,'')<>'subnet' OR paperboat.service_reach_allowed(a.user_id,a.team_id,n.id,a.machine_service_port,nullif($12,''))),s.expires_at,m.online,coalesce(n.kind,''),coalesce(n.target,''),coalesce(n.port,0),coalesce(a.team_id,''),coalesce(n.device_id,n.network_id,n.id,''),coalesce(n.network,'')
	 FROM paperboat.user_machine_access_sessions a JOIN paperboat.user_machines m ON m.id=a.user_machine_id JOIN paperboat.machine_service_snapshots s ON s.machine_id=m.id
	 LEFT JOIN paperboat.machine_port_names n ON a.machine_service_source_kind='lan_service' AND n.id=a.machine_service_source_id AND n.machine_id=a.user_machine_id
	 WHERE a.id=$1 AND a.user_id=$2 AND a.cli_client_session_id=$3 AND a.user_machine_id=$4 AND a.machine_service_port IS NOT DISTINCT FROM $5 AND a.machine_service_source_kind=$6 AND a.machine_service_source_generation=$7
	 AND m.environment_id=$8 AND m.installation_generation=$9 AND s.installation_generation=$9 AND s.boot_id=$10 AND s.generation>=$11`,
		session, in.UserID, in.CLIClientSessionID, in.ResourceID, sessionPort(sourceKind, port), sourceKind, expected.PolicyGeneration, expected.EnvironmentID, expected.InstallationGeneration, expected.BootID, expected.AnnouncementGeneration, lanAddress).Scan(&current, &expiry, &online, &kind, &target, &only, &team, &published, &network)
	if pureNativeRejection(e, sql.ErrNoRows) {
		return Current{}, ErrDenied
	}
	if e != nil {
		return Current{}, e
	}
	if !current || (sourceKind == "lan_service" && !serviceTargetHolds(kind, target, only, protocol, expected.TargetAddress)) || expected.ResourceID != in.ResourceID || expected.RouteID != in.RouteID || expected.ResourceGeneration != expected.InstallationGeneration || expected.RouteGeneration != expected.PolicyGeneration || expected.TargetGeneration != expected.AnnouncementGeneration || expected.Protocol != protocol || expected.TargetScheme != protocol {
		return Current{}, ErrDenied
	}
	if !online || !expiry.After(r.now()) {
		return Current{}, ErrAuthorityUnavailable
	}
	denied, e := deniedTargets(ctx, r.database, in.UserID, team, in.ResourceID, port)
	if e != nil {
		return Current{}, e
	}
	if targetDenied(expected.TargetAddress, denied) {
		return Current{}, ErrDenied
	}
	out := Current{ExpiresAt: expiry, Denied: denied}
	if sourceKind == "lan_service" {
		if kind == wire.KindHostPort {
			kind = wire.KindHost // for the machine: the grant's own target names the port
		}
		out.Service = &PublishedService{ID: published, Kind: kind, Target: target, Network: network}
	}
	return out, nil
}
