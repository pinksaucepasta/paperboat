package usermachines

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/server/internal/machineaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/machineaddress"
	"slices"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// machineCredentialSigned is the only credential kind the server issues.
const machineCredentialSigned = "control_plane_signed"

// ErrAmbiguousTeamAccess requires the caller to choose a team before an
// access session can be billed and fenced to team authority.
var ErrAmbiguousTeamAccess = errors.New("multiple teams authorize machine access; select a team")

// describeMachineAccess is what account may do with machines, for a caller that has not read it with them (listInventory has).
func (s *Service) describeMachineAccess(ctx context.Context, account string, machines ...*UserMachine) error {
	if len(machines) == 0 {
		return nil
	}
	var unleased []string
	if err := s.db.InReadOnlySnapshotKeepingPlans(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		unleased, err = readMachineAccess(ctx, tx, account, machines)
		return err
	}); err != nil {
		return err
	}
	return s.finishMachineAccess(ctx, account, unleased, machines)
}

func machinesByID(machines []*UserMachine) ([]string, map[string]*UserMachine) {
	ids := make([]string, 0, len(machines))
	byID := make(map[string]*UserMachine, len(machines))
	for _, machine := range machines {
		ids = append(ids, machine.ID)
		byID[machine.ID] = machine
	}
	return ids, byID
}

// selectedTeam is the team selected for the request, nil for none.
func selectedTeam(ctx context.Context) (teamID any, scoped bool) {
	scope, scoped := workspace.FromContext(ctx)
	if scoped && scope.TeamID != "" {
		teamID = scope.TeamID
	}
	return teamID, scoped
}

