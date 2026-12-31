package usermachines

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/viewerallow"
)

var (
	// ErrTerminalParticipantGone is a person no share of the terminal lets in.
	ErrTerminalParticipantGone = errors.New("this person has no access to the terminal")
	// ErrTerminalRoleHeldByPolicy is a role the access policy sets otherwise.
	ErrTerminalRoleHeldByPolicy = errors.New("the access policy decides this person's role in the terminal")
	// ErrTerminalGuestCodeExpired is a guest who could not come back with another role: their code let them in until now.
	ErrTerminalGuestCodeExpired = errors.New("the guest's join code has expired")
)

// TerminalAccessHalfChangedError is a change that one share of the terminal took and another did not.
type TerminalAccessHalfChangedError struct {
	Now string // what holds now, for the owner
	Err error
}

func (e *TerminalAccessHalfChangedError) Error() string {
	return "terminal access changed in part: " + e.Err.Error()
}
func (e *TerminalAccessHalfChangedError) Unwrap() error { return e.Err }

// SetTerminalParticipantRole lets the terminal's owner have one person in it type or only watch. It changes every share
// that lets this person in, and a lowered role makes the join code watch only, so that no other way to type is left. Their
// connection ends and comes back with the new role, which the machine holds them to.
func (s *Service) SetTerminalParticipantRole(ctx context.Context, account, sessionID, target string, role TerminalBrowserRole, confirmed bool) (SharedTerminalSession, error) {
	if role != TerminalBrowserRoleViewer && role != TerminalBrowserRoleInteractive {
		return SharedTerminalSession{}, ErrTerminalBrowserPolicyInvalid
	}
	current, err := s.TerminalSessionSharing(ctx, account, sessionID)
	if err != nil {
		return SharedTerminalSession{}, err
	}
	if !current.CanManage {
		return SharedTerminalSession{}, ErrTerminalSessionNotFound
	}
	if role == TerminalBrowserRoleInteractive && !confirmed {
		return SharedTerminalSession{}, ErrTerminalBrowserInteractionConfirmationRequired
	}
	if current.DesiredState != "open" || terminalSessionRuntimeClosed(current.RuntimeState) {
		return SharedTerminalSession{}, ErrTerminalSessionEnded
	}
	if guest, err := s.setTerminalGuestRole(ctx, account, sessionID, target, role); err != nil {
		return SharedTerminalSession{}, err
	} else if !guest {
		if err := s.setTerminalAccountRole(ctx, account, current, target, role); err != nil {
			return SharedTerminalSession{}, err
		}
	}
	return s.TerminalSessionSharing(ctx, account, sessionID)
}

// setTerminalGuestRole reports whether target is a guest of the current join code.
func (s *Service) setTerminalGuestRole(ctx context.Context, account, sessionID, target string, role TerminalBrowserRole) (found bool, err error) {
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		found = false
		var rule TerminalBrowserRole
		var expires time.Time
		err := tx.QueryRow(ctx, `UPDATE terminal_guest_sessions g SET role=$3 FROM terminal_code_access c
 WHERE g.terminal_session_id=$1 AND g.id=$2 AND c.terminal_session_id=g.terminal_session_id AND c.enabled AND c.generation=g.code_generation
 RETURNING coalesce(terminal_policy_role('',g.terminal_session_id,NULL),''),g.expires_at`, sessionID, target, role).Scan(&rule, &expires)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if rule != "" && rule != role {
			return ErrTerminalRoleHeldByPolicy
		}
		if !expires.After(s.now()) {
			return ErrTerminalGuestCodeExpired
		}
		found = true
		if role == TerminalBrowserRoleViewer {
			if err := s.watchOnlyCodeTx(ctx, tx, account, sessionID); err != nil {
				return err
			}
		}
		return s.auditTerminalCode(ctx, tx, account, sessionID, map[string]any{"guest": target, "role": role})
	})
	return found, err
}

// terminalPerson is how the shares of a terminal let one account in.
type terminalPerson struct {
	address     string // canonical; "" for one that cannot be shared with
	verified    bool
	policy      TerminalBrowserAccessPolicy
	browserTeam bool // in the team the browser share is for
	inTeam      bool // in the team the terminal is shared with
	granted     TerminalBrowserRole
	// What the access policy makes of their role by the browser share and by the team's.
	browserRule, teamRule TerminalBrowserRole
}

func (s *Service) terminalPerson(ctx context.Context, account string, current SharedTerminalSession, target string) (person terminalPerson, err error) {
	if target == account {
		return person, ErrTerminalParticipantGone
	}
	if person.policy, err = s.TerminalBrowserAccessPolicy(ctx, account, current.ID); err != nil {
		return person, err
	}
	// Their own grant decides before the whole team's, as in terminal_session_role.
	everyone, own := "", false
	for _, grant := range current.Sharing.Grants {
		switch {
		case grant.AccountID == target:
			own, person.granted = true, ""
			if grant.Active {
				person.granted = TerminalBrowserRole(grant.Role)
			}
		case grant.Audience == "all_members" && grant.Active:
			everyone = current.Sharing.TeamID
			if !own {
				person.granted = TerminalBrowserRole(grant.Role)
			}
		}
	}
	var email string
	err = s.db.Pool().QueryRow(ctx, `SELECT u.primary_email,u.email_verified,
 EXISTS(SELECT 1 FROM team_members m WHERE m.team_id=$3::text AND m.account_id=u.id AND m.active),
 EXISTS(SELECT 1 FROM team_members m WHERE m.team_id=$4::text AND m.account_id=u.id AND m.active),
 coalesce(terminal_policy_role(u.id,$2,nullif($3::text,'')),''),coalesce(terminal_policy_role(u.id,$2,nullif($5::text,'')),'')
 FROM users u WHERE u.id=$1 AND u.status='active'`, target, current.ID, person.policy.TeamID, current.Sharing.TeamID, everyone).
		Scan(&email, &person.verified, &person.browserTeam, &person.inTeam, &person.browserRule, &person.teamRule)
	if errors.Is(err, pgx.ErrNoRows) {
		return person, ErrTerminalParticipantGone
	}
	person.address, _ = viewerallow.Terminal.Email(email)
	return person, err
}

