package usermachines

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/viewerallow"
)

var (
	ErrTerminalBrowserPolicyInvalid                   = errors.New("terminal browser access policy is invalid")
	ErrTerminalBrowserPolicyConflict                  = errors.New("terminal browser access policy changed; refresh before retrying")
	ErrTerminalBrowserInteractionConfirmationRequired = errors.New("interactive terminal access requires explicit confirmation")
	ErrTerminalBrowserSessionClosed                   = errors.New("terminal session is closed or unavailable")
)

type TerminalBrowserRole string

const (
	TerminalBrowserRoleOwner       TerminalBrowserRole = "owner"
	TerminalBrowserRoleViewer      TerminalBrowserRole = "viewer"
	TerminalBrowserRoleInteractive TerminalBrowserRole = "interactive"
	// terminalPolicyNone is terminal_policy_role's answer for somebody the access policy keeps out.
	terminalPolicyNone TerminalBrowserRole = "none"
)

// TerminalBrowserAccessPolicy is owner-managed browser access for one exact
// terminal. It grants no team, machine, ENV, SSH, or native access.
type TerminalBrowserAccessPolicy struct {
	TerminalSessionID string    `json:"terminal_session_id"`
	Audience          string    `json:"audience"`
	TeamID            string    `json:"team_id,omitempty"`
	AllowedEmails     []string  `json:"allowed_emails"`
	InteractiveEmails []string  `json:"interactive_emails"`
	Generation        uint64    `json:"generation"`
	UpdatedAt         time.Time `json:"updated_at"`
	// WorkspacePolicy is what the access policy decides of this terminal's sharing.
	WorkspacePolicy TerminalWorkspacePolicy `json:"workspace_policy"`
}

// TerminalWorkspacePolicy is the access policy's part in sharing one terminal: whom it may be shared with
// (terminal_sharing), and what terminal_watch and terminal_control rules make of the people it is shared with.
type TerminalWorkspacePolicy struct {
	Sharing string `json:"sharing"` // anyone, emails or off
	// CanType are who types in it once its team may join, as a rule's src names them ("group:devs", "role:admin", "*").
	CanType []string `json:"can_type"`
	// Everyone is what rules for everybody leave people: viewer (only watch), none, or "" (no rule).
	Everyone string `json:"everyone"`
	// People are the allowed addresses rules leave less than that, each with viewer or none.
	People map[string]string `json:"people"`
	// Undecided are the allowed entries that are nobody's in the opener's teams (a domain, an address outside): deny rules
	// for some people may still leave whoever comes less, which only their joining shows.
	Undecided []string `json:"undecided"`
}