// readMachineAccess sets what account may do with each machine, and returns the network-approved ones it has no address for yet.
//
// The account's own live personal machines are answered by the first branch of machine_management_allowed /
// machine_capability_allowed (own, personal, not revoked or deleted) without calling them: in Personal no other
// branch can apply, and elsewhere that branch already decides true. Eight function calls per row made a page of
// 100 machines cost seconds under load. With a deny in the account's personal policy they take the policy path.
func readMachineAccess(ctx context.Context, tx *db.Tx, account string, machines []*UserMachine) (unleased []string, err error) {
	ids, byID := machinesByID(machines)
	teamID, scoped := selectedTeam(ctx)
	// A selected team evaluates team_machine_capability_allowed's body (see inventoryFilter): the binding once per
	// machine instead of seven times, and the policy without a function in between that planned it on every call.
	// The viewer's own local address lease is read here, never allocated by this query (allocating inside the list
	// took a table lock per list: 29 s for a 100-machine account).
	rows, err := tx.Query(ctx, `SELECT m.id,
 CASE WHEN NOT $3::boolean THEN (m.owner_team_id IS NULL AND m.user_id=$1 AND m.deleted_at IS NULL) OR machine_management_allowed($1,m.id)
      WHEN $4::text IS NULL THEN m.user_id=$1 AND m.owner_team_id IS NULL
      ELSE coalesce(m.owner_team_id=$4 AND machine_management_allowed($1,m.id),false) END,
 m.owner_team_id IS NOT NULL AND (NOT $3::boolean OR m.owner_team_id=$4) IS TRUE AND machine_upkeep_allowed($1,m.id),
 EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.resource_kind='machine' AND b.resource_id=m.id AND b.active AND (NOT $3::boolean OR $4::text IS NULL OR b.team_id=$4)),
 coalesce(CASE WHEN $3::boolean AND $4::text IS NOT NULL THEN
   CASE WHEN team_machine_bound_for($1,$4,m.id) THEN (SELECT json_agg(capability) FROM unnest(ARRAY['terminal','exec','managed_ssh','files','tunnel_manage','private_access']) capability WHERE
    NOT isempty(CASE WHEN capability='private_access' THEN workspace_policy_ports($1,$4,m.id,capability) ELSE workspace_policy_rule_ports($1,$4,m.id,capability) END)
    OR capability='private_access' AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id=m.id AND (n.scope='machine' OR n.kind<>'port') AND service_reach_allowed($1,$4,n.id,NULL))) END
  ELSE (SELECT json_agg(capability) FROM unnest(ARRAY['terminal','exec','managed_ssh','files','tunnel_manage','private_access']) capability WHERE
   CASE WHEN own.clean THEN true WHEN NOT $3::boolean THEN machine_capability_allowed($1,m.id,capability)
     OR capability='private_access' AND (m.user_id<>$1 OR m.owner_team_id IS NOT NULL) AND EXISTS(SELECT 1 FROM machine_port_names n JOIN team_resource_bindings b
      ON b.resource_kind='machine' AND b.resource_id=n.machine_id AND b.active AND b.team_id=n.owner_team_id WHERE n.machine_id=m.id AND (n.scope='machine' OR n.kind<>'port') AND service_reach_allowed($1,b.team_id,n.id,NULL))
        ELSE m.user_id=$1 AND m.owner_team_id IS NULL AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND NOT machine_policy_denies($1,m.id,capability) END) END,'[]'::json),
 coalesce(l.address_slot, 0),
 EXISTS(SELECT 1 FROM paperboat.peer_network_identities n JOIN paperboat.peer_endpoint_certificates c ON c.fingerprint=n.quic_certificate_fingerprint AND c.revoked_at IS NULL AND c.expires_at>now() WHERE n.machine_id=m.id AND n.machine_generation=m.installation_generation AND n.revoked_at IS NULL),
 coalesce((SELECT json_agg(coalesce(o.team_id,'personal') ORDER BY o.team_id NULLS FIRST) FROM machine_exit_offers o WHERE o.machine_id=m.id
  AND CASE WHEN $3::boolean THEN o.team_id IS NOT DISTINCT FROM $4 ELSE machine_upkeep_allowed($1,m.id)
   OR EXISTS(SELECT 1 FROM machine_exit_authorities($1,m.id) a WHERE a.team_id IS NOT DISTINCT FROM o.team_id) END),'[]'::json),
 EXISTS(SELECT 1 FROM machine_exit_authorities($1,m.id) a WHERE NOT $3::boolean OR a.team_id IS NOT DISTINCT FROM $4)
 FROM user_machines m LEFT JOIN paperboat.control_sync_leases l ON l.account_id=$1 AND l.machine_id=m.id
 CROSS JOIN LATERAL (SELECT m.user_id=$1 AND m.owner_team_id IS NULL AND m.revoked_at IS NULL AND m.deleted_at IS NULL
  AND NOT EXISTS(SELECT 1 FROM workspace_policies w JOIN workspace_policy_rules r ON r.policy_id=w.id AND r.deny WHERE w.owner_account=$1) AS clean) own
 WHERE m.id=ANY($2::text[])`, account, ids, scoped, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var manage, maintain, inTeam bool
		var permissions []byte
		var slot int
		var machineApproved bool
		var exitOffers []byte
		var mayExit bool
		if err := rows.Scan(&id, &manage, &maintain, &inTeam, &permissions, &slot, &machineApproved, &exitOffers, &mayExit); err != nil {
			return nil, err
		}
		machine := byID[id]
		var offeredIn []string
		if err := json.Unmarshal(exitOffers, &offeredIn); err != nil {
			return nil, err
		}
		machine.ExitNodeOffered, machine.ExitWorkspaces = len(offeredIn) > 0, nil
		if !scoped {
			machine.ExitWorkspaces = offeredIn
		}
		machine.CanManage, machine.CanMaintain, machine.InTeam = manage, manage || maintain, inTeam
		machine.NetworkApproved = machineApproved
		if slot > 0 {
			machine.AssignedIP = machineaddress.FromSlot(slot).String()
		} else if machineApproved {
			unleased = append(unleased, id)
		}
		if err := json.Unmarshal(permissions, &machine.Permissions); err != nil {
			return nil, err
		}
		if mayExit {
			machine.Permissions = append(machine.Permissions, "exit_node")
		}
	}
	return unleased, rows.Err()
}

