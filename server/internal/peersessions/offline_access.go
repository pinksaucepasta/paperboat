package peersessions

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// maximumOfflinePeers bounds the CLI endpoints a host's document names for offline session starts (the most recently
// used sessions of every account that may start a session there), and the team hosts a member's CLI document names.
// At 32 an account's busy endpoints crowded a member's out, and its pb ssh to a team machine was refused
// (scope_rejected). 400 peers at five capabilities stay within half of peernetwork.MaxScopes; the document loops stop
// adding at the bound rather than failing (Tailscale's netmap names every peer the policy allows). Within the bound the
// host's endpoints are shared fairly between accounts (offlineAccessPeers ranks each account's own, newest first), so
// one account with hundreds of endpoints cannot take every slot from the others. A var only so a test can lower it.
var maximumOfflinePeers = 400

// offlineCapabilities maps the policy capability that decides a session (machine_capability_allowed, the same
// function online descriptors use) to the network scope capability the daemon checks.
// None is private_access: the two queries below call workspace_policy_rule_ports directly, because its wrapper
// workspace_policy_ports (which only adds the private_access switch) cost 1.5 ms a call against 0.09 ms on prod.
var offlineCapabilities = [][2]string{{"terminal", "terminal"}, {"exec", "exec"}, {"managed_ssh", "managed_ssh"}, {"files", "file_transfer"}, {"tunnel_manage", "inspector"}}

// offlineOwnerOnly lists the network capabilities a team grant never confers offline. Inspecting is decided per
// tunnel (workspace_policy_resource_allowed: its owner, or the personal machine's owner, always; others by an
// "inspect" rule that names the resource), and no machine-level policy capability stands for it, so the nearest one
// (tunnel_manage, which neither implies nor is implied by inspect) maps only for the host's own account.
var offlineOwnerOnly = []string{"inspector"}

type offlinePeer struct {
	binding      networkBinding
	certExpiry   time.Time
	capabilities []string
	generation   int64
	// ssoEnd is when the first SSO session ends of a member of a team the host is shared with (teamHosts has the member's
	// side). It ends by time, with no write: a document stored across it would name the member one renewal longer.
	ssoEnd sql.NullTime
	teams  []string // that let the member in, from teamHostPeers
}

