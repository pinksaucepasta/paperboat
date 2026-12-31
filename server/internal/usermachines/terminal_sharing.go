package usermachines

import (
	"context"
	"database/sql"
	"errors"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/machineaccess"
	"math"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/naming"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

const terminalRecentOutputWarning = "Attaching includes up to 64 KiB of recent output, which may contain secrets regardless of ENV permissions."
const maximumTerminalCatalog = 512

type SharedTerminalTarget struct {
	Kind              string `json:"kind"`
	ID                string `json:"id"`
	Name              string `json:"name"`
	MachineID         string `json:"machine_id"`
	MachineGeneration int64  `json:"machine_generation"`
	Status            string `json:"status"`
	Reason            string `json:"reason"`
	EnvironmentID     string `json:"-"`
}
type SharedTerminalGrant struct {
	Audience   string `json:"audience"`
	AccountID  string `json:"account_id,omitempty"`
	Role       string `json:"role"`
	Active     bool   `json:"active"`
	Generation uint64 `json:"generation"`
}
type SharedTerminalSharing struct {
	Generation          uint64                `json:"generation"`
	TeamID              string                `json:"team_id"`
	Audience            string                `json:"audience"`
	Grants              []SharedTerminalGrant `json:"grants"`
	RecentOutputWarning string                `json:"recent_output_warning"`
}

// SharedTerminalSession is what the server knows of a terminal. Its title, current folder, foreground program and the
// people attached are only the machine's to say, to the viewer itself (TerminalDetailGrants).
type SharedTerminalSession struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Named says that a person chose Name; one that was made up gives way to the terminal's title.
	Named        bool                 `json:"named"`
	Machine      string               `json:"machine"`
	State        string               `json:"state"`
	DesiredState string               `json:"desired_state"`
	RuntimeState string               `json:"runtime_state"`
	LastActiveAt *time.Time           `json:"last_active_at"`
	IsDefault    bool                 `json:"is_default"`
	CreatedAt    time.Time            `json:"created_at"`
	UpdatedAt    time.Time            `json:"updated_at"`
	ExpiresAt    *time.Time           `json:"expires_at,omitempty"`
	ClosedAt     *time.Time           `json:"closed_at,omitempty"`
	ClosedReason string               `json:"closed_reason,omitempty"`
	Target       SharedTerminalTarget `json:"target"`
	// OwnerAccount is the opener's account; for who does not manage the session, their terminaldetails.PersonID.
	OwnerAccount string `json:"owner_account"`
	// OwnerTeamID is the team that owns the session (set when it runs on a team machine in a team workspace); the
	// console offers recording by hand to its owner only when it is set.
	OwnerTeamID string                `json:"owner_team_id,omitempty"`
	CanManage   bool                  `json:"can_manage"`
	Role        string                `json:"role"`
	BrowserOnly bool                  `json:"browser_only"`
	Sharing     SharedTerminalSharing `json:"sharing"`
	// InUse is whether anybody is attached to the running session, as its host last reported. It is false for a viewer
	// who may not know who is attached (one with a browser link alone).
	InUse bool `json:"in_use"`
	// People name the accounts and guests who may be attached, in the view of one session: the machine alone says who is
	// (shared/terminaldetails), by id.
	People            []SessionPerson `json:"people,omitempty"`
	RuntimeGeneration uint64          `json:"-"`
}

// HideOwner keeps the opener's account from who does not manage the session.
func (v *SharedTerminalSession) HideOwner() {
	if !v.CanManage {
		v.OwnerAccount = terminaldetails.PersonID(v.ID, v.OwnerAccount)
	}
}

func (s *Service) TerminalSessionCatalog(ctx context.Context, account string) ([]SharedTerminalSession, error) {
	return s.terminalSessionCatalog(ctx, account, nil)
}

// terminalSessionCatalog is the account's catalog: every session, or only those in sessions.
func (s *Service) terminalSessionCatalog(ctx context.Context, account string, sessions []string) ([]SharedTerminalSession, error) {
	items, _, err := s.terminalSessionInventory(ctx, account, sessions, InventoryOptions{Limit: maximumTerminalCatalog})
	return items, err
}
func (s *Service) TerminalSessionInventory(ctx context.Context, account string, opts InventoryOptions) ([]SharedTerminalSession, int, error) {
	return s.terminalSessionInventory(ctx, account, nil, opts)
}