// finishMachineAccess adds the rest of a machine's description to what readMachineAccess read.
func (s *Service) finishMachineAccess(ctx context.Context, account string, unleased []string, machines []*UserMachine) error {
	if len(machines) == 0 {
		return nil
	}
	ids, byID := machinesByID(machines)
	teamID, _ := selectedTeam(ctx)
	if err := s.describeUpdateObservations(ctx, byID, ids); err != nil {
		return err
	}
	if err := s.ensureViewerLeases(ctx, account, unleased, byID); err != nil {
		return err
	}
	if err := s.describeTags(ctx, account, teamID, ids, byID); err != nil {
		return err
	}
	if err := s.hideDetails(ctx, account, teamID, byID); err != nil {
		return err
	}
	return s.holdToScope(ctx, account, ids, byID)
}

// holdToScope leaves a scoped API token what its scope gives on each machine: not what its creator may do there, and
// nothing of the people behind it. The token's own account id stays: pb finds its personal machines by it.
func (s *Service) holdToScope(ctx context.Context, account string, ids []string, byID map[string]*UserMachine) error {
	token := auth.ScopedToken(ctx)
	if !token.Valid {
		return nil
	}
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT m.id,a.action FROM unnest($2::text[]) m(id)
 CROSS JOIN unnest(ARRAY['terminal','exec','managed_ssh','files','tunnel_manage','private_access','exit_node']) a(action)
 WHERE api_token_scope_sees($1,m.id,ARRAY[a.action])`, token, ids)
	if err != nil {
		return err
	}
	covered := map[string][]string{}
	for rows.Next() {
		var id, action string
		if err := rows.Scan(&id, &action); err != nil {
			return errors.Join(err, rows.Close())
		}
		covered[id] = append(covered[id], action)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for id, m := range byID {
		m.Permissions = slices.DeleteFunc(m.Permissions, func(p string) bool { return !slices.Contains(covered[id], p) })
		if m.OwnerAccount != account {
			m.OwnerAccount = ""
		}
		m.CanManage, m.CanMaintain, m.Recipe = false, false, ""
		if !slices.ContainsFunc(m.Permissions, func(p string) bool { return slices.Contains([]string{"terminal", "exec", "managed_ssh", "files"}, p) }) {
			m.WorkspaceRoot = "" // a home folder, which carries a person's name
		}
	}
	return nil
}

// hideDetails leaves a machine the viewer sees only through a rule for ports, services or the exit node with its name
// and what they may use (MachineReach).
func (s *Service) hideDetails(ctx context.Context, account string, teamID any, byID map[string]*UserMachine) error {
	var ids []string
	for id, m := range byID {
		if !m.CanMaintain && (m.Ownership != "personal" || m.OwnerAccount != account) &&
			!slices.ContainsFunc(m.Permissions, func(p string) bool { return p != "private_access" && p != "exit_node" }) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT m.id,
 coalesce((SELECT string_agg(CASE WHEN upper(r)-1=lower(r) THEN lower(r)::text ELSE lower(r)||'-'||upper(r)-1 END,',' ORDER BY lower(r)) FROM unnest(reach.ports) r),''),
 coalesce((SELECT json_agg(n.name||coalesce((SELECT '.'||d.name FROM machine_port_names d WHERE d.id=n.device_id),'') ORDER BY n.name) FROM machine_port_names n WHERE n.machine_id=m.id AND (n.scope='machine' OR n.kind<>'port')
  AND n.owner_team_id=ANY(reach.teams) AND ((n.kind='port' AND team_machine_bound_for($1,n.owner_team_id,m.id) AND workspace_policy_ports($1,n.owner_team_id,m.id,'private_access') @> n.port)
   OR service_reach_allowed($1,n.owner_team_id,n.id,NULL))),'[]'::json)
 FROM user_machines m CROSS JOIN LATERAL (SELECT array_agg(b.team_id) AS teams,coalesce(range_agg(p.ports),'{}'::int4multirange) AS ports
  FROM team_resource_bindings b CROSS JOIN LATERAL (SELECT CASE WHEN team_machine_bound_for($1,b.team_id,m.id)
   THEN workspace_policy_ports($1,b.team_id,m.id,'private_access') ELSE '{}'::int4multirange END AS ports) p
  WHERE b.resource_kind='machine' AND b.resource_id=m.id AND b.active AND ($3::text IS NULL OR b.team_id=$3)) reach
 WHERE m.id=ANY($2::text[]) AND NOT machine_details_visible($1,m.id)`, account, ids, teamID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var reach MachineReach
		var services []byte
		if err := rows.Scan(&id, &reach.Ports, &services); err != nil {
			return errors.Join(err, rows.Close())
		}
		if err := json.Unmarshal(services, &reach.Services); err != nil {
			return errors.Join(err, rows.Close())
		}
		reach.ExitNode = slices.Contains(byID[id].Permissions, "exit_node")
		*byID[id] = byID[id].withoutDetails(reach)
	}
	return errors.Join(rows.Err(), rows.Close())
}