// terminalWorkspacePolicy reads it for the terminal's opener. '*' is an account nobody has: only rules for everybody match it.
func (s *Service) terminalWorkspacePolicy(ctx context.Context, p TerminalBrowserAccessPolicy) (TerminalWorkspacePolicy, error) {
	out := TerminalWorkspacePolicy{CanType: []string{}, People: map[string]string{}, Undecided: []string{}}
	var people []string
	err := s.db.Pool().QueryRow(ctx, `WITH terminal AS (SELECT s.id,s.owner_account,s.user_machine_id,coalesce(nullif($2,''),s.owner_team_id) team FROM user_machine_terminal_sessions s WHERE s.id=$1),
 everyone AS (SELECT coalesce(terminal_policy_role('*',t.id,NULL),'') AS role FROM terminal t),
 members AS (SELECT m.account_id,CASE WHEN o.owner_account=m.account_id THEN 'owner' ELSE m.role END AS role FROM terminal t JOIN teams o ON o.team_id=t.team JOIN team_members m ON m.team_id=o.team_id AND m.active AND m.account_id<>t.owner_account),
 rules AS (SELECT DISTINCT w.id AS policy,r.subject_kind,r.subject_id FROM terminal t JOIN workspace_policies w ON w.team_id=t.team JOIN workspace_policy_rules r ON r.policy_id=w.id AND r.action='terminal_control' AND NOT r.deny
  WHERE r.target_kind='all_machines' OR (r.target_kind='machine' AND r.target_id=t.user_machine_id)
   OR (r.target_kind='tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id=w.id AND tg.tag=r.target_id AND tg.machine_id=t.user_machine_id)))
SELECT terminal_sharing_mode(t.id,terminal_policy_teams(t.id)),e.role,
 -- only rules that still give typing to somebody, whatever other rules deny
 ARRAY(SELECT CASE r.subject_kind WHEN 'all' THEN '*' WHEN 'role' THEN 'role:'||r.subject_id WHEN 'account' THEN 'user:'||(SELECT u.primary_email FROM users u WHERE u.id=r.subject_id) ELSE r.subject_id END
  FROM rules r WHERE e.role='' AND EXISTS(SELECT 1 FROM members m WHERE (r.subject_kind='all' OR (r.subject_kind='account' AND r.subject_id=m.account_id)
   OR (r.subject_kind='role' AND (r.subject_id IN ('member',m.role) OR (r.subject_id='admin' AND m.role='owner')))
   OR (r.subject_kind='group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id=r.policy AND g.group_name=r.subject_id AND g.account_id=m.account_id)))
   AND terminal_policy_role(m.account_id,t.id,t.team)='interactive') ORDER BY 1),
 -- people who share a team with the opener: nobody learns here who has an account
 ARRAY(SELECT x FROM unnest($3::text[]) a JOIN users u ON canonical_email_address(u.primary_email)=canonical_email_address(a) AND lower(u.primary_email)=a AND u.email_verified
  CROSS JOIN LATERAL (SELECT terminal_policy_role(u.id,t.id,NULL) AS role) d CROSS JOIN LATERAL unnest(ARRAY[a,d.role]) WITH ORDINALITY o(x,n)
  WHERE d.role IS NOT NULL AND d.role<>e.role AND EXISTS(SELECT 1 FROM team_members mine JOIN team_members theirs USING(team_id) WHERE mine.account_id=t.owner_account AND mine.active AND theirs.account_id=u.id AND theirs.active) ORDER BY a,n),
 ARRAY(SELECT a FROM unnest($3::text[]) WITH ORDINALITY allowed(a,n) WHERE EXISTS(SELECT 1 FROM workspace_policies w
   JOIN workspace_policy_rules r ON r.policy_id=w.id AND r.action IN ('terminal_watch','terminal_control') AND r.deny AND r.subject_kind<>'all'
   JOIN team_resource_bindings b ON b.team_id=w.team_id AND b.resource_kind='machine' AND b.resource_id=t.user_machine_id AND b.active
   WHERE w.team_id=ANY(terminal_policy_teams(t.id)) AND (r.target_kind='all_machines' OR (r.target_kind='machine' AND r.target_id=t.user_machine_id)
    OR (r.target_kind='tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id=w.id AND tg.tag=r.target_id AND tg.machine_id=t.user_machine_id))))
  AND NOT EXISTS(SELECT 1 FROM team_members mine JOIN team_members theirs USING(team_id) JOIN users u ON u.id=theirs.account_id
   WHERE mine.account_id=t.owner_account AND mine.active AND theirs.active AND lower(u.primary_email)=a AND u.email_verified) ORDER BY n)
FROM terminal t CROSS JOIN everyone e`, p.TerminalSessionID, p.TeamID, p.AllowedEmails).Scan(&out.Sharing, &out.Everyone, &out.CanType, &people, &out.Undecided)
	for i := 0; i+1 < len(people); i += 2 {
		out.People[people[i]] = people[i+1]
	}
	return out, err
}

type TerminalBrowserAccessPolicyMutation struct {
	ExpectedGeneration       uint64   `json:"expected_generation"`
	Audience                 string   `json:"audience"`
	TeamID                   string   `json:"team_id,omitempty"`
	AllowedEmails            []string `json:"allowed_emails,omitempty"`
	InteractiveEmails        []string `json:"interactive_emails,omitempty"`
	ConfirmInteractiveAccess bool     `json:"confirm_interactive_access"`
}