// sessions holds only candidates (own, bound to an active team of the account, browser policy); the role checks
// below decide. Without the candidate clause terminal_session_role ran for every terminal in the database.
// OFFSET 0 keeps the role from being inlined into each of its uses, so it is computed once per row.
const terminalInventoryQuery = `WITH browser_policies AS (
 -- one arm per audience, so that each finds its policies by index and not among every terminal's
 SELECT p.terminal_session_id id,p.team_id FROM users actor JOIN terminal_browser_access_policies p ON p.audience='specific_emails'
  AND p.allowed_emails && ARRAY[lower(actor.primary_email),'*@'||split_part(lower(actor.primary_email),'@',2)]
  WHERE NOT $3::boolean AND actor.id=$1 AND actor.status='active' AND actor.email_verified
 UNION ALL
 SELECT p.terminal_session_id,p.team_id FROM users actor JOIN team_members member ON member.account_id=actor.id AND member.active
  JOIN teams team ON team.team_id=member.team_id AND team.deleted_at IS NULL AND NOT team.suspended
  JOIN terminal_browser_access_policies p ON p.audience='team' AND p.team_id=team.team_id
  WHERE actor.id=$1 AND actor.status='active' AND (NOT $3::boolean OR p.team_id=$4::text) AND team_paid_entitled(p.team_id) AND team_member_sso_ok(team.team_id,$1)
), browser_candidates AS (
 SELECT p.id FROM browser_policies p JOIN user_machine_terminal_sessions target ON target.id=p.id
 WHERE target.owner_account<>$1 AND target.deleted_at IS NULL AND target.desired_state='open'
 AND target.runtime_state NOT IN ('closed','exited','deleted')
 AND (p.team_id IS NULL OR EXISTS(SELECT 1 FROM team_members owner_member WHERE owner_member.team_id=p.team_id AND owner_member.account_id=target.owner_account AND owner_member.active))
 AND terminal_policy_role($1,p.id,NULL) IS DISTINCT FROM 'none'
), own_machines AS MATERIALIZED (
 -- the account's own terminals, while it may use terminals on their machine: asked once per machine, not per terminal
 SELECT id FROM (SELECT DISTINCT user_machine_id id FROM user_machine_terminal_sessions WHERE owner_account=$1 AND deleted_at IS NULL AND ($2::text[] IS NULL OR id=ANY($2)) AND ($9='' OR user_machine_id=$9) OFFSET 0) own
 WHERE machine_capability_allowed($1,own.id,'terminal')
), candidates AS (
 -- found by the account, never by a condition over every terminal; the two arms cannot hold the same terminal
 SELECT s.* FROM user_machine_terminal_sessions s WHERE s.owner_account=$1 AND s.deleted_at IS NULL AND s.user_machine_id IN (SELECT id FROM own_machines)
 UNION ALL
 SELECT s.* FROM (SELECT id FROM browser_candidates UNION SELECT b.resource_id FROM team_members tm JOIN team_resource_bindings b ON b.team_id=tm.team_id AND b.resource_kind='terminal_session' AND b.active
  WHERE tm.account_id=$1 AND tm.active) shared JOIN user_machine_terminal_sessions s ON s.id=shared.id WHERE s.owner_account<>$1 AND s.deleted_at IS NULL
), sessions AS (
 SELECT s.id,s.name,s.desired_state,s.runtime_state,s.last_activity_at,s.closed_at,s.closed_reason,s.is_default,s.created_at,s.updated_at,s.owner_account,s.owner_team_id,'machine'::text kind,m.id target_id,m.alias target_name,m.id machine_id,m.environment_id,m.installation_generation,m.state,m.online,m.configured_capabilities @> ARRAY['terminal_host'] AND m.observed_capabilities @> ARRAY['terminal_host'] terminal_ready,coalesce(s.last_runtime_sync_at > now()-` + terminalReportFreshSQL + `,false) host_confirmed,s.runtime_generation,s.in_use FROM candidates s JOIN user_machines m ON m.id=s.user_machine_id WHERE m.deleted_at IS NULL)
	 SELECT x.id,x.name,x.desired_state,x.runtime_state,x.last_activity_at,x.closed_at,x.closed_reason,x.is_default,x.owner_account,x.kind,x.target_id,x.target_name,x.machine_id,x.environment_id,x.installation_generation,x.state,x.online,x.terminal_ready,x.host_confirmed,x.runtime_generation,u.in_use,coalesce(b.team_id,''),coalesce(t.generation,0),r.role,x.owner_account=$1,EXISTS(SELECT 1 FROM team_terminal_session_grants ag WHERE ag.team_id=b.team_id AND ag.terminal_session_id=x.id AND ag.audience='all_members' AND ag.active),bc.id IS NOT NULL,x.created_at,x.updated_at,coalesce(x.owner_team_id,''),count(*) OVER()
	 FROM sessions x LEFT JOIN team_resource_bindings b ON b.resource_kind='terminal_session' AND b.resource_id=x.id AND b.active LEFT JOIN teams t ON t.team_id=b.team_id AND t.deleted_at IS NULL
	 LEFT JOIN browser_candidates bc ON bc.id=x.id
	 CROSS JOIN LATERAL (SELECT CASE WHEN x.owner_account=$1 THEN 'owner' ELSE coalesce(terminal_session_role($1,x.id),'') END role OFFSET 0) r
	 -- as terminalDisplayState: running is confirmed by the host, away is what lists show "unavailable"
	 CROSS JOIN LATERAL (SELECT coalesce(x.online AND x.terminal_ready,false) AND x.host_confirmed AND x.desired_state='open' AND x.runtime_state='running' running) h
	 CROSS JOIN LATERAL (SELECT h.running AND x.in_use AND r.role IN ('owner','viewer','interactive') in_use,
	  NOT h.running AND x.desired_state='open' AND x.runtime_state NOT IN ('closed','exited','deleted','failed','close_failed','closing') away) u
	WHERE ($2::text[] IS NULL OR x.id=ANY($2))
	  AND (NOT $3::boolean
	    OR ($4::text IS NULL AND x.owner_account=$1 AND x.owner_team_id IS NULL)
	    OR ($4::text IS NOT NULL AND (
	      (x.owner_account=$1 AND x.owner_team_id=$4)
	      OR (b.team_id=$4 AND (x.owner_account=$1 OR r.role IN ('viewer','interactive')))
	      OR bc.id IS NOT NULL)))
	  AND (x.owner_account=$1 OR r.role IN ('viewer','interactive') OR bc.id IS NOT NULL)
 AND ($5='' OR position(lower($5) in lower(x.name||' '||x.target_name||' '||x.id))>0)
 AND ($6='' OR CASE WHEN x.desired_state<>'open' OR x.runtime_state IN ('closed','exited','deleted') THEN 'closed' WHEN x.runtime_state='running' THEN 'running' ELSE 'unavailable' END=$6)
 AND ($7='' OR ($7='mine' AND x.owner_account=$1) OR ($7='shared' AND x.owner_account<>$1) OR x.owner_account=$7)
 AND ($8::boolean IS NULL OR (x.desired_state<>'open' OR x.runtime_state IN ('closed','exited','deleted'))=$8)
 AND ($9='' OR x.machine_id=$9)
 AND ($10::text IS NULL OR api_token_scope_sees($10,x.machine_id,ARRAY['terminal']))`