// offlineAccessPeers compiles the session rights a host keeps while the control plane is unreachable (PLAN 3b
// offline-capable authority, F21-11): for every active CLI endpoint of the host's active owner or of an active member
// of a non-suspended team the host is shared with, the capabilities that account may start on the host now, decided
// by the functions online descriptors use (machine_capability_allowed for the owner, team_machine_capability_allowed
// per team); nothing for a host whose environment is not active. A capability that needs the control plane (none
// today; per-operation approval or step-up would) is left out. The generation is the greatest of the deciding inputs'
// versions (binding, workspace policy, membership), so the daemon sees any policy change as a new scope.
func offlineAccessPeers(ctx context.Context, tx *sql.Tx, self networkBinding, now time.Time, mesh map[string]networkBinding, meshExpiry time.Time) ([]offlinePeer, error) {
	rows, err := tx.QueryContext(ctx, `WITH host AS (
 SELECT m.id,m.user_id,m.owner_team_id FROM paperboat.user_machines m
 JOIN paperboat.users owner ON owner.id=m.user_id AND (owner.status='active' OR m.owner_team_id IS NOT NULL)
 JOIN paperboat.control_environments environment ON environment.id=m.environment_id AND environment.desired_state='active' AND environment.revoked_at IS NULL
 WHERE m.id=$1 AND m.user_id=$2 AND m.revoked_at IS NULL AND m.deleted_at IS NULL
), host_teams AS (
 -- A suspended team keeps its online sessions cut by a trigger; an offline right has none behind it, so it is left out.
 -- A personal host's owner policy decides it for every team too (a src ["*"] deny turns a service off): its version
 -- moves the members' generation, on both sides (teamHostPeers).
 SELECT b.team_id,b.generation AS binding_generation,coalesce(policy.version,1) AS policy_version,
  coalesce((SELECT o.version FROM paperboat.workspace_policies o WHERE o.owner_account=h.user_id AND h.owner_team_id IS NULL),1) AS owner_policy_version FROM host h
 JOIN paperboat.team_resource_bindings b ON b.resource_kind='machine' AND b.resource_id=h.id AND b.active
 JOIN paperboat.teams t ON t.team_id=b.team_id AND NOT t.suspended AND t.deleted_at IS NULL
 LEFT JOIN paperboat.workspace_policies policy ON policy.team_id=b.team_id
), accounts AS (
 -- The generation moves with every deciding input: the binding, the workspace policy and the membership. The owner's
 -- personal policy decides only a personal host (machine_capability_allowed): on a team-owned one the owner is a member
 -- like any other, so its scopes carry the generation its CLI's dial scopes do (teamHostPeers), which the relay pairs
 -- exactly (derpquic reciprocalScopes). The personal policy's version there made every owner dial unanswered.
 SELECT h.user_id AS account_id,coalesce((SELECT policy.version FROM paperboat.workspace_policies policy WHERE policy.owner_account=h.user_id),1) AS generation FROM host h WHERE h.owner_team_id IS NULL
 UNION ALL SELECT member.account_id,greatest(ht.binding_generation,ht.policy_version,ht.owner_policy_version,member.membership_generation)
 FROM host_teams ht JOIN paperboat.team_members member ON member.team_id=ht.team_id AND member.active
), endpoints AS (
 SELECT id,user_id,generation FROM (
  SELECT c.id,c.user_id,max(a.generation) AS generation,c.last_used_at,
   row_number() OVER (PARTITION BY c.user_id ORDER BY c.last_used_at DESC NULLS LAST,c.id) AS share
  FROM paperboat.cli_client_sessions c
  JOIN accounts a ON a.account_id=c.user_id
  JOIN paperboat.users actor ON actor.id=c.user_id AND actor.status='active'
  JOIN paperboat.peer_network_identities n ON n.endpoint_id=c.id AND n.user_id=c.user_id AND n.role='cli' AND n.revoked_at IS NULL
  WHERE c.state='active' AND c.revoked_at IS NULL AND c.api_token_id IS NULL AND c.recipe_id IS NULL
  GROUP BY c.id,c.user_id,c.last_used_at) ranked
 -- Every account's newest endpoint first, then every account's second: a fair share of the bound.
 ORDER BY share,last_used_at DESC NULLS LAST,id LIMIT $3
), bound AS MATERIALIZED (
 -- The binding check of an (account, team) pair does not depend on the capability: once, not once per capability.
 SELECT u.user_id,ht.team_id FROM (SELECT DISTINCT user_id FROM endpoints) u CROSS JOIN host h CROSS JOIN host_teams ht
 WHERE paperboat.team_machine_bound_for(u.user_id,ht.team_id,h.id)
), allowed AS MATERIALIZED (
 -- A capability is decided per account, not per endpoint: the policy functions run once per (account, capability)
 -- instead of once per CLI endpoint (a team-shared host took 1.5 s of CPU per document with 66 endpoints).
 SELECT u.user_id,cap.network FROM (SELECT DISTINCT user_id FROM endpoints) u CROSS JOIN host h
 CROSS JOIN unnest($4::text[],$5::text[]) AS cap(policy,network)
 WHERE (u.user_id=h.user_id AND paperboat.machine_capability_allowed(u.user_id,h.id,cap.policy))
  OR (NOT cap.network=ANY($6::text[]) AND EXISTS(SELECT 1 FROM bound b WHERE b.user_id=u.user_id AND NOT isempty(paperboat.workspace_policy_rule_ports(u.user_id,b.team_id,h.id,cap.policy))))
)
SELECT e.id,e.user_id,array_to_json(array_agg(a.network ORDER BY a.network)),e.generation,
 (SELECT min(sso.ends) FROM (SELECT m.sso_verified_at+make_interval(secs => t.sso_session_seconds) AS ends FROM host_teams ht
  JOIN paperboat.teams t ON t.team_id=ht.team_id AND t.sso_required
  JOIN paperboat.team_members m ON m.team_id=t.team_id AND m.active) sso WHERE sso.ends>$7),'[]'::json
FROM endpoints e JOIN allowed a ON a.user_id=e.user_id
GROUP BY e.id,e.user_id,e.generation ORDER BY e.id`, self.EndpointID, self.AccountID, maximumOfflinePeers, policyNames(), networkNames(), offlineOwnerOnly, now)
	if err != nil {
		return nil, err
	}
	return bindOfflinePeers(ctx, tx, rows, now, self.AccountID, mesh, meshExpiry)
}

func policyNames() []string {
	out := make([]string, len(offlineCapabilities))
	for i, c := range offlineCapabilities {
		out[i] = c[0]
	}
	return out
}

func networkNames() []string {
	out := make([]string, len(offlineCapabilities))
	for i, c := range offlineCapabilities {
		out[i] = c[1]
	}
	return out
}