// ensureViewerLeases gives the viewer its own local-address lease for each network-approved machine it sees without one
// (a team machine on first sight; an owner's machine always has its lease from pairing) and sets the machines' addresses.
// It is a separate statement after the list query, set-based and serialized per account by an advisory lock: it runs
// once per viewer and machine, never on a list of machines that already have their leases, and takes no table lock.
// The statement is idempotent: a burst that queues past lock_timeout runs it again instead of failing the list.
func (s *Service) ensureViewerLeases(ctx context.Context, account string, machineIDs []string, byID map[string]*UserMachine) error {
	if len(machineIDs) == 0 {
		return nil
	}
	return db.RetryLockTimeout(ctx, func() error { return s.leaseViewerMachines(ctx, account, machineIDs, byID) })
}

func (s *Service) leaseViewerMachines(ctx context.Context, account string, machineIDs []string, byID map[string]*UserMachine) error {
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT leased_machine,leased_slot FROM paperboat.ensure_machine_address_leases($1,$2::text[])`, account, machineIDs)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var slot int
		if err := rows.Scan(&id, &slot); err != nil {
			return errors.Join(err, rows.Close())
		}
		if machine := byID[id]; machine != nil && slot > 0 {
			machine.AssignedIP = machineaddress.FromSlot(slot).String()
		}
	}
	return errors.Join(rows.Err(), rows.Close())
}

// describeTags sets each machine's tags from the selected workspace's policy file (the team's,
// or the account's personal one): the stored tags rows, one query for the page.
func (s *Service) describeTags(ctx context.Context, account string, teamID any, ids []string, byID map[string]*UserMachine) error {
	for _, m := range byID {
		m.Tags = []string{}
	}
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT t.machine_id,t.tag FROM workspace_policy_tags t JOIN workspace_policies p ON p.id=t.policy_id
	 WHERE CASE WHEN $2::text IS NULL THEN p.owner_account=$1 ELSE p.team_id=$2 END AND t.machine_id=ANY($3::text[]) AND NOT starts_with(t.tag,'added-by:') ORDER BY t.machine_id,t.tag`, account, teamID, ids)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, tag string
		if err := rows.Scan(&id, &tag); err != nil {
			return errors.Join(err, rows.Close())
		}
		if m := byID[id]; m != nil {
			m.Tags = append(m.Tags, tag)
		}
	}
	return errors.Join(rows.Err(), rows.Close())
}

// Persist the access session under the team and machine authority row locks.
func (s *Service) createAccessSession(ctx context.Context, in dbsqlc.CreateUserMachineAccessSessionParams) error {
	return s.saveAccessSession(ctx, in, nil)
}