// TerminalBrowserDecision is an exact, current server decision for a browser
// attachment. ProcessGeneration is deliberately absent: the control plane
// must fetch it from the current host snapshot before minting a host token.
type TerminalBrowserDecision struct {
	GuestSessionID string `json:"-"`
	AccountID      string `json:"account_id"`
	OwnerAccountID string `json:"owner_account_id"`
	// MachineAccountID is the machine's own account (it differs from the shell's owner on a team-owned machine):
	// its endpoint certificate, and so the transport root a browser pins, belong to that account.
	MachineAccountID     string              `json:"-"`
	WorkspaceID          string              `json:"workspace_id"`
	SessionID            string              `json:"terminal_session_id"`
	MachineID            string              `json:"machine_id"`
	EnvironmentID        string              `json:"environment_id"`
	HostWSSURL           string              `json:"host_wss_url,omitempty"`
	EdgeNodeID           string              `json:"-"`
	EdgeProcessEpoch     string              `json:"-"`
	Role                 TerminalBrowserRole `json:"role"`
	PolicyGeneration     uint64              `json:"policy_generation"`
	TeamID               string              `json:"team_id,omitempty"`
	TeamGeneration       uint64              `json:"team_generation,omitempty"`
	MembershipGeneration uint64              `json:"membership_generation,omitempty"`
	BindingGeneration    uint64              `json:"binding_generation,omitempty"`
}

// TerminalBrowserRuntimeSnapshot is returned only after rechecking the
// account's current policy. Generation is the authoritative host PTY process
// generation used when a future gateway issues browser_terminal_operation.
type TerminalBrowserRuntimeSnapshot struct {
	State      string
	Generation uint64
}

func (s *Service) TerminalBrowserAccessPolicy(ctx context.Context, accountID, sessionID string) (TerminalBrowserAccessPolicy, error) {
	var policy TerminalBrowserAccessPolicy
	err := s.db.Pool().QueryRow(ctx, `
SELECT p.terminal_session_id,p.audience,coalesce(p.team_id,''),p.allowed_emails,
       p.interactive_emails,p.generation,p.updated_at
FROM terminal_browser_access_policies p
JOIN user_machine_terminal_sessions s ON s.id=p.terminal_session_id
WHERE p.terminal_session_id=$1 AND s.owner_account=$2 AND s.deleted_at IS NULL
 AND machine_capability_allowed(s.owner_account,s.user_machine_id,'terminal')`, sessionID, accountID).
		Scan(&policy.TerminalSessionID, &policy.Audience, &policy.TeamID, &policy.AllowedEmails,
			&policy.InteractiveEmails, &policy.Generation, &policy.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
		return TerminalBrowserAccessPolicy{}, ErrTerminalSessionNotFound
	}
	if err != nil {
		return TerminalBrowserAccessPolicy{}, err
	}
	if policy.AllowedEmails == nil {
		policy.AllowedEmails = []string{}
	}
	if policy.InteractiveEmails == nil {
		policy.InteractiveEmails = []string{}
	}
	policy.WorkspacePolicy, err = s.terminalWorkspacePolicy(ctx, policy)
	return policy, err
}