// teamHostPeers is offlineAccessPeers seen from the member's CLI: the active hosts of the teams the CLI's account is an
// active member of, with the capabilities the member may start there (team_machine_capability_allowed, the decision the
// host's own document applies). SSH to a team machine makes no control-plane request, so no access session puts the host
// in the CLI's document; without these dial scopes the client refuses the peer ("peer network admission refused").
// The generation is the greatest of the deciding inputs' versions, as for the host's side.
// A team-owned machine enrolled by this very account (the usual owner who transferred it) belongs to no personal mesh
// (personalNetworkPeers takes owner_team_id IS NULL), so it is named here too.
func teamHostPeers(ctx context.Context, tx *sql.Tx, account string, now time.Time) ([]offlinePeer, error) {
	// The generation is taken over every team that shares the host with the member, allowed or not, as the host's own
	// document does (offlineAccessPeers accounts): the relay pairs the two scopes only at one generation.
	rows, err := tx.QueryContext(ctx, `SELECT n.endpoint_id,m.user_id,array_to_json(array_agg(DISTINCT cap.network ORDER BY cap.network) FILTER (WHERE allowed)),
 max(greatest(b.generation,coalesce(policy.version,1),coalesce(owner_policy.version,1),member.membership_generation)),NULL::timestamptz,
 array_to_json(array_agg(DISTINCT member.team_id) FILTER (WHERE allowed))
FROM paperboat.team_members member
JOIN paperboat.teams t ON t.team_id=member.team_id AND NOT t.suspended AND t.deleted_at IS NULL
JOIN paperboat.team_resource_bindings b ON b.team_id=member.team_id AND b.resource_kind='machine' AND b.active
JOIN paperboat.user_machines m ON m.id=b.resource_id AND (m.user_id<>member.account_id OR m.owner_team_id IS NOT NULL) AND m.revoked_at IS NULL AND m.deleted_at IS NULL
JOIN paperboat.users owner ON owner.id=m.user_id AND (owner.status='active' OR m.owner_team_id IS NOT NULL)
JOIN paperboat.control_environments environment ON environment.id=m.environment_id AND environment.desired_state='active' AND environment.revoked_at IS NULL
JOIN paperboat.peer_network_identities n ON n.machine_id=m.id AND n.user_id=m.user_id AND n.role='machine' AND n.revoked_at IS NULL
LEFT JOIN paperboat.workspace_policies policy ON policy.team_id=member.team_id
LEFT JOIN paperboat.workspace_policies owner_policy ON owner_policy.owner_account=m.user_id AND m.owner_team_id IS NULL
-- The binding check does not depend on the capability: once per (member, host), not once per capability (OFFSET 0
-- keeps the planner from flattening it into the capability rows).
CROSS JOIN LATERAL (SELECT paperboat.team_machine_bound_for(member.account_id,member.team_id,m.id) AS bound OFFSET 0) gate
CROSS JOIN unnest($2::text[],$3::text[]) AS cap(policy,network)
CROSS JOIN LATERAL (SELECT gate.bound AND NOT isempty(paperboat.workspace_policy_rule_ports(member.account_id,member.team_id,m.id,cap.policy)) AS allowed) decision
WHERE member.account_id=$1 AND member.active AND NOT cap.network=ANY($4::text[])
GROUP BY n.endpoint_id,m.user_id HAVING bool_or(allowed) ORDER BY n.endpoint_id LIMIT $5`, account, policyNames(), networkNames(), offlineOwnerOnly, maximumOfflinePeers)
	if err != nil {
		return nil, err
	}
	return bindOfflinePeers(ctx, tx, rows, now, "", nil, time.Time{})
}

// bindOfflinePeers reads (endpoint, account, capabilities, generation, SSO end, teams) rows and loads each endpoint's network binding.
// An endpoint of meshAccount that the account's shared mesh holds is read from it, not loaded again (2 statements per
// endpoint: a host of an account with 84 CLI endpoints took ~300 ms per document in prod); mesh is nil for hosts
// (teamHostPeers), which can be team-owned and are not in a personal mesh. The mesh holds exactly the bindings
// loadNetworkBinding (admitted = false) would return, so an endpoint it lacks has no current certificate and is left out.
func bindOfflinePeers(ctx context.Context, tx *sql.Tx, rows *sql.Rows, now time.Time, meshAccount string, mesh map[string]networkBinding, meshExpiry time.Time) ([]offlinePeer, error) {
	type candidate struct {
		endpoint, account string
		capabilities      []string
		generation        int64
		ssoEnd            sql.NullTime
		teams             []string
	}
	var candidates []candidate
	var err error
	for rows.Next() {
		var c candidate
		var raw, teams []byte
		if err = rows.Scan(&c.endpoint, &c.account, &raw, &c.generation, &c.ssoEnd, &teams); err != nil {
			break
		}
		if err = json.Unmarshal(raw, &c.capabilities); err != nil {
			break
		}
		if err = json.Unmarshal(teams, &c.teams); err != nil {
			break
		}
		candidates = append(candidates, c)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, err
	}
	out := make([]offlinePeer, 0, len(candidates))
	for _, c := range candidates {
		if mesh != nil && c.account == meshAccount {
			binding, ok := mesh[c.endpoint]
			if !ok {
				continue
			}
			out = append(out, offlinePeer{binding: binding, certExpiry: meshExpiry, capabilities: c.capabilities, generation: c.generation, ssoEnd: c.ssoEnd})
			continue
		}
		binding, certExpiry, err := loadNetworkBinding(ctx, tx, c.account, c.endpoint, now, false)
		if err == sql.ErrNoRows || err == ErrUnavailable {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, offlinePeer{binding: binding, certExpiry: certExpiry, capabilities: c.capabilities, generation: c.generation, ssoEnd: c.ssoEnd, teams: c.teams})
	}
	return out, nil
}