func (s *Service) saveAccessSession(ctx context.Context, input dbsqlc.CreateUserMachineAccessSessionParams, operation *operationAccess) error {
	// Separate grants share the authority row locks. The peer identity trigger
	// updates its rows in key order and sees the latest generation after waiting.
	wakePeers, inserted := false, false
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		wakePeers, inserted = false, false
		in := input
		lockedTeams, err := lockAccessTeamsTx(ctx, tx, in.UserMachineID)
		if err != nil {
			return err
		}
		if err := lockAccessEndpointsTx(ctx, tx, in.UserID, in.CLIClientSessionID, in.UserMachineID); err != nil {
			return err
		}
		scope, scoped := workspace.FromContext(ctx)
		if scoped {
			if err := workspace.ValidateTx(ctx, tx, in.UserID, scope); err != nil {
				return err
			}
		}
		if len(in.Capabilities) == 0 {
			return ErrMachineCapabilityUnavailable
		}
		machine, err := s.machineForCapability(ctx, tx.Queries(), dbsqlc.GetUserMachineForCapabilityParams{ID: in.UserMachineID, UserID: in.UserID, Capability: in.Capabilities[0]})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if machine.State != "online" || !machine.Online {
			return ErrMachineOffline
		}
		// Every capability of the session is the policy's to give, not only the first (a deny beats the owner too),
		// and the API token's or recipe's to use.
		for _, capability := range in.Capabilities[1:] {
			var allowed bool
			if err := tx.QueryRow(ctx, `SELECT paperboat.machine_capability_allowed($1,$2,$3)`, in.UserID, in.UserMachineID, capability).Scan(&allowed); err != nil {
				return err
			}
			if !allowed {
				return ErrMachineCapabilityUnavailable
			}
			if err := machineaccess.HeldToCredential(ctx, tx.Queries(), in.UserMachineID, capability); err != nil {
				return err
			}
		}
		for _, capability := range in.Capabilities {
			incoming := ""
			switch capability {
			case "terminal", "exec":
				incoming = "terminal_host"
			case "managed_ssh":
				incoming = "ssh_host"
			case "files":
				incoming = "file_receive"
			}
			// exec is its own policy action (checked above); the terminal_host switch is the terminal's.
			if incoming != "" && ((capability != "exec" && !slices.Contains(machine.ConfiguredCapabilities, incoming)) || !slices.Contains(machine.ObservedCapabilities, incoming)) {
				return ErrMachineCapabilityUnavailable
			}
		}
		var personal bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM user_machines WHERE id=$1 AND user_id=$2 AND owner_team_id IS NULL AND revoked_at IS NULL AND deleted_at IS NULL)`, in.UserMachineID, in.UserID).Scan(&personal); err != nil {
			return err
		}
		if scoped && scope.TeamID == "" {
			if !personal {
				return ErrNotFound
			}
			in.TeamID = sql.NullString{}
		} else if scoped {
			var allowed bool
			if err := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM unnest($3::text[]) capability WHERE NOT team_machine_capability_allowed($2,$4,$1,capability))`, in.UserMachineID, in.UserID, in.Capabilities, scope.TeamID).Scan(&allowed); err != nil {
				return err
			}
			if !allowed {
				return ErrNotFound
			}
			in.TeamID = sql.NullString{String: scope.TeamID, Valid: true}
		} else if !personal {
			rows, err := tx.Query(ctx, `SELECT b.team_id FROM team_resource_bindings b WHERE b.resource_kind='machine' AND b.resource_id=$1 AND b.team_id=ANY($4::text[]) AND NOT EXISTS(SELECT 1 FROM unnest($3::text[]) capability WHERE NOT team_machine_capability_allowed($2,b.team_id,$1,capability)) ORDER BY b.team_id LIMIT 2`, in.UserMachineID, in.UserID, in.Capabilities, lockedTeams)
			if err != nil {
				return err
			}
			var authorizedTeams []string
			for rows.Next() {
				var team string
				if err = rows.Scan(&team); err != nil {
					rows.Close()
					return err
				}
				authorizedTeams = append(authorizedTeams, team)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return err
			}
			switch len(authorizedTeams) {
			case 0:
				return ErrNotFound
			case 1:
				in.TeamID = sql.NullString{String: authorizedTeams[0], Valid: true}
			default:
				return ErrAmbiguousTeamAccess
			}
		}
		if operation != nil {
			reused, err := s.prepareOperationAccess(ctx, tx, machine, &in, operation)
			if err != nil || reused {
				return err
			}
		}
		if token, ok := auth.SDKSessionFromContext(ctx); ok {
			if err := planlimits.CheckSDKCount(ctx, func(ctx context.Context, q string, args ...any) planlimits.SDKRow {
				return tx.QueryRow(ctx, q, args...)
			}, in.UserID, token); err != nil {
				return err
			}
		}
		in.CredentialKind = machineCredentialSigned
		if err := tx.Queries().CreateUserMachineAccessSession(ctx, in); err != nil {
			return err
		}
		if err := s.recordAccessStartedTx(ctx, tx, in); err != nil {
			return err
		}
		inserted = true
		if !in.TeamID.Valid {
			return nil // the account's own machines are always in each other's peer network
		}
		wakePeers = true
		return nil
	})
	if err != nil || !inserted {
		return err
	}
	// A personal session needs no host wake: the account's own machines are always in each other's peer network, most
	// capabilities are admitted from the host's standing machine_access rule (peersessions offlineCapabilities), and a
	// stream that names a grant the host does not hold yet makes it ask for that grant itself (tailnet
	// RefreshForAdmission). Team access can come from an account new to the host's signed peer network, and an API token
	// has no standing rule: those renew that network. Neither moves machine_access, which only made the host read its SSH
	// keys, its withdrawn credentials and its whole machine list again: about eleven requests for every pb connect.
	if _, tokenSource := auth.SDKSessionFromContext(ctx); !wakePeers && !tokenSource {
		return nil
	}
	return s.renewPeerNetwork(ctx, input.UserMachineID)
}

