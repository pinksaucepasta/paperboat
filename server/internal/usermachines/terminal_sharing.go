package usermachines

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/machineaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"math"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/helperruntime"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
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
type SharedTerminalSession struct {
	CurrentDirectory  string               `json:"current_directory,omitempty"`
	ForegroundProcess string               `json:"foreground_process,omitempty"`
	ID                string               `json:"id"`
	Name              string               `json:"name"`
	Title             string               `json:"title"`
	Machine           string               `json:"machine"`
	StartedIn         string               `json:"started_in"`
	State             string               `json:"state"`
	DesiredState      string               `json:"desired_state"`
	RuntimeState      string               `json:"runtime_state"`
	LastActiveAt      *time.Time           `json:"last_active_at"`
	IsDefault         bool                 `json:"is_default"`
	CreatedAt         time.Time            `json:"created_at"`
	UpdatedAt         time.Time            `json:"updated_at"`
	ExpiresAt         *time.Time           `json:"expires_at,omitempty"`
	ClosedAt          *time.Time           `json:"closed_at,omitempty"`
	ClosedReason      string               `json:"closed_reason,omitempty"`
	Target            SharedTerminalTarget `json:"target"`
	OwnerAccount      string               `json:"owner_account"`
	// OwnerTeamID is the team that owns the session (set when it runs on a team machine in a team workspace); the
	// console offers recording by hand to its owner only when it is set.
	OwnerTeamID           string                `json:"owner_team_id,omitempty"`
	CanManage             bool                  `json:"can_manage"`
	Role                  string                `json:"role"`
	BrowserOnly           bool                  `json:"browser_only"`
	Sharing               SharedTerminalSharing `json:"sharing"`
	Participants          []SessionParticipant  `json:"participants"`
	ParticipantsAvailable bool                  `json:"participants_available"`
	Columns               *int                  `json:"columns,omitempty"`
	Rows                  *int                  `json:"rows,omitempty"`
	RuntimeGeneration     uint64                `json:"-"`
	// reportedParticipants is who the host's fresh signed report says is attached (nil without one).
	reportedParticipants []helperruntime.Participant
}

func (s *Service) TerminalSessionCatalog(ctx context.Context, account string) ([]SharedTerminalSession, error) {
	return s.terminalSessionCatalog(ctx, account, nil)
}