// terminalSessionInventory lists the catalog from what the server has stored; no machine is asked.
func (s *Service) terminalSessionInventory(ctx context.Context, account string, sessions []string, opts InventoryOptions) ([]SharedTerminalSession, int, error) {
	if opts.Limit < 1 || opts.Limit > maximumTerminalCatalog || opts.Offset < 0 {
		return nil, 0, ErrTerminalSessionInvalidName
	}
	if scope, ok := workspace.FromContext(ctx); ok {
		if err := workspace.Validate(ctx, s.db, account, scope); err != nil {
			return nil, 0, err
		}
	}
	workspaceSet, workspaceTeamID := machineaccess.WorkspaceTeam(ctx)
	var teamID any
	if workspaceTeamID.Valid {
		teamID = workspaceTeamID.String
	}
	var closed any
	if opts.Closed != nil {
		closed = *opts.Closed
	}
	args := []any{account, sessions, workspaceSet, teamID, opts.Q, opts.State, opts.Owner, closed, opts.MachineID, auth.ScopedToken(ctx)}
	// Closed sessions list newest closed first (a session closed without a timestamp counts from its last update);
	// the rest by name.
	order := "lower(x.name),x.id"
	if (opts.Closed != nil && *opts.Closed) || opts.State == "closed" {
		order = "coalesce(x.closed_at,x.updated_at) DESC,x.id"
	} else if opts.Closed != nil {
		// The open terminals: those somebody is in, then the others, then those of a machine that is offline or not
		// answering.
		order = "CASE WHEN u.in_use THEN 0 WHEN u.away THEN 2 ELSE 1 END," + order
	}
	var out []SharedTerminalSession
	var total int
	// Terminals asked for by id are few whatever the account has, so their plan is made for the values.
	snapshot := s.db.InReadOnlySnapshotKeepingPlans
	if sessions != nil {
		snapshot = s.db.InReadOnlySnapshot
	}
	if err := snapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		out, total = []SharedTerminalSession{}, 0
		rows, err := tx.Query(ctx, terminalInventoryQuery+" ORDER BY "+order+" LIMIT $11 OFFSET $12", append(args, opts.Limit, opts.Offset)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v SharedTerminalSession
			var state, role, runtimeState string
			var lastActive sql.NullTime
			var closedAt sql.NullTime
			var closedReason sql.NullString
			var isDefault bool
			var online bool
			var allMembers bool
			var observedTerminal bool
			var hostConfirmed bool
			var reportedGeneration sql.NullInt64
			var browserCandidate bool
			if err = rows.Scan(&v.ID, &v.Name, &v.DesiredState, &runtimeState, &lastActive, &closedAt, &closedReason, &isDefault, &v.OwnerAccount, &v.Target.Kind, &v.Target.ID, &v.Target.Name, &v.Target.MachineID, &v.Target.EnvironmentID, &v.Target.MachineGeneration, &state, &online, &observedTerminal, &hostConfirmed, &reportedGeneration, &v.InUse, &v.Sharing.TeamID, &v.Sharing.Generation, &role, &v.CanManage, &allMembers, &browserCandidate, &v.CreatedAt, &v.UpdatedAt, &v.OwnerTeamID, &total); err != nil {
				rows.Close()
				return err
			}
			v.Machine = terminaldetails.Text(v.Target.Name, 128)
			v.Named = !naming.Automatic(v.Name)
			v.RuntimeState = runtimeState
			v.ClosedReason = closedReason.String
			if closedAt.Valid {
				value := closedAt.Time
				v.ClosedAt = &value
			}
			v.IsDefault = isDefault
			if lastActive.Valid {
				value := lastActive.Time
				v.LastActiveAt = &value
			}
			if !isDefault {
				v.ExpiresAt = terminalSessionExpiresAt(runtimeState, closedAt)
			}
			v.Role = role
			if v.CanManage {
				v.Role = "owner"
			}
			// Resolve browser candidates after releasing the snapshot connection.
			v.BrowserOnly = v.Role == "" && browserCandidate
			if v.Role == "" && !v.BrowserOnly {
				continue
			}
			v.Target.Status, v.Target.Reason = "offline", "terminal_host_unavailable"
			ready := online && observedTerminal
			if ready {
				v.Target.Status, v.Target.Reason = "ready", "ready"
			}
			v.State = terminalDisplayState(v.DesiredState, runtimeState, ready && hostConfirmed)
			if v.State == "running" {
				v.RuntimeGeneration = uint64(max(reportedGeneration.Int64, 0))
			}
			v.Sharing.RecentOutputWarning = terminalRecentOutputWarning
			v.Sharing.Grants = []SharedTerminalGrant{}
			if v.Sharing.TeamID == "" {
				v.Sharing.Audience = "none"
			} else if allMembers {
				v.Sharing.Audience = "all_members"
			} else {
				v.Sharing.Audience = "selected_members"
			}
			out = append(out, v)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		// A page past the end has no row to carry the count.
		if total == 0 && opts.Offset > 0 {
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM ("+terminalInventoryQuery+") inventory", args...).Scan(&total); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, 0, err
	}
	// Candidate SQL only narrows the audience. Recheck the current stream
	// admission policy before exposing browser-only metadata.
	authorized := out[:0]
	for _, item := range out {
		if item.BrowserOnly {
			decision, err := s.ResolveTerminalBrowserRole(ctx, account, item.ID)
			if err != nil {
				continue
			}
			item.Role = string(decision.Role)
		}
		authorized = append(authorized, item)
	}
	return authorized, total, s.addSharingGrants(ctx, account, authorized)
}

// addSharingGrants adds the grants of every listed session shared with a team, read once for the page: all of them for
// the owner, the viewer's own and the whole team's for everyone else.
func (s *Service) addSharingGrants(ctx context.Context, account string, items []SharedTerminalSession) error {
	shared := map[string]*SharedTerminalSession{}
	var ids []string
	for index := range items {
		if item := &items[index]; !item.BrowserOnly && item.Sharing.TeamID != "" {
			shared[item.ID] = item
			ids = append(ids, item.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT terminal_session_id,team_id,audience,coalesce(account_id,''),role,active,generation
 FROM team_terminal_session_grants WHERE terminal_session_id=ANY($1) ORDER BY terminal_session_id,audience,account_id`, ids)
	if err != nil {
		return err
	}
	for rows.Next() {
		var session, teamID string
		var g SharedTerminalGrant
		if err := rows.Scan(&session, &teamID, &g.Audience, &g.AccountID, &g.Role, &g.Active, &g.Generation); err != nil {
			return errors.Join(err, rows.Close())
		}
		item := shared[session]
		if item.Sharing.TeamID == teamID && (item.CanManage || g.Audience == "all_members" || g.AccountID == account) {
			item.Sharing.Grants = append(item.Sharing.Grants, g)
		}
	}
	return errors.Join(rows.Err(), rows.Close())
}

func (s *Service) TerminalSessionSharing(ctx context.Context, account, sessionID string) (SharedTerminalSession, error) {
	items, err := s.terminalSessionCatalog(ctx, account, []string{sessionID})
	if err != nil {
		return SharedTerminalSession{}, err
	}
	var item SharedTerminalSession
	found := false
	for _, v := range items {
		if v.ID == sessionID {
			item = v
			found = true
			break
		}
	}
	if !found {
		return item, s.terminalNotListed(ctx, account, sessionID)
	}
	if item, err = s.observeTerminalState(ctx, item); err != nil {
		return item, err
	}
	if !terminalSessionRuntimeClosed(item.RuntimeState) {
		item.People, err = s.terminalPeople(ctx, item.OwnerAccount, account, item.ID)
	}
	item.HideOwner()
	return item, err
}

// terminalNotListed is why a terminal is not in the account's catalog: its share waits for the team's SSO sign-in, or the
// account has none. A workspace the request names was asked for that sign-in before.
func (s *Service) terminalNotListed(ctx context.Context, account, sessionID string) error {
	if named, _ := machineaccess.WorkspaceTeam(ctx); !named {
		_, native := teams.NewService(s.db).ResolveTerminalSession(ctx, account, sessionID)
		_, browser := s.ResolveTerminalBrowserRole(ctx, account, sessionID)
		if errors.Is(native, teams.ErrSSORequired) || errors.Is(browser, teams.ErrSSORequired) {
			return teams.ErrSSORequired
		}
		if native != nil && !errors.Is(native, teams.ErrNotFound) {
			return native
		}
		if browser != nil && !errors.Is(browser, ErrTerminalSessionNotFound) && !errors.Is(browser, ErrTerminalBrowserSessionClosed) && !errors.Is(browser, ErrMachineCapabilityUnavailable) {
			return browser
		}
	}
	return ErrTerminalSessionNotFound
}

// observeTerminalState asks the machine whether the session runs and at which process generation, which sharing binds.
// The machine tells the server nothing else about it (hostruntime/server.controlPlaneFields).
func (s *Service) observeTerminalState(ctx context.Context, item SharedTerminalSession) (SharedTerminalSession, error) {
	if item.BrowserOnly || item.Target.Status != "ready" || s.controlSigner == nil {
		return item, nil
	}
	host := s.terminalHostRoute(ctx, item.Target.MachineID)
	if host.ingress == "" {
		return item, nil // no edge to look through: the host's fresh signed report stands
	}
	snap, err := s.hostTerminalSnapshot(ctx, host, item.OwnerAccount, item.Target.MachineID, item.ID)
	if err != nil {
		// A live look that failed outweighs the host's earlier report: it no longer promises running.
		item.State, item.InUse = terminalDisplayState(item.DesiredState, item.RuntimeState, false), false
		if errors.Is(err, ErrTerminalSessionNotFound) {
			if closed, markErr := s.markConfirmedTerminalSessionAbsent(ctx, item.ID); markErr == nil && closed {
				item.RuntimeState, item.State = "closed", "closed"
				item.ClosedReason = terminalClosedHostGone
			}
		}
		return item, nil
	}
	var closedAt sql.NullTime
	if err = s.db.SQL().QueryRowContext(ctx, `UPDATE user_machine_terminal_sessions SET runtime_state=$2,runtime_generation=CASE WHEN coalesce(runtime_generation,0)<=$4::bigint THEN nullif($4::bigint,0) ELSE runtime_generation END,closed_at=CASE WHEN $2 IN ('closed','exited','deleted') THEN coalesce(closed_at,now()) ELSE NULL END,closed_reason=`+terminalSnapshotClosedReasonSQL+`,last_runtime_sync_at=now(),last_runtime_sequence=$3,updated_at=now() WHERE id=$1 RETURNING closed_at,desired_state,coalesce(closed_reason,'')`, item.ID, snap.State, int64(snap.LatestSequence), int64(min(snap.Generation, math.MaxInt64))).Scan(&closedAt, &item.DesiredState, &item.ClosedReason); err != nil {
		return item, err
	}
	item.ExpiresAt = terminalSessionExpiresAt(snap.State, closedAt)
	item.RuntimeState, item.RuntimeGeneration = snap.State, snap.Generation
	item.State = terminalDisplayState(item.DesiredState, snap.State, true)
	item.InUse = item.InUse && item.State == "running"
	if terminalSessionRuntimeClosed(snap.State) {
		item.Sharing = SharedTerminalSharing{Audience: "none", Grants: []SharedTerminalGrant{}, RecentOutputWarning: terminalRecentOutputWarning}
	}
	return item, nil
}

func (s *Service) GrantTerminalSessionSharing(ctx context.Context, account, teamID, sessionID string, in teams.TerminalSessionGrantRequest) (SharedTerminalSession, error) {
	if scope, selected := workspace.FromContext(ctx); selected && scope.TeamID != "" && scope.TeamID != teamID {
		return SharedTerminalSession{}, ErrTerminalSessionNotFound
	}
	current, err := s.TerminalSessionSharing(ctx, account, sessionID)
	if err != nil {
		return SharedTerminalSession{}, err
	}
	if !current.CanManage {
		return SharedTerminalSession{}, ErrTerminalSessionNotFound
	}
	if current.RuntimeGeneration < 1 {
		// Sharing binds the process generation, from a live look or the host's fresh signed report; without
		// either it cannot, but the session exists.
		return SharedTerminalSession{}, ErrMachineCapabilityUnavailable
	}
	if in.Active && (current.State == "closed" || current.State == "closing" || current.State == "failed") {
		return SharedTerminalSession{}, ErrTerminalSessionEnded
	}
	in.TerminalSessionID = sessionID
	in.RuntimeGeneration = current.RuntimeGeneration
	if _, err := teams.NewService(s.db).GrantTerminalSession(ctx, account, teamID, in); errors.Is(err, teams.ErrTerminalProcessChanged) {
		return SharedTerminalSession{}, ErrTerminalSharingNotApplied
	} else if err != nil {
		return SharedTerminalSession{}, err
	}
	shared, err := s.TerminalSessionSharing(ctx, account, sessionID)
	if err == nil && in.Active && shared.Sharing.TeamID != teamID {
		// The mutation was accepted but the session is not bound to the team now (for example it closed
		// in between): saying so beats printing a successful share that shares nothing.
		return SharedTerminalSession{}, ErrTerminalSharingNotApplied
	}
	return shared, err
}
func (s *Service) EndTerminalSessionSharing(ctx context.Context, account, sessionID, operation string, expected uint64) (SharedTerminalSession, error) {
	// Personal owners can manage a Team grant on their Personal terminal, while
	// exact catalog authorization still fences terminals from other workspaces.
	current, err := s.TerminalSessionSharing(ctx, account, sessionID)
	if err != nil {
		return SharedTerminalSession{}, err
	}
	if !current.CanManage {
		return SharedTerminalSession{}, ErrTerminalSessionNotFound
	}
	stopped, err := s.stopTerminalCode(ctx, account, sessionID)
	if err != nil {
		return SharedTerminalSession{}, err
	}

	var team string
	workspaceSet, workspaceTeamID := machineaccess.WorkspaceTeam(ctx)
	if err := s.db.SQL().QueryRowContext(ctx, `SELECT team_id FROM team_resource_bindings WHERE resource_kind='terminal_session' AND resource_id=$1 AND owner_account=$2 AND (NOT $3::boolean OR $4::text IS NULL OR team_id=$4) ORDER BY active DESC LIMIT 1`, sessionID, account, workspaceSet, workspaceTeamID).Scan(&team); errors.Is(err, sql.ErrNoRows) {
		if stopped {
			return s.TerminalSessionSharing(ctx, account, sessionID)
		}
		return SharedTerminalSession{}, ErrTerminalSessionNotFound
	} else if err != nil {
		return SharedTerminalSession{}, err
	}
	if _, err := teams.NewService(s.db).EndTerminalSessionSharing(ctx, account, team, sessionID, operation, expected); err != nil && !(stopped && errors.Is(err, teams.ErrNotFound)) {
		return SharedTerminalSession{}, err
	}
	return s.TerminalSessionSharing(ctx, account, sessionID)
}
func (s *Service) RemoveTerminalParticipant(ctx context.Context, account, sessionID, target, operation string, expected uint64) (SharedTerminalSession, error) {
	// Personal owners can manage a Team grant on their Personal terminal, while
	// exact catalog authorization still fences terminals from other workspaces.
	current, err := s.TerminalSessionSharing(ctx, account, sessionID)
	if err != nil {
		return SharedTerminalSession{}, err
	}
	if !current.CanManage {
		return SharedTerminalSession{}, ErrTerminalSessionNotFound
	}

	// A guest who joined with the join code is a session of this terminal, not an account: removing
	// it deletes the session, which ends its connection at the next ticket check; no team is involved.
	removed, err := s.db.SQL().ExecContext(ctx, `DELETE FROM terminal_guest_sessions WHERE terminal_session_id=$1 AND id=$2`, sessionID, target)
	if err != nil {
		return SharedTerminalSession{}, err
	}
	if n, _ := removed.RowsAffected(); n > 0 {
		return s.TerminalSessionSharing(ctx, account, sessionID)
	}

	var team string
	workspaceSet, workspaceTeamID := machineaccess.WorkspaceTeam(ctx)
	if err := s.db.SQL().QueryRowContext(ctx, `SELECT team_id FROM team_resource_bindings WHERE resource_kind='terminal_session' AND resource_id=$1 AND active AND owner_account=$2 AND (NOT $3::boolean OR $4::text IS NULL OR team_id=$4)`, sessionID, account, workspaceSet, workspaceTeamID).Scan(&team); err != nil {
		return SharedTerminalSession{}, ErrTerminalSessionNotFound
	}
	if _, err := teams.NewService(s.db).RemoveTerminalParticipant(ctx, account, team, sessionID, target, operation, expected); err != nil {
		return SharedTerminalSession{}, err
	}
	return s.TerminalSessionSharing(ctx, account, sessionID)
}

// terminalDisplayState is the state people see. confirmed: the host said so just now, or in its fresh signed report;
// without that nothing promises running. It never overrides an accepted close request.
func terminalDisplayState(desired, runtime string, confirmed bool) string {
	switch {
	case terminalSessionRuntimeClosed(runtime):
		return "closed"
	case runtime == "failed" || runtime == "close_failed":
		return "failed"
	case desired != "open" || runtime == "closing":
		return "closing"
	case confirmed && runtime == "running":
		return "running"
	default:
		return "unavailable"
	}
}