// renewPeerNetwork wakes the machines' signed peer network after the access transaction commits,
// keeping its authority locks out of the machine topic's write queue. A crash
// between commit and publish leaves the host to its periodic refresh.
func (s *Service) renewPeerNetwork(ctx context.Context, machineIDs ...string) error {
	return machineevents.Publish(ctx, s.db.Pool(), machineIDs, machineevents.TopicPeerNetwork)
}

// transferSessionHost binds a transfer-destination lookup to the terminal
// session's persisted workspace. An explicit selector must match that owner;
// without one, the resource's owner_team_id still selects the authority used
// for this exact operation.
func (s *Service) transferSessionHost(ctx context.Context, userID, sessionID string) (context.Context, dbsqlc.UserMachine, error) {
	requested, selected := workspace.FromContext(ctx)
	boundContext := ctx
	var host dbsqlc.UserMachine
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockReads(ctx, tx); err != nil {
			return err
		}
		var ownerTeam sql.NullString
		var machineID string
		if err := tx.QueryRow(ctx, `SELECT s.owner_team_id,m.id
			FROM user_machine_terminal_sessions s JOIN user_machines m ON m.id=s.user_machine_id
			WHERE s.id=$1 AND s.owner_account=$2 AND s.deleted_at IS NULL AND m.deleted_at IS NULL`, sessionID, userID).Scan(&ownerTeam, &machineID); errors.Is(err, sql.ErrNoRows) {
			return ErrTerminalSessionNotFound
		} else if err != nil {
			return err
		}
		stored := workspace.Scope{ID: "personal"}
		if ownerTeam.Valid {
			stored = workspace.Scope{ID: ownerTeam.String, TeamID: ownerTeam.String}
		}
		if selected && requested != stored {
			return ErrTerminalSessionNotFound
		}
		if !selected {
			if err := workspace.ValidateTx(ctx, tx, userID, stored); workspace.Refused(err) {
				return ErrTerminalSessionNotFound
			} else if err != nil {
				return err
			}
			boundContext = workspace.WithContext(ctx, stored)
		} else {
			if err := workspace.ValidateTx(ctx, tx, userID, requested); workspace.Refused(err) {
				return ErrTerminalSessionNotFound
			} else if err != nil {
				return err
			}
			boundContext = ctx
		}
		var err error
		host, err = s.machineForCapability(boundContext, tx.Queries(), dbsqlc.GetUserMachineForCapabilityParams{ID: machineID, UserID: userID, Capability: "terminal"})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTerminalSessionNotFound
		}
		return err
	})
	if err != nil {
		return nil, dbsqlc.UserMachine{}, err
	}
	return boundContext, host, nil
}