// terminalSessionCatalog is the account's catalog without live detail: every session, or only those in sessions.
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
const terminalInventoryQuery = `WITH browser_candidates AS (
 SELECT p.terminal_session_id id FROM terminal_browser_access_policies p
 JOIN user_machine_terminal_sessions target ON target.id=p.terminal_session_id
 JOIN users actor ON actor.id=$1 AND actor.status='active'
 WHERE target.owner_account<>$1 AND target.deleted_at IS NULL AND target.desired_state='open'
 AND target.runtime_state NOT IN ('closed','exited','deleted')
 AND (NOT $3::boolean OR ($4::text IS NOT NULL AND p.audience='team' AND p.team_id=$4))
 AND ((actor.email_verified AND p.audience='specific_emails' AND (lower(actor.primary_email)=ANY(p.allowed_emails) OR ('*@'||split_part(lower(actor.primary_email),'@',2))=ANY(p.allowed_emails)))
   OR (p.audience='team' AND team_paid_entitled(p.team_id) AND EXISTS(
    SELECT 1 FROM teams team
    JOIN team_members member ON member.team_id=team.team_id AND member.account_id=$1 AND member.active
    JOIN team_members owner_member ON owner_member.team_id=team.team_id AND owner_member.account_id=target.owner_account AND owner_member.active
    WHERE team.team_id=p.team_id AND team.deleted_at IS NULL AND NOT team.suspended)))

), own_machines AS MATERIALIZED (
 -- the account's own terminals, while it may use terminals on their machine: asked once per machine, not per terminal
 SELECT id FROM (SELECT DISTINCT user_machine_id id FROM user_machine_terminal_sessions WHERE owner_account=$1 AND deleted_at IS NULL AND ($2::text[] IS NULL OR id=ANY($2)) OFFSET 0) own
 WHERE machine_capability_allowed($1,own.id,'terminal')
), sessions AS (
 SELECT s.id,s.name,s.launch_cwd,s.desired_state,s.runtime_state,s.last_activity_at,s.closed_at,s.closed_reason,s.is_default,s.created_at,s.updated_at,s.owner_account,s.owner_team_id,'machine'::text kind,m.id target_id,m.alias target_name,m.id machine_id,m.environment_id,m.installation_generation,m.state,m.online,m.configured_capabilities @> ARRAY['terminal_host'] AND m.observed_capabilities @> ARRAY['terminal_host'] terminal_ready,coalesce(s.last_runtime_sync_at > now()-interval '15 minutes',false) host_confirmed,s.runtime_generation,s.runtime_participants FROM user_machine_terminal_sessions s JOIN user_machines m ON m.id=s.user_machine_id WHERE s.deleted_at IS NULL AND m.deleted_at IS NULL
 AND ((s.owner_account=$1 AND m.id IN (SELECT id FROM own_machines)) OR s.owner_account<>$1 AND (s.id IN (SELECT id FROM browser_candidates) OR s.id IN (SELECT b.resource_id FROM team_resource_bindings b
  JOIN team_members tm ON tm.team_id=b.team_id AND tm.account_id=$1 AND tm.active WHERE b.resource_kind='terminal_session' AND b.active))))
	 SELECT x.id,x.name,x.launch_cwd,x.desired_state,x.runtime_state,x.last_activity_at,x.closed_at,x.closed_reason,x.is_default,x.owner_account,x.kind,x.target_id,x.target_name,x.machine_id,x.environment_id,x.installation_generation,x.state,x.online,x.terminal_ready,x.host_confirmed,x.runtime_generation,x.runtime_participants,coalesce(b.team_id,''),coalesce(t.generation,0),r.role,x.owner_account=$1,EXISTS(SELECT 1 FROM team_terminal_session_grants ag WHERE ag.team_id=b.team_id AND ag.terminal_session_id=x.id AND ag.audience='all_members' AND ag.active),bc.id IS NOT NULL,x.created_at,x.updated_at,coalesce(x.owner_team_id,''),count(*) OVER()
	 FROM sessions x LEFT JOIN team_resource_bindings b ON b.resource_kind='terminal_session' AND b.resource_id=x.id AND b.active LEFT JOIN teams t ON t.team_id=b.team_id AND t.deleted_at IS NULL
	 LEFT JOIN browser_candidates bc ON bc.id=x.id
	 CROSS JOIN LATERAL (SELECT CASE WHEN x.owner_account=$1 THEN 'owner' ELSE coalesce(terminal_session_role($1,x.id),'') END role OFFSET 0) r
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

// terminalSessionInventory lists the catalog, with live detail unless sessions narrows it (their callers describe).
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
	// Runtime probes below must not hold a database snapshot open.
	tx, err := s.db.Pool().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	var total int
	// Closed sessions list newest closed first (a session closed without a timestamp counts from its last update);
	// the rest by name.
	order := "lower(x.name),x.id"
	if (opts.Closed != nil && *opts.Closed) || opts.State == "closed" {
		order = "coalesce(x.closed_at,x.updated_at) DESC,x.id"
	}
	rows, err := tx.Query(ctx, terminalInventoryQuery+" ORDER BY "+order+" LIMIT $11 OFFSET $12", append(args, opts.Limit, opts.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []SharedTerminalSession{}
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
		var reportedParticipants []byte
		var browserCandidate bool
		if err = rows.Scan(&v.ID, &v.Name, &v.StartedIn, &v.DesiredState, &runtimeState, &lastActive, &closedAt, &closedReason, &isDefault, &v.OwnerAccount, &v.Target.Kind, &v.Target.ID, &v.Target.Name, &v.Target.MachineID, &v.Target.EnvironmentID, &v.Target.MachineGeneration, &state, &online, &observedTerminal, &hostConfirmed, &reportedGeneration, &reportedParticipants, &v.Sharing.TeamID, &v.Sharing.Generation, &role, &v.CanManage, &allMembers, &browserCandidate, &v.CreatedAt, &v.UpdatedAt, &v.OwnerTeamID, &total); err != nil {
			rows.Close()
			return nil, 0, err
		}
		v.Machine = cleanTerminalMetadata(v.Target.Name, 128)
		v.StartedIn = cleanTerminalMetadata(v.StartedIn, 1024)
		v.RuntimeState = runtimeState
		v.ClosedReason = closedReason.String
		if closedAt.Valid {
			value := closedAt.Time
			v.ClosedAt = &value
		}
		v.IsDefault = isDefault
		v.State = terminalDisplayState(v.DesiredState, runtimeState, false, 0)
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
		if online && observedTerminal {
			v.Target.Status, v.Target.Reason = "ready", "ready"
			// The host's own signed report (its runtime observation) stands in for a live snapshot: a session
			// on a machine without an edge is running, not unavailable, at the generation it reported.
			if v.State == "unavailable" && runtimeState == "running" && hostConfirmed {
				v.State = "running"
				v.RuntimeGeneration = uint64(max(reportedGeneration.Int64, 0))
				// Unreadable means not reported (nil): the list then shows unavailable, never a wrong one.
				_ = json.Unmarshal(reportedParticipants, &v.reportedParticipants)
			}
		}
		v.Sharing.RecentOutputWarning = terminalRecentOutputWarning
		v.Sharing.Grants = []SharedTerminalGrant{}
		v.Participants = []SessionParticipant{}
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
		return nil, 0, err
	}
	rows.Close()
	// A page past the end has no row to carry the count.
	if total == 0 && opts.Offset > 0 {
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM ("+terminalInventoryQuery+") inventory", args...).Scan(&total); err != nil {
			return nil, 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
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
	out = authorized
	if sessions == nil && !opts.WithoutLiveMetadata {
		for index, observed := range s.describeTerminalPage(ctx, account, out) {
			if observed != nil {
				out[index] = *observed
			}
		}
	}

	return out, total, nil
}

// Live metadata is optional enrichment of an already-authorized page. The BFF
// allows ten seconds for the whole request; a two-second page budget leaves room
// for authorization/database reads and returns unavailable rows on slow hosts. It
// stays under the route-health slow threshold (3 s, httpapi.routeHealthSlow), so one
// unreachable machine does not make every console poll count as a slow request.
const terminalInventoryObservationBudget = 2 * time.Second
const terminalInventoryObservationConcurrency = 4

// The page rows are already authorized: describe them as they are instead of looking each one up again
// (that per-row catalog query made a 50-row page cost ~550 queries).
func (s *Service) describeTerminalPage(ctx context.Context, account string, items []SharedTerminalSession) []*SharedTerminalSession {
	out := make([]*SharedTerminalSession, len(items))
	page, err := s.loadTerminalPage(ctx, items)
	if err != nil {
		return out // the listed rows, without live detail
	}
	groups := page.groups(items)
	for _, described := range boundedTerminalInventoryObservations(ctx, groups, func(ctx context.Context, group []int) (map[int]*SharedTerminalSession, error) {
		return s.describeTerminalGroup(ctx, account, items, group, page), nil
	}) {
		if described != nil {
			for index, item := range *described {
				out[index] = item
			}
		}
	}
	return out
}

// groups are the rows one host request can answer: sessions of one machine, owner and launch workspace, which one
// credential covers. Every other row is its own group.
func (p terminalPage) groups(items []SharedTerminalSession) [][]int {
	var out [][]int
	open := map[string]int{}
	for index, item := range items {
		key := item.Target.MachineID + "\x00" + item.OwnerAccount + "\x00" + p.launch[item.ID]
		at, found := open[key]
		batch := !item.BrowserOnly && p.ingress[item.Target.EnvironmentID] != "" && p.launch[item.ID] != ""
		if batch && found && len(out[at]) < terminalprotocol.MaxSnapshotSessions {
			out[at] = append(out[at], index)
			continue
		}
		if batch {
			open[key] = len(out)
		}
		out = append(out, []int{index})
	}
	return out
}

func (s *Service) describeTerminalGroup(ctx context.Context, account string, items []SharedTerminalSession, group []int, page terminalPage) map[int]*SharedTerminalSession {
	if len(group) > 1 {
		ids := make([]string, len(group))
		for at, index := range group {
			ids[at] = items[index].ID
		}
		first := items[group[0]]
		token, err := s.terminalSnapshotCredential(ctx, first, page, terminalprotocol.SnapshotsHash(ids))
		if err == nil { // without an answer each row asks for itself below, and keeps its grants either way
			page.live, _ = s.controlRuntime.TerminalSnapshots(ctx, page.ingress[first.Target.EnvironmentID], token, ids, newID("operation"))
		}
	}
	out := make(map[int]*SharedTerminalSession, len(group))
	for _, index := range group {
		if described, err := s.describeTerminalSession(ctx, account, items[index], page); err == nil || described.ID != "" { // a row whose live state was not stored keeps its grants
			out[index] = &described
		}
	}
	return out
}

// terminalSnapshotCredential is the control plane's operator credential for item's session and, with a request
// hash, for the sessions that hash names.
func (s *Service) terminalSnapshotCredential(ctx context.Context, item SharedTerminalSession, page terminalPage, requestHash string) (string, error) {
	now := s.now().UTC()
	return s.signTerminalCredential(ctx, mint.CredentialInput{Issuer: s.issuer, Audience: "paperboat-machine", Subject: item.OwnerAccount, JTI: newID("token"), IssuedAt: now, ExpiresAt: now.Add(time.Minute), CredentialClass: "terminal_operation", Scopes: []string{"terminal:operate"}, EnvironmentID: item.Target.EnvironmentID, MachineID: item.Target.MachineID, UserID: item.OwnerAccount, CLIClientSessionID: "control-plane", SessionID: item.ID, RequestHash: requestHash}, page.launch[item.ID], page.validate(ctx, s))
}

// terminalPage is what describing a page of terminals reads from the database, once for the page: the sharing
// grants of every session and the runtime ingress of every machine environment. Read per row it was the
// catalog's N+1 (about 9 queries a session, 104 for the perf solo account's page; S3).
type terminalPage struct {
	grants  map[string][]SharedTerminalGrant        // session -> grants of its sharing team, by audience and account
	ingress map[string]string                       // environment -> runtime ingress URL; absent: unavailable
	launch  map[string]string                       // session -> launch workspace (personal or team)
	live    map[string]helperruntime.SnapshotResult // session -> the host's batched answer
	// validated memoizes the team membership checks of the page's credentials (owner|team -> result).
	validated *sync.Map
}

func (s *Service) loadTerminalPage(ctx context.Context, items []SharedTerminalSession) (terminalPage, error) {
	page := terminalPage{grants: map[string][]SharedTerminalGrant{}, ingress: map[string]string{}, launch: map[string]string{}, validated: &sync.Map{}}
	team := map[string]string{}
	var shared []string
	for _, item := range items {
		if !item.BrowserOnly && item.Sharing.TeamID != "" {
			team[item.ID] = item.Sharing.TeamID
			shared = append(shared, item.ID)
		}
	}
	if len(shared) > 0 {
		rows, err := s.db.SQL().QueryContext(ctx, `SELECT terminal_session_id,team_id,audience,coalesce(account_id,''),role,active,generation
 FROM team_terminal_session_grants WHERE terminal_session_id=ANY($1) ORDER BY terminal_session_id,audience,account_id`, shared)
		if err != nil {
			return page, err
		}
		for rows.Next() {
			var session, teamID string
			var g SharedTerminalGrant
			if err := rows.Scan(&session, &teamID, &g.Audience, &g.AccountID, &g.Role, &g.Active, &g.Generation); err != nil {
				return page, errors.Join(err, rows.Close())
			}
			if team[session] == teamID {
				page.grants[session] = append(page.grants[session], g)
			}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return page, err
		}
	}
	if s.controlSigner == nil {
		return page, nil
	}
	seen := map[string]bool{}
	var sessions, machines, environments []string
	for _, item := range items {
		environment := item.Target.EnvironmentID
		if item.BrowserOnly || item.Target.Status != "ready" {
			continue
		}
		sessions, machines = append(sessions, item.ID), append(machines, item.Target.MachineID)
		if !seen[environment] {
			seen[environment] = true
			environments = append(environments, environment)
		}
	}
	if len(environments) > 0 {
		routes, err := s.db.Queries().ListActiveHelperRouteHostsForEnvironments(ctx, environments)
		if err != nil {
			return page, err
		}
		hosts := make(map[string]string, len(routes))
		for _, route := range routes {
			hosts[route.EnvironmentID] = route.PublicHost
		}
		ingress, err := runtimeattachment.IngressURLs(ctx, s.db, hosts)
		if err != nil {
			return page, err
		}
		for environment, found := range ingress {
			if found.Err == nil {
				page.ingress[environment] = found.URL
			}
		}
	}
	if len(sessions) > 0 {
		launch, err := s.terminalLaunchWorkspaces(ctx, sessions, machines)
		if err != nil {
			return page, err
		}
		page.launch = launch
	}
	return page, nil
}

// validate is workspace.Validate, once per owner and team for the page.
func (p terminalPage) validate(ctx context.Context, s *Service) func(user, team string) error {
	check := s.validateWorkspace(ctx)
	return func(user, team string) error {
		key := user + "\x00" + team
		if result, ok := p.validated.Load(key); ok {
			err, _ := result.(error)
			return err
		}
		err := check(user, team)
		p.validated.Store(key, err)
		return err
	}
}

// terminalInventoryObservations is the catalog's live detail for ids (one query for the rows, one page context),
// in the order of ids; nil where a session is not in the account's catalog or could not be described.
func (s *Service) terminalInventoryObservations(ctx context.Context, account string, ids []string) []*SharedTerminalSession {
	out := make([]*SharedTerminalSession, len(ids))
	if len(ids) == 0 {
		return out
	}
	items, err := s.terminalSessionCatalog(ctx, account, ids)
	if err != nil {
		return out
	}
	described := s.describeTerminalPage(ctx, account, items)
	byID := make(map[string]*SharedTerminalSession, len(items))
	for index, item := range items {
		if described[index] != nil {
			byID[item.ID] = described[index]
		}
	}
	for index, id := range ids {
		out[index] = byID[id]
	}
	return out
}
func boundedTerminalInventoryObservations[T, R any](ctx context.Context, ids []T, observe func(context.Context, T) (R, error)) []*R {
	out := make([]*R, len(ids))
	if len(ids) == 0 {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, terminalInventoryObservationBudget)
	defer cancel()
	jobs := make(chan int)
	var workers sync.WaitGroup
	for worker := 0; worker < terminalInventoryObservationConcurrency && worker < len(ids); worker++ {
		workers.Add(1)
		go func() {
			defer safego.Report()
			defer workers.Done()
			for index := range jobs {
				if ctx.Err() != nil {
					return
				}
				if observed, err := observe(ctx, ids[index]); err == nil {
					out[index] = &observed
				}
			}
		}()
	}
dispatch:
	for index := range ids {
		select {
		case jobs <- index:
		case <-ctx.Done():
			break dispatch
		}
	}
	close(jobs)
	workers.Wait()
	return out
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
		return item, ErrTerminalSessionNotFound
	}
	page, err := s.loadTerminalPage(ctx, []SharedTerminalSession{item})
	if err != nil {
		return item, err
	}
	return s.describeTerminalSession(ctx, account, item, page)
}

func (s *Service) observeTerminal(ctx context.Context, item SharedTerminalSession, page terminalPage, ingress string) (helperruntime.Snapshot, error) {
	if answered, found := page.live[item.ID]; found {
		return answered.Snapshot, answered.Err
	}
	if err := ctx.Err(); err != nil { // the page's budget is spent
		return helperruntime.Snapshot{}, err
	}
	token, err := s.terminalSnapshotCredential(ctx, item, page, "")
	if err != nil {
		return helperruntime.Snapshot{}, err
	}
	return s.controlRuntime.Terminal(ctx, ingress, token, "snapshot", item.ID, newID("operation"))
}

// describeTerminalSession adds grants and live host metadata to an authorized catalog row.
func (s *Service) describeTerminalSession(ctx context.Context, account string, item SharedTerminalSession, page terminalPage) (SharedTerminalSession, error) {
	sessionID := item.ID
	if item.BrowserOnly {
		decision, decisionErr := s.ResolveTerminalBrowserRole(ctx, account, sessionID)
		if decisionErr != nil {
			return SharedTerminalSession{}, ErrTerminalSessionNotFound
		}
		if observed, observeErr := s.SnapshotTerminalForBrowser(ctx, decision); observeErr == nil {
			projectTerminalIdentification(&item, observed.Snapshot)
		} else {
			supportreport.CaptureFromContext(ctx, "paperboat-server", "http_terminal", "service_error", "terminal_host_unavailable", observeErr)
		}
		return item, nil
	}
	all := false
	for _, g := range page.grants[sessionID] {
		if item.CanManage || g.Audience == "all_members" || g.AccountID == account {
			item.Sharing.Grants = append(item.Sharing.Grants, g)
		}
		if g.Audience == "all_members" && g.Active {
			all = true
		}
	}
	if all {
		item.Sharing.Audience = "all_members"
	}
	if item.Target.Status != "ready" {
		return item, nil
	}
	httpIngressURL, found := page.ingress[item.Target.EnvironmentID]
	if _, launched := page.launch[item.ID]; !found || !launched || s.controlSigner == nil {
		// No edge to look through: the host's fresh signed report says who is attached (the state stays the
		// report's "running").
		if item.reportedParticipants != nil {
			s.setParticipants(ctx, account, &item, item.reportedParticipants)
		}
		return item, nil
	}
	snap, err := s.observeTerminal(ctx, item, page, httpIngressURL)
	if err != nil {
		// A live look that failed outweighs the host's earlier report: it no longer promises running.
		item.State = terminalDisplayState(item.DesiredState, item.RuntimeState, false, 0)
		if helperruntime.IsSessionUnknown(err) {
			if closed, markErr := s.markConfirmedTerminalSessionAbsent(ctx, item.ID); markErr == nil && closed {
				item.RuntimeState, item.State = "closed", terminalDisplayState(item.DesiredState, "closed", true, 0)
				item.ClosedReason = terminalClosedHostGone
			}
		}
		return item, nil
	}
	var closedAt sql.NullTime
	if err = s.db.SQL().QueryRowContext(ctx, `UPDATE user_machine_terminal_sessions SET runtime_state=$2,runtime_generation=CASE WHEN coalesce(runtime_generation,0)<=$6::bigint THEN nullif($6::bigint,0) ELSE runtime_generation END,closed_at=CASE WHEN $2 IN ('closed','exited','deleted') THEN coalesce(closed_at,now()) ELSE NULL END,closed_reason=`+terminalSnapshotClosedReasonSQL+`,launch_cwd=coalesce(nullif($3,''),launch_cwd),last_runtime_sync_at=now(),last_runtime_sequence=$4,last_activity_at=CASE WHEN $5::timestamptz IS NULL THEN last_activity_at ELSE greatest(coalesce(last_activity_at,$5),$5) END,updated_at=now() WHERE id=$1 RETURNING closed_at,desired_state,coalesce(closed_reason,'')`, item.ID, snap.State, cleanTerminalMetadata(snap.CWD, 1024), int64(snap.LatestSequence), snap.LastActiveAt, int64(min(snap.Generation, math.MaxInt64))).Scan(&closedAt, &item.DesiredState, &item.ClosedReason); err != nil {
		return item, err
	}
	item.ExpiresAt = terminalSessionExpiresAt(snap.State, closedAt)
	projectTerminalIdentification(&item, snap)
	if snap.LastActiveAt != nil {
		value := snap.LastActiveAt.UTC()
		item.LastActiveAt = &value
	}
	s.setParticipants(ctx, account, &item, snap.Participants)
	item.RuntimeState = snap.State
	item.State = terminalDisplayState(item.DesiredState, snap.State, true, len(item.Participants))
	item.RuntimeGeneration = snap.Generation
	if snap.State == "closed" || snap.State == "exited" || snap.State == "deleted" {
		item.Sharing = SharedTerminalSharing{Audience: "none", Grants: []SharedTerminalGrant{}, RecentOutputWarning: terminalRecentOutputWarning}
		item.Participants = []SessionParticipant{}
	}
	return item, nil
}

// setParticipants names the live attachments, from a live snapshot or the host's report.
func (s *Service) setParticipants(ctx context.Context, account string, item *SharedTerminalSession, live []helperruntime.Participant) {
	var err error
	item.Participants, err = s.describeParticipants(ctx, account, item.OwnerAccount, item.ID, live)
	if err != nil {
		// Names are a courtesy: the live list must not disappear because they could not be resolved.
		supportreport.CaptureFromContext(ctx, "paperboat-server", "http_terminal", "service_error", "terminal_host_unavailable", err)
		item.Participants = make([]SessionParticipant, 0, len(live))
		for _, participant := range live {
			item.Participants = append(item.Participants, SessionParticipant{Participant: participant, Kind: "member"})
		}
	}
	item.ParticipantsAvailable = true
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

// Runtime identification is observed live; durable names and launch paths stay distinct.
func projectTerminalIdentification(item *SharedTerminalSession, snapshot helperruntime.Snapshot) {
	item.Title = cleanTerminalMetadata(snapshot.Title, 128)
	item.CurrentDirectory = cleanTerminalMetadata(snapshot.CurrentDirectory, 1024)
	item.ForegroundProcess = cleanTerminalMetadata(snapshot.ForegroundProcess, 128)
	item.Columns, item.Rows = nil, nil
	if snapshot.Dimensions.Columns > 0 && snapshot.Dimensions.Rows > 0 { // 0x0: the host has applied no size yet
		columns, rows := int(snapshot.Dimensions.Columns), int(snapshot.Dimensions.Rows)
		item.Columns, item.Rows = &columns, &rows
	}
}

// A live snapshot never overrides an accepted close request. Readiness is
// distinct from process lifecycle; absent observations cannot promise Running.
func terminalDisplayState(desired, runtime string, observed bool, participants int) string {
	if terminalSessionRuntimeClosed(runtime) {
		return "closed"
	}
	if runtime == "failed" || runtime == "close_failed" {
		return "failed"
	}
	if desired != "open" || runtime == "closing" {
		return "closing"
	}
	if observed && (runtime == "running" || runtime == "attached" || runtime == "detached") {
		if participants > 0 {
			return "attached"
		}
		return "detached"
	}
	return "unavailable"
}
