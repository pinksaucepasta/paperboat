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

// SetTerminalParticipantRole lets the terminal's owner have one person in it type or only watch. It changes every share
// that lets this person in, so that a lowered role leaves no other way to type. Their connection ends and comes back with
// the new role, which the machine holds them to.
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
 RETURNING coalesce(terminal_policy_role('',g.terminal_session_id,NULL),''),c.expires_at`, sessionID, target, role).Scan(&rule, &expires)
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
		if s.audit == nil {
			return nil
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: account, ActorType: audit.ActorUser, EventType: "terminal.code_access_changed", ResourceType: "terminal_session", ResourceID: sessionID, Metadata: map[string]any{"guest": target, "role": role}})
	})
	return found, err
}

func (s *Service) setTerminalAccountRole(ctx context.Context, account string, current SharedTerminalSession, target string, role TerminalBrowserRole) error {
	if target == account {
		return ErrTerminalParticipantGone
	}
	policy, err := s.TerminalBrowserAccessPolicy(ctx, account, current.ID)
	if err != nil {
		return err
	}
	// Their own grant decides before the whole team's, as in terminal_session_role.
	var granted TerminalBrowserRole
	everyone, own := "", false
	for _, grant := range current.Sharing.Grants {
		switch {
		case grant.AccountID == target:
			own, granted = true, ""
			if grant.Active {
				granted = TerminalBrowserRole(grant.Role)
			}
		case grant.Audience == "all_members" && grant.Active:
			everyone = current.Sharing.TeamID
			if !own {
				granted = TerminalBrowserRole(grant.Role)
			}
		}
	}
	var email string
	var verified, inBrowserTeam, inTeam bool
	var browserRule, teamRule TerminalBrowserRole
	err = s.db.Pool().QueryRow(ctx, `SELECT u.primary_email,u.email_verified,
 EXISTS(SELECT 1 FROM team_members m WHERE m.team_id=$3::text AND m.account_id=u.id AND m.active),
 EXISTS(SELECT 1 FROM team_members m WHERE m.team_id=$4::text AND m.account_id=u.id AND m.active),
 coalesce(terminal_policy_role(u.id,$2,nullif($3::text,'')),''),coalesce(terminal_policy_role(u.id,$2,nullif($5::text,'')),'')
 FROM users u WHERE u.id=$1 AND u.status='active'`, target, current.ID, policy.TeamID, current.Sharing.TeamID, everyone).
		Scan(&email, &verified, &inBrowserTeam, &inTeam, &browserRule, &teamRule)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrTerminalParticipantGone
	}
	if err != nil {
		return err
	}
	address, valid := viewerallow.Terminal.Email(email)
	browser := verified && valid && (policy.Audience == "team" && inBrowserTeam || policy.Audience == "specific_emails" && viewerallow.Terminal.Allows(policy.AllowedEmails, address))
	native := inTeam && granted != ""
	if !browser && !native {
		return ErrTerminalParticipantGone
	}
	if browser && browserRule != "" && browserRule != role || native && teamRule != "" && teamRule != role {
		return ErrTerminalRoleHeldByPolicy
	}
	if types := slices.Contains(policy.InteractiveEmails, address); browser && types != (role == TerminalBrowserRoleInteractive) {
		typists := slices.DeleteFunc(slices.Clone(policy.InteractiveEmails), func(entry string) bool { return entry == address })
		if !types {
			typists = append(typists, address)
		}
		if _, err := s.SetTerminalBrowserAccessPolicy(ctx, account, current.ID, TerminalBrowserAccessPolicyMutation{ExpectedGeneration: policy.Generation, Audience: policy.Audience, TeamID: policy.TeamID,
			AllowedEmails: policy.AllowedEmails, InteractiveEmails: typists, ConfirmInteractiveAccess: true}); err != nil {
			return err
		}
	}
	if native && granted != role {
		_, err = s.GrantTerminalSessionSharing(ctx, account, current.Sharing.TeamID, current.ID, teams.TerminalSessionGrantRequest{OperationID: newID("operation"), ExpectedGeneration: current.Sharing.Generation,
			Audience: "selected_member", AccountID: target, Role: string(role), Active: true})
	}
	return err
}