// terminalSessionContext is ctx in the workspace the terminal session belongs to, whatever workspace the request
// names. A credential held to one workspace stays there. Whether the user may still act in that workspace is the
// caller's check: createAccessSession makes it in its own transaction.
func (s *Service) terminalSessionContext(ctx context.Context, userID, sessionID string) (context.Context, error) {
	var ownerTeam sql.NullString
	err := s.db.SQL().QueryRowContext(ctx, `SELECT owner_team_id FROM user_machine_terminal_sessions
		WHERE id=$1 AND owner_account=$2 AND deleted_at IS NULL`, sessionID, userID).Scan(&ownerTeam)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTerminalSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	scope := workspace.Scope{ID: "personal"}
	if ownerTeam.Valid {
		scope = workspace.Scope{ID: ownerTeam.String, TeamID: ownerTeam.String}
	}
	if pin, pinned := workspace.Pinned(ctx); pinned && pin != scope {
		return nil, ErrTerminalSessionNotFound
	}
	return workspace.WithContext(ctx, scope), nil
}

// lockTransferSession applies the selected scope (or the scope derived from
// the persisted terminal session) while no team can change.
func lockTransferSession(ctx context.Context, tx *db.Tx, userID, sessionID string) (string, error) {
	if err := teams.LockReads(ctx, tx); err != nil {
		return "", err
	}
	scope, ok := workspace.FromContext(ctx)
	if !ok {
		return "", ErrTerminalSessionNotFound
	}
	if err := workspace.ValidateTx(ctx, tx, userID, scope); err != nil {
		return "", ErrTerminalSessionNotFound
	}
	_, teamID := machineaccess.WorkspaceTeam(ctx)
	var machineID string
	if err := tx.QueryRow(ctx, `SELECT user_machine_id FROM user_machine_terminal_sessions
		WHERE id=$1 AND owner_account=$2 AND owner_team_id IS NOT DISTINCT FROM $3::text
		AND deleted_at IS NULL FOR UPDATE`, sessionID, userID, teamID).Scan(&machineID); errors.Is(err, sql.ErrNoRows) {
		return "", ErrTerminalSessionNotFound
	} else if err != nil {
		return "", err
	}
	if _, err := getTerminalSession(ctx, tx.Queries(), dbsqlc.GetUserMachineTerminalSessionParams{
		ID: sessionID, UserMachineID: machineID, UserID: userID,
	}); errors.Is(err, sql.ErrNoRows) {
		return "", ErrTerminalSessionNotFound
	} else if err != nil {
		return "", err
	}
	return machineID, nil
}

func getTerminalSession(ctx context.Context, q *dbsqlc.Queries, in dbsqlc.GetUserMachineTerminalSessionParams) (dbsqlc.UserMachineTerminalSession, error) {
	workspaceSet, teamID := machineaccess.WorkspaceTeam(ctx)
	var row dbsqlc.UserMachineTerminalSession
	var err error
	if !workspaceSet {
		row, err = q.GetUserMachineTerminalSession(ctx, in)
	} else {
		row, err = q.GetUserMachineTerminalSessionInWorkspace(ctx, dbsqlc.GetUserMachineTerminalSessionInWorkspaceParams{
			ID: in.ID, UserMachineID: in.UserMachineID, UserID: in.UserID, WorkspaceTeamID: teamID,
		})
	}
	return row, machineaccess.Refusal(ctx, q, dbsqlc.GetUserMachineForCapabilityParams{ID: in.UserMachineID, UserID: in.UserID, Capability: "terminal"}, err)
}