func (s *Service) SetTerminalBrowserAccessPolicy(ctx context.Context, accountID, sessionID string, mutation TerminalBrowserAccessPolicyMutation) (TerminalBrowserAccessPolicy, error) {
	requested, err := normalizeTerminalBrowserPolicy(sessionID, mutation)
	if err != nil {
		return TerminalBrowserAccessPolicy{}, err
	}
	var saved TerminalBrowserAccessPolicy
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var ownerID string
		if err := tx.QueryRow(ctx, `SELECT owner_account FROM user_machine_terminal_sessions WHERE id=$1 AND deleted_at IS NULL
 AND machine_capability_allowed(owner_account,user_machine_id,'terminal') FOR UPDATE`, sessionID).Scan(&ownerID); errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
			return ErrTerminalSessionNotFound
		} else if err != nil {
			return err
		}
		if ownerID != accountID {
			return ErrTerminalSessionNotFound
		}

		current, err := readTerminalBrowserPolicyTx(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		if mutation.ExpectedGeneration != current.Generation {
			return ErrTerminalBrowserPolicyConflict
		}
		if requested.Audience == "team" {
			var associated bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(
 SELECT 1 FROM teams t
 JOIN team_members owner_member ON owner_member.team_id=t.team_id AND owner_member.account_id=$3 AND owner_member.active
 WHERE t.team_id=$1 AND t.deleted_at IS NULL AND NOT t.suspended AND team_paid_entitled(t.team_id)
 AND EXISTS(SELECT 1 FROM user_machine_terminal_sessions target WHERE target.id=$2 AND target.owner_account=$3 AND target.deleted_at IS NULL)
)`, requested.TeamID, sessionID, accountID).Scan(&associated); err != nil {
				return err
			}
			if !associated {
				return ErrTerminalSessionNotFound
			}
		}
		if requested.Audience != "owner" {
			if err = teams.CheckTerminalSharingTx(ctx, tx, sessionID, requested.TeamID, false); err != nil {
				return err
			}
		}

		addsInteractive := false
		for _, email := range requested.InteractiveEmails {
			if !slices.Contains(current.InteractiveEmails, email) {
				addsInteractive = true
				break
			}
		}
		if addsInteractive && !mutation.ConfirmInteractiveAccess {
			return ErrTerminalBrowserInteractionConfirmationRequired
		}
		if terminalBrowserPoliciesEqual(current, requested) {
			saved = current
			return nil
		}
		if current.Generation >= 9007199254740991 {
			return ErrTerminalBrowserPolicyConflict
		}
		generation := current.Generation + 1
		if _, err = tx.Exec(ctx, `UPDATE terminal_browser_access_policies
SET audience=$2,team_id=nullif($3,''),allowed_emails=$4,
    interactive_emails=$5,generation=$6,updated_at=now()
WHERE terminal_session_id=$1 AND generation=$7`, sessionID, requested.Audience, requested.TeamID,
			requested.AllowedEmails, requested.InteractiveEmails, generation, current.Generation); err != nil {
			return err
		}
		saved = requested
		saved.Generation = generation
		saved.UpdatedAt = s.now().UTC()
		if s.audit != nil {
			if err = s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: accountID, ActorType: audit.ActorUser,
				EventType: "terminal.browser_access_changed", ResourceType: "terminal_session", ResourceID: sessionID,
				Metadata: map[string]any{"audience": requested.Audience, "generation": generation,
					"allowed_email_count": len(requested.AllowedEmails), "interactive_email_count": len(requested.InteractiveEmails)}}); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, ErrTerminalSessionNotFound) || errors.Is(err, ErrTerminalBrowserPolicyConflict) || errors.Is(err, ErrTerminalBrowserInteractionConfirmationRequired) || errors.Is(err, ErrTerminalBrowserPolicyInvalid) {
		return TerminalBrowserAccessPolicy{}, err
	}
	if err != nil {
		return TerminalBrowserAccessPolicy{}, err
	}
	saved.WorkspacePolicy, err = s.terminalWorkspacePolicy(ctx, saved)
	return saved, err
}

// ResolveTerminalBrowserRole is the account's current role on the terminal. Like a native connect it asks whether the
// terminal's owner may use `terminal` on the machine now: without that neither they nor anyone they shared it with
// has a role, and a member of the team it is shared with needs that team's SSO sign-in (teams.ErrSSORequired). Open
// connections are checked with it every 2 s (browserterminal.ServeEdgeControl).
func (s *Service) ResolveTerminalBrowserRole(ctx context.Context, accountID, sessionID string) (TerminalBrowserDecision, error) {
	var decision TerminalBrowserDecision
	var actorEmail, audience, desiredState, runtimeState string
	var actorVerified, actorIsOwner, member, teamPaid, signedIn, ownerMember bool
	var allowed, interactive []string
	var decided TerminalBrowserRole // by the access policy; "" leaves it to the opener
	err := s.db.Pool().QueryRow(ctx, `
SELECT s.id,s.owner_account,m.user_id,coalesce(s.owner_team_id,'personal'),m.id,m.environment_id,s.desired_state,s.runtime_state,
       actor.primary_email,actor.email_verified,
       p.audience,coalesce(p.team_id,''),p.allowed_emails,p.interactive_emails,p.generation,
       (s.owner_account=actor.id),
       coalesce(tm.active,false),coalesce(team_paid_entitled(p.team_id),false),coalesce(team_member_sso_ok(p.team_id,actor.id),false),coalesce(t.generation,0),coalesce(tm.membership_generation,0),coalesce(b.generation,0),coalesce(owner_member.active,false),
       CASE WHEN s.owner_account=actor.id THEN '' ELSE coalesce(terminal_policy_role(actor.id,s.id,CASE WHEN p.audience='team' THEN p.team_id END),'') END
FROM user_machine_terminal_sessions s
JOIN user_machines m ON m.id=s.user_machine_id AND m.deleted_at IS NULL AND m.revoked_at IS NULL
JOIN users owner ON owner.id=s.owner_account AND owner.status='active'
JOIN users actor ON actor.id=$2 AND actor.status='active'
JOIN terminal_browser_access_policies p ON p.terminal_session_id=s.id
LEFT JOIN teams t ON t.team_id=p.team_id AND t.deleted_at IS NULL AND NOT t.suspended
LEFT JOIN team_members tm ON tm.team_id=p.team_id AND tm.account_id=actor.id AND tm.active
LEFT JOIN team_members owner_member ON owner_member.team_id=p.team_id AND owner_member.account_id=s.owner_account AND owner_member.active
LEFT JOIN team_resource_bindings b ON b.team_id=p.team_id AND b.resource_kind='terminal_session' AND b.resource_id=s.id AND b.owner_account=s.owner_account AND b.active
WHERE s.id=$1 AND s.deleted_at IS NULL AND machine_capability_allowed(s.owner_account,m.id,'terminal')`, sessionID, accountID).Scan(
		&decision.SessionID, &decision.OwnerAccountID, &decision.MachineAccountID, &decision.WorkspaceID, &decision.MachineID, &decision.EnvironmentID, &desiredState, &runtimeState,
		&actorEmail, &actorVerified, &audience, &decision.TeamID, &allowed, &interactive, &decision.PolicyGeneration,
		&actorIsOwner, &member, &teamPaid, &signedIn, &decision.TeamGeneration, &decision.MembershipGeneration, &decision.BindingGeneration, &ownerMember, &decided)
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
		return TerminalBrowserDecision{}, ErrTerminalSessionNotFound
	}
	if err != nil {
		return TerminalBrowserDecision{}, err
	}
	decision.AccountID = accountID
	if actorIsOwner {
		decision.Role = TerminalBrowserRoleOwner
	} else {
		verifiedEmail, emailOK := viewerallow.Terminal.Email(actorEmail)
		if audience == "team" && member && ownerMember && teamPaid && decision.TeamID != "" && decision.TeamGeneration > 0 {
			if !signedIn {
				return TerminalBrowserDecision{}, teams.ErrSSORequired
			}
			decision.Role = TerminalBrowserRoleViewer
		} else if actorVerified && emailOK {
			switch audience {
			case "specific_emails":
				if viewerallow.Terminal.Allows(allowed, verifiedEmail) {
					decision.Role = TerminalBrowserRoleViewer
				}
			}
		}
		if decision.Role == TerminalBrowserRoleViewer && actorVerified && emailOK && slices.Contains(interactive, verifiedEmail) {
			decision.Role = TerminalBrowserRoleInteractive
		}
		if decision.Role != "" && decided != "" {
			decision.Role = decided
		}
		if decision.Role == "" || decision.Role == terminalPolicyNone {
			return TerminalBrowserDecision{}, ErrTerminalSessionNotFound
		}
	}

	if desiredState != "open" || terminalSessionRuntimeClosed(runtimeState) || runtimeState == "closing" || runtimeState == "failed" || runtimeState == "close_failed" {
		if actorIsOwner {
			return TerminalBrowserDecision{}, ErrTerminalBrowserSessionClosed
		}
		return TerminalBrowserDecision{}, ErrTerminalSessionNotFound
	}
	return s.completeTerminalBrowserRoute(ctx, decision)
}

// GuardTeamSSO is teams.SSOGuardTx in a transaction of its own, for a team's browser link that was just opened.
func (s *Service) GuardTeamSSO(ctx context.Context, team, account string) error {
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return teams.SSOGuardTx(ctx, tx, team, account) })
}

func (s *Service) completeTerminalBrowserRoute(ctx context.Context, decision TerminalBrowserDecision) (TerminalBrowserDecision, error) {
	// The process generation comes from a fresh host snapshot, not the team
	// binding's cached generation. The current helper route is included so the
	// browser gateway can reach the same authenticated host endpoint.
	if route, routeErr := s.db.Queries().GetActiveHelperRouteForEnvironment(ctx, decision.EnvironmentID); routeErr == nil {
		httpIngressURL, ingressErr := s.runtimeIngressURL(ctx, decision.EnvironmentID, route.PublicHost)
		if ingressErr != nil {
			return TerminalBrowserDecision{}, ingressErr
		}
		decision.HostWSSURL = runtimeWebsocketBase(httpIngressURL) + "/v1/browser-terminal"
		if !route.AppliedNodeID.Valid || route.AppliedNodeID.String == "" {
			return TerminalBrowserDecision{}, ErrMachineCapabilityUnavailable
		}
		decision.EdgeNodeID = route.AppliedNodeID.String
		if err := s.db.Pool().QueryRow(ctx, `SELECT process_epoch FROM paperboat.control_tunnel_nodes WHERE id=$1 AND state='ready' AND ready=true AND public_ingress_verified_at IS NOT NULL`, decision.EdgeNodeID).Scan(&decision.EdgeProcessEpoch); err != nil {
			if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
				return TerminalBrowserDecision{}, ErrMachineCapabilityUnavailable
			}
			return TerminalBrowserDecision{}, err
		}
	} else if !errors.Is(routeErr, pgx.ErrNoRows) && !errors.Is(routeErr, sql.ErrNoRows) {
		return TerminalBrowserDecision{}, routeErr
	}
	return decision, nil
}

// terminalStartFresh is how long after a start the generation it returned stands in for a snapshot, and
// terminalStartPoll how often an admission looks whether the start it waits for is done.
const (
	terminalStartFresh = 10 * time.Second
	terminalStartPoll  = 100 * time.Millisecond
)

// TerminalGenerationForBrowser is the process generation a browser is admitted to. A terminal that is just being
// started is waited for (within the caller's deadline), and the generation the host answered its start with is used
// instead of asking the host again; the host enforces it at attach, so one that restarted meanwhile refuses it. Every
// other terminal is asked for live. The account policy is rechecked after either.
func (s *Service) TerminalGenerationForBrowser(ctx context.Context, want TerminalBrowserDecision) (uint64, error) {
	var generation uint64
	if s.controlRuntime != nil && want.HostWSSURL != "" {
		var err error
		if generation, err = s.startedTerminalGeneration(ctx, want.SessionID); err != nil {
			return 0, err
		}
	}
	if generation == 0 {
		snapshot, err := s.SnapshotTerminalForBrowser(ctx, want)
		return snapshot.Generation, err
	}
	latest, err := s.resolveTerminalBrowserDecision(ctx, want)
	if err != nil {
		return 0, err
	}
	if !sameTerminalBrowserDecision(want, latest) {
		return 0, ErrTerminalSessionNotFound
	}
	return generation, nil
}

// startedTerminalGeneration waits while the first attempt to start a terminal runs and returns the generation the host
// answered it with; 0 when the terminal was not started just now, or its start did not succeed at once.
func (s *Service) startedTerminalGeneration(ctx context.Context, sessionID string) (uint64, error) {
	for {
		var starting bool
		var generation int64
		err := s.db.Pool().QueryRow(ctx, `SELECT o.state='pending' AND o.last_error IS NULL AND o.created_at > now()-make_interval(secs=>$2),
 CASE WHEN o.state='applied' AND o.completed_at > now()-make_interval(secs=>$3) AND s.runtime_state NOT IN ('closed','exited','deleted','failed') THEN coalesce(s.runtime_generation,0) ELSE 0 END
 FROM paperboat.user_machine_terminal_session_operations o JOIN paperboat.user_machine_terminal_sessions s ON s.id=o.terminal_session_id
 WHERE o.terminal_session_id=$1 AND o.operation='create' ORDER BY o.created_at DESC LIMIT 1`,
			sessionID, terminalStartTimeout.Seconds(), terminalStartFresh.Seconds()).Scan(&starting, &generation)
		if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		if !starting {
			return uint64(generation), nil
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(terminalStartPoll):
		}
	}
}

// SnapshotTerminalForBrowser rechecks the account policy before and after the
// host request, then returns the host's current process generation. The token
// used for this internal read is the control plane's owner-scoped snapshot
// credential; it is never a browser identity and is not returned.
func (s *Service) SnapshotTerminalForBrowser(ctx context.Context, want TerminalBrowserDecision) (TerminalBrowserRuntimeSnapshot, error) {
	current, err := s.resolveTerminalBrowserDecision(ctx, want)
	if err != nil || !sameTerminalBrowserDecision(want, current) {
		if err != nil {
			return TerminalBrowserRuntimeSnapshot{}, err
		}
		return TerminalBrowserRuntimeSnapshot{}, ErrTerminalSessionNotFound
	}
	if s.controlSigner == nil || s.controlRuntime == nil || current.HostWSSURL == "" {
		return TerminalBrowserRuntimeSnapshot{}, ErrTerminalBrowserSessionClosed
	}
	route, err := s.db.Queries().GetActiveHelperRouteForEnvironment(ctx, current.EnvironmentID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
			return TerminalBrowserRuntimeSnapshot{}, ErrTerminalBrowserSessionClosed
		}
		return TerminalBrowserRuntimeSnapshot{}, err
	}
	httpIngressURL, err := s.runtimeIngressURL(ctx, current.EnvironmentID, route.PublicHost)
	if err != nil {
		return TerminalBrowserRuntimeSnapshot{}, err
	}
	now := s.now().UTC()
	token, err := s.signProcessCredential(ctx, mint.CredentialInput{
		Issuer: s.issuer, Audience: "paperboat-machine", Subject: current.OwnerAccountID,
		JTI: newID("token"), IssuedAt: now, ExpiresAt: now.Add(time.Minute),
		CredentialClass: "terminal_operation", Scopes: []string{"terminal:operate"},
		EnvironmentID: current.EnvironmentID, MachineID: current.MachineID,
		UserID: current.OwnerAccountID, CLIClientSessionID: "control-plane", SessionID: current.SessionID,
	})
	if err != nil {
		return TerminalBrowserRuntimeSnapshot{}, err
	}
	snapshot, err := s.controlRuntime.Terminal(ctx, httpIngressURL, token, "snapshot", current.SessionID, newID("operation"))
	if err != nil {
		return TerminalBrowserRuntimeSnapshot{}, err
	}
	latest, err := s.resolveTerminalBrowserDecision(ctx, want)
	if err != nil || !sameTerminalBrowserDecision(want, latest) {
		if err != nil {
			return TerminalBrowserRuntimeSnapshot{}, err
		}
		return TerminalBrowserRuntimeSnapshot{}, ErrTerminalSessionNotFound
	}
	if snapshot.State == "closed" || snapshot.State == "exited" || snapshot.State == "deleted" {
		return TerminalBrowserRuntimeSnapshot{State: snapshot.State, Generation: snapshot.Generation}, ErrTerminalBrowserSessionClosed
	}
	if snapshot.Generation == 0 {
		return TerminalBrowserRuntimeSnapshot{}, fmt.Errorf("%w: host returned no process generation", ErrTerminalBrowserSessionClosed)
	}
	return TerminalBrowserRuntimeSnapshot{State: snapshot.State, Generation: snapshot.Generation}, nil
}

func readTerminalBrowserPolicyTx(ctx context.Context, tx *db.Tx, sessionID string) (TerminalBrowserAccessPolicy, error) {
	var policy TerminalBrowserAccessPolicy
	err := tx.QueryRow(ctx, `SELECT terminal_session_id,audience,coalesce(team_id,''),allowed_emails,interactive_emails,generation,updated_at FROM terminal_browser_access_policies WHERE terminal_session_id=$1 FOR UPDATE`, sessionID).
		Scan(&policy.TerminalSessionID, &policy.Audience, &policy.TeamID, &policy.AllowedEmails,
			&policy.InteractiveEmails, &policy.Generation, &policy.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
		return TerminalBrowserAccessPolicy{}, ErrTerminalSessionNotFound
	}
	return policy, err
}

func normalizeTerminalBrowserPolicy(sessionID string, in TerminalBrowserAccessPolicyMutation) (TerminalBrowserAccessPolicy, error) {
	out := TerminalBrowserAccessPolicy{TerminalSessionID: sessionID, Audience: strings.TrimSpace(in.Audience),
		TeamID: strings.TrimSpace(in.TeamID)}
	var err error
	if out.AllowedEmails, err = viewerallow.Terminal.Canonical(in.AllowedEmails); err != nil {
		return TerminalBrowserAccessPolicy{}, ErrTerminalBrowserPolicyInvalid
	}
	if out.InteractiveEmails, err = viewerallow.Terminal.Emails(in.InteractiveEmails); err != nil {
		return TerminalBrowserAccessPolicy{}, ErrTerminalBrowserPolicyInvalid
	}

	switch out.Audience {
	case "owner":
		if out.TeamID != "" || len(out.AllowedEmails) > 0 || len(out.InteractiveEmails) > 0 {
			return TerminalBrowserAccessPolicy{}, ErrTerminalBrowserPolicyInvalid
		}
	case "team":
		if out.TeamID == "" || len(out.AllowedEmails) > 0 {
			return TerminalBrowserAccessPolicy{}, ErrTerminalBrowserPolicyInvalid
		}
	case "specific_emails":
		if out.TeamID != "" || len(out.AllowedEmails) == 0 {
			return TerminalBrowserAccessPolicy{}, ErrTerminalBrowserPolicyInvalid
		}
		for _, email := range out.InteractiveEmails {
			if !viewerallow.Terminal.Allows(out.AllowedEmails, email) {
				return TerminalBrowserAccessPolicy{}, ErrTerminalBrowserPolicyInvalid
			}
		}
	default:
		return TerminalBrowserAccessPolicy{}, ErrTerminalBrowserPolicyInvalid
	}
	return out, nil
}

func terminalBrowserPoliciesEqual(a, b TerminalBrowserAccessPolicy) bool {
	return a.Audience == b.Audience && a.TeamID == b.TeamID &&
		slices.Equal(a.AllowedEmails, b.AllowedEmails) && slices.Equal(a.InteractiveEmails, b.InteractiveEmails)
}

func sameTerminalBrowserDecision(want, got TerminalBrowserDecision) bool {
	return want.GuestSessionID == got.GuestSessionID && want.AccountID == got.AccountID && want.OwnerAccountID == got.OwnerAccountID &&
		want.MachineAccountID == got.MachineAccountID &&
		want.WorkspaceID == got.WorkspaceID && want.SessionID == got.SessionID && want.Role == got.Role && want.PolicyGeneration == got.PolicyGeneration &&
		want.MachineID == got.MachineID && want.EnvironmentID == got.EnvironmentID &&
		want.HostWSSURL == got.HostWSSURL && want.TeamID == got.TeamID && want.TeamGeneration == got.TeamGeneration &&
		want.MembershipGeneration == got.MembershipGeneration && want.BindingGeneration == got.BindingGeneration
}

func (s *Service) resolveTerminalBrowserDecision(ctx context.Context, want TerminalBrowserDecision) (TerminalBrowserDecision, error) {
	if want.GuestSessionID != "" {
		return s.ResolveTerminalGuestRole(ctx, want.GuestSessionID, want.SessionID)
	}
	return s.ResolveTerminalBrowserRole(ctx, want.AccountID, want.SessionID)
}

// ResolveMachineBrowserRoute returns the current browser route to a live
// machine's runtime: the same edge and host endpoint a browser terminal uses.
// Callers authorize the resource themselves (the console inspector does it
// through its inspector credential).
func (s *Service) ResolveMachineBrowserRoute(ctx context.Context, machineID string) (TerminalBrowserDecision, error) {
	var decision TerminalBrowserDecision
	err := s.db.Pool().QueryRow(ctx, `SELECT id,environment_id FROM user_machines WHERE id=$1 AND deleted_at IS NULL AND revoked_at IS NULL`, machineID).Scan(&decision.MachineID, &decision.EnvironmentID)
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
		return TerminalBrowserDecision{}, ErrMachineCapabilityUnavailable
	}
	if err != nil {
		return TerminalBrowserDecision{}, err
	}
	return s.completeTerminalBrowserRoute(ctx, decision)
}