func (s *Service) setTerminalAccountRole(ctx context.Context, account string, current SharedTerminalSession, target string, role TerminalBrowserRole) error {
	person, err := s.terminalPerson(ctx, account, current, target)
	if err != nil {
		return err
	}
	address := person.address
	admits := func(policy TerminalBrowserAccessPolicy) bool {
		return policy.Audience == "team" && person.browserTeam || policy.Audience == "specific_emails" && viewerallow.Terminal.Allows(policy.AllowedEmails, address)
	}
	browser := person.verified && address != "" && admits(person.policy)
	native := person.inTeam && person.granted != ""
	if !browser && !native {
		return ErrTerminalParticipantGone
	}
	if browser && person.browserRule != "" && person.browserRule != role || native && person.teamRule != "" && person.teamRule != role {
		return ErrTerminalRoleHeldByPolicy
	}
	if role == TerminalBrowserRoleViewer {
		if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return s.watchOnlyCodeTx(ctx, tx, account, current.ID) }); err != nil {
			return err
		}
	}
	changed := native && person.granted != role
	if changed {
		if _, err := s.GrantTerminalSessionSharing(ctx, account, current.Sharing.TeamID, current.ID, teams.TerminalSessionGrantRequest{OperationID: newID("operation"), ExpectedGeneration: current.Sharing.Generation,
			Audience: "selected_member", AccountID: target, Role: string(role), Active: true}); err != nil {
			return err
		}
	}
	if !browser {
		return nil
	}
	types := role == TerminalBrowserRoleInteractive
	err = s.editTerminalBrowserPolicy(ctx, account, current.ID, func(policy *TerminalBrowserAccessPolicy) bool {
		if slices.Contains(policy.InteractiveEmails, address) == types || types && !admits(*policy) {
			return false
		}
		if policy.InteractiveEmails = without(policy.InteractiveEmails, address); types {
			policy.InteractiveEmails = append(policy.InteractiveEmails, address)
		}
		return true
	})
	if err != nil && changed {
		now := "They can only watch through the team share now, but can still type through the browser share."
		if types {
			now = "They can type through the team share now, but still only watch through the browser share."
		}
		return &TerminalAccessHalfChangedError{Now: now, Err: err}
	}
	return err
}

// watchOnlyCodeTx makes the join code let new guests only watch, so that nobody whose role was lowered types again by
// joining with it. Guests who are in keep the role they have, and their connections.
func (s *Service) watchOnlyCodeTx(ctx context.Context, tx *db.Tx, account, sessionID string) error {
	var generation uint64
	err := tx.QueryRow(ctx, `SELECT generation FROM terminal_code_access WHERE terminal_session_id=$1 AND enabled AND role='interactive' FOR UPDATE`, sessionID).Scan(&generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE terminal_guest_sessions SET role='interactive' WHERE terminal_session_id=$1 AND role IS NULL`, sessionID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE terminal_code_access SET role='viewer' WHERE terminal_session_id=$1`, sessionID); err != nil {
		return err
	}
	return s.auditTerminalCode(ctx, tx, account, sessionID, map[string]any{"enabled": true, "role": TerminalBrowserRoleViewer, "generation": generation})
}

func (s *Service) auditTerminalCode(ctx context.Context, tx *db.Tx, account, sessionID string, metadata map[string]any) error {
	if s.audit == nil {
		return nil
	}
	return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: account, ActorType: audit.ActorUser, EventType: "terminal.code_access_changed", ResourceType: "terminal_session", ResourceID: sessionID, Metadata: metadata})
}

// editTerminalBrowserPolicy changes the browser share as edit says (false: nothing to change), once more when somebody
// else changed it meanwhile.
func (s *Service) editTerminalBrowserPolicy(ctx context.Context, account, sessionID string, edit func(*TerminalBrowserAccessPolicy) bool) error {
	for again := false; ; again = true {
		policy, err := s.TerminalBrowserAccessPolicy(ctx, account, sessionID)
		if err != nil || !edit(&policy) {
			return err
		}
		_, err = s.SetTerminalBrowserAccessPolicy(ctx, account, sessionID, TerminalBrowserAccessPolicyMutation{ExpectedGeneration: policy.Generation, Audience: policy.Audience, TeamID: policy.TeamID,
			AllowedEmails: policy.AllowedEmails, InteractiveEmails: policy.InteractiveEmails, ConfirmInteractiveAccess: true})
		if again || !errors.Is(err, ErrTerminalBrowserPolicyConflict) {
			return err
		}
	}
}

func without(entries []string, entry string) []string {
	return slices.DeleteFunc(slices.Clone(entries), func(one string) bool { return one == entry })
}