// listTerminalSessions is getTerminalSession for a page of one machine's sessions, in the order of ids; a session
// it does not authorize is an error, as it is for getTerminalSession.
func listTerminalSessions(ctx context.Context, q *dbsqlc.Queries, ids []string, machineID, account string) ([]dbsqlc.UserMachineTerminalSession, error) {
	var rows []dbsqlc.UserMachineTerminalSession
	var err error
	if workspaceSet, teamID := machineaccess.WorkspaceTeam(ctx); workspaceSet {
		rows, err = q.ListUserMachineTerminalSessionsByIDsInWorkspace(ctx, dbsqlc.ListUserMachineTerminalSessionsByIDsInWorkspaceParams{
			Ids: ids, UserMachineID: machineID, UserID: account, WorkspaceTeamID: teamID,
		})
	} else {
		rows, err = q.ListUserMachineTerminalSessionsByIDs(ctx, dbsqlc.ListUserMachineTerminalSessionsByIDsParams{Ids: ids, UserMachineID: machineID, UserID: account})
	}
	if err != nil {
		return nil, err
	}
	byID := make(map[string]dbsqlc.UserMachineTerminalSession, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}
	out := make([]dbsqlc.UserMachineTerminalSession, 0, len(ids))
	for _, id := range ids {
		row, found := byID[id]
		if !found {
			return nil, sql.ErrNoRows
		}
		out = append(out, row)
	}
	return out, nil
}

func getTerminalSessionByIdempotencyKey(ctx context.Context, q *dbsqlc.Queries, in dbsqlc.GetUserMachineTerminalSessionByIdempotencyKeyParams) (dbsqlc.UserMachineTerminalSession, error) {
	workspaceSet, teamID := machineaccess.WorkspaceTeam(ctx)
	if !workspaceSet {
		return q.GetUserMachineTerminalSessionByIdempotencyKey(ctx, in)
	}
	return q.GetUserMachineTerminalSessionByIdempotencyKeyInWorkspace(ctx, dbsqlc.GetUserMachineTerminalSessionByIdempotencyKeyInWorkspaceParams{
		UserMachineID: in.UserMachineID, UserID: in.UserID, IdempotencyKey: in.IdempotencyKey, WorkspaceTeamID: teamID,
	})
}

func lockTerminalSessions(ctx context.Context, q *dbsqlc.Queries, in dbsqlc.LockUserMachineTerminalSessionsParams) (string, error) {
	workspaceSet, teamID := machineaccess.WorkspaceTeam(ctx)
	var id string
	var err error
	if !workspaceSet {
		id, err = q.LockUserMachineTerminalSessions(ctx, in)
	} else {
		id, err = q.LockUserMachineTerminalSessionsInWorkspace(ctx, dbsqlc.LockUserMachineTerminalSessionsInWorkspaceParams{
			UserMachineID: in.UserMachineID, UserID: in.UserID, WorkspaceTeamID: teamID,
		})
	}
	return id, machineaccess.Refusal(ctx, q, dbsqlc.GetUserMachineForCapabilityParams{ID: in.UserMachineID, UserID: in.UserID, Capability: "terminal"}, err)
}

// launchTeamTx checks that userID may act in team, which a terminal of it runs in though the request named no workspace.
// Without it the host's credential is refused later, behind an answer that said yes.
func launchTeamTx(ctx context.Context, tx *db.Tx, userID string, team sql.NullString) error {
	if !team.Valid {
		return nil
	}
	return workspace.ValidateTx(ctx, tx, userID, workspace.Scope{ID: team.String, TeamID: team.String})
}

// launched is a session that was there before, for whoever asks again: the team it runs in asks as it did the first time.
func (s *Service) launched(ctx context.Context, userID string, row dbsqlc.UserMachineTerminalSession) (TerminalSession, error) {
	if _, scoped := workspace.FromContext(ctx); !scoped && row.OwnerTeamID.Valid {
		if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return launchTeamTx(ctx, tx, userID, row.OwnerTeamID) }); err != nil {
			return TerminalSession{}, err
		}
	}
	return mapTerminalSession(row), nil
}
