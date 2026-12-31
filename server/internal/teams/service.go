package teams

import (
	"cmp"
	"context"
	"errors"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
)

func capacity(ctx context.Context, tx *db.Tx, account, team string) error {
	var users, members int
	err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM team_members m JOIN teams t USING(team_id) WHERE m.account_id=$1 AND m.active AND t.deleted_at IS NULL),(SELECT count(*) FROM team_members WHERE team_id=$2 AND account_id<>$1 AND active)`, account, team).Scan(&users, &members)
	if err != nil {
		return err
	}
	if users >= MaximumTeamsPerAccount() {
		return &LimitError{Kind: "team", Used: users, Limit: MaximumTeamsPerAccount()}
	}
	if members >= MaximumMembers() {
		return &LimitError{Kind: "member", Used: members, Limit: MaximumMembers()}
	}
	return nil
}
func (s *Service) Create(ctx context.Context, account string, r CreateRequest) (Team, error) {
	var out Team
	if r.TeamID == "personal" {
		return out, ErrReservedSlug
	}
	if !validTeamSlug(r.TeamID) || r.Name != "" && !validTeamName(r.Name) {
		return out, ErrInvalid
	}
	// Only the new team's lock: the account's team count across teams is a serializable read (capacity), so two
	// concurrent creates or joins by one account still cannot both pass it.
	err := s.inMembershipTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := LockTeam(ctx, tx, r.TeamID); err != nil {
			return err
		}
		done, digest, err := replay(ctx, tx, account, r.OperationID, "create", r, &out)
		if err != nil {
			return err
		}
		if done {
			current, e := ReadTx(ctx, tx, r.TeamID)
			if e != nil {
				return e
			}
			m, ok := member(current, account)
			if !ok || current.Deleted || m.Role != "owner" {
				return ErrForbidden
			}
			out = current
			return nil
		}
		if err = capacity(ctx, tx, account, r.TeamID); err != nil {
			return err
		}
		var exists bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM teams WHERE team_id=$1)`, r.TeamID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return ErrConflict
		}
		if _, err = tx.Exec(ctx, `INSERT INTO teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,$3)`, r.TeamID, account, cmp.Or(r.Name, r.TeamID)); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, r.TeamID, account); err != nil {
			return err
		}
		if err = InitTeamPolicyTx(ctx, tx, r.TeamID); err != nil {
			return err
		}
		out, err = ReadTx(ctx, tx, r.TeamID)
		if err != nil {
			return err
		}
		if err = AuditTx(ctx, tx, account, r.TeamID, "team.created", r.OperationID, nil); err != nil {
			return err
		}
		return save(ctx, tx, account, r.OperationID, digest, out)
	})
	return out, err
}
func (s *Service) mutate(ctx context.Context, account, team, op, kind string, expected uint64, request any, apply func(context.Context, *db.Tx, Team, Member) error) (Team, error) {
	var out Team
	if !validID(team) {
		return out, ErrInvalid
	}
	err := s.inMembershipTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// One team's write waits only for its own bucket and global writers (F21-20).
		if err := LockTeam(ctx, tx, team); err != nil {
			return err
		}
		done, digest, err := replay(ctx, tx, account, op, kind, []any{team, request}, &out)
		if err != nil {
			return err
		}
		accounts := writeAccounts(account, request)
		t, err := readForWriteTx(ctx, tx, team, accounts)
		if err != nil {
			return err
		}
		if t.Suspended {
			if _, ok := currentMember(t, account); !ok || t.Deleted {
				return ErrForbidden
			}
			return ErrSuspended
		}
		if done {
			if kind == "terminal_session_grant" || kind == "terminal_session_end" {
				var session string
				if r, ok := request.(TerminalSessionGrantRequest); ok {
					session = r.TerminalSessionID
				}
				var owner string
				if err := tx.QueryRow(ctx, `SELECT owner_account FROM team_resource_bindings WHERE team_id=$1 AND resource_kind='terminal_session' AND resource_id=$2`, team, session).Scan(&owner); err != nil {
					return err
				}
				if owner != account {
					return ErrForbidden
				}
			} else if machine, ok := grantedMachine(request); ok { // its owner may be no admin
				actor, ok := currentMember(t, account)
				if !ok || t.Deleted {
					return ErrForbidden
				}
				if err := managesMachineAccessTx(ctx, tx, team, account, machine, actor); err != nil {
					return err
				}
			} else if err := replayAuthority(t, out, account, kind, request); err != nil {
				return err
			}
			out = t
			switch kind {
			case "leave": // as the first answer
				out = receipt(t)
			case "delete": // only its owner, whom SSO never locks out; no member is left to ask about
			default:
				return SSOGuardTx(ctx, tx, team, account)
			}
			return nil
		}
		m, err := check(t, account, expected)
		if err != nil {
			return err
		}
		if kind != "leave" {
			if err = SSOGuardTx(ctx, tx, team, account); err != nil {
				return err
			}
		}
		if err = apply(ctx, tx, t, m); err != nil {
			return refusalFor(m.Role, err)
		}
		if err = advance(ctx, tx, team); err != nil {
			return err
		}
		out, err = readForWriteTx(ctx, tx, team, accounts)
		if err != nil {
			return err
		}
		metadata, changes := map[string]any{"generation": out.Generation}, changedSettings(t, out)
		switch r := request.(type) {
		case MutationRequest:
			if target, ok := member(t, r.AccountID); ok && r.Action == "role" {
				changes = audit.Changed(audit.Change{Field: "role", Before: target.Role, After: r.Role})
			}
			metadata["target_account"] = r.AccountID
			metadata["role"] = r.Role
			if r.Action == "private_access" && r.AllowPrivateAccess != nil {
				metadata["active"] = *r.AllowPrivateAccess
			}
			if r.Action == "env_names" && r.ENVNamesListable != nil {
				metadata["active"] = *r.ENVNamesListable
			}
		case GrantRequest:
			metadata["target_account"] = r.AccountID
			metadata["resource_kind"] = r.ResourceKind
			metadata["resource_id"] = r.ResourceID
			metadata["permission"] = r.Permission
			metadata["active"] = r.Active
		case MachineGrantRequest:
			metadata["machine_id"] = r.MachineID
			metadata["target_account"] = r.AccountID
			metadata["audience"] = r.Audience
			metadata["capabilities"] = r.Capabilities
			metadata["active"] = r.Active
		case MachineAccessChange:
			metadata["machine_id"] = r.MachineID
			metadata["active"] = len(r.Add) > 0
			metadata["capabilities"] = r.Add
			if len(r.Add) == 0 {
				metadata["capabilities"] = r.Remove // policy.updated beside it has every changed line
			}
			switch {
			case r.Everyone && len(r.AccountIDs) == 0:
				metadata["audience"] = "all_members"
			case !r.Everyone && len(r.AccountIDs) == 1:
				metadata["audience"], metadata["target_account"] = "selected_member", r.AccountIDs[0]
			}
		case TerminalSessionGrantRequest:
			metadata["terminal_session_id"] = r.TerminalSessionID
			metadata["target_account"] = r.AccountID
			metadata["audience"] = r.Audience
			metadata["role"] = r.Role
			metadata["active"] = r.Active
		case MachineRequest:
			metadata["machine_id"] = r.MachineID
			metadata["action"] = r.Action
		case AttachRequest:
			metadata["resource_kind"] = r.ResourceKind
			metadata["resource_id"] = r.ResourceID
			metadata["active"] = r.Active
		}
		if err = AuditTx(ctx, tx, account, team, mutationEvents[kind], op, metadata, changes...); err != nil {
			return err
		}
		if kind == "leave" { // not asked for the SSO sign-in, and no member any more
			out = receipt(out)
		}
		return save(ctx, tx, account, op, digest, out)
	})
	return out, err
}

// grantedMachine is the machine whose access request changes.
func grantedMachine(request any) (string, bool) {
	switch r := request.(type) {
	case MachineGrantRequest:
		return r.MachineID, true
	case MachineAccessChange:
		return r.MachineID, true
	}
	return "", false
}

// writeAccounts lists the accounts a team write decides on: the caller and the request's target account. nil means
// the write needs every member (a machine write checks its owner, read inside the write) and takes the full read.
func writeAccounts(account string, request any) []string {
	target := ""
	switch r := request.(type) {
	case MutationRequest:
		target = r.AccountID
	case GrantRequest:
		target = r.AccountID
	case MachineGrantRequest:
		target = r.AccountID
	case MachineAccessChange:
		return append([]string{account}, r.AccountIDs...)
	case TerminalSessionGrantRequest:
		target = r.AccountID
	case AttachRequest:
	case []any:
		if len(r) != 2 {
			return nil
		}
		if _, ok := r[1].(MutationRequest); !ok {
			return nil
		}
	default:
		return nil
	}
	if target == "" || target == account {
		return []string{account}
	}
	return []string{account, target}
}
func (s *Service) Mutate(ctx context.Context, account, team string, r MutationRequest) (Team, error) {
	if r.Action == "delete" {
		err := s.revokePeerCredentialsFirst(ctx, account, team, r.ExpectedGeneration, "", func(ctx context.Context, tx *db.Tx, _ Team, actor Member) error {
			return deleteTeamAllowedTx(ctx, tx, team, actor, r.Confirmation)
		})
		if err != nil {
			return Team{}, err
		}
	}
	return s.mutate(ctx, account, team, r.OperationID, r.Action, r.ExpectedGeneration, r, func(ctx context.Context, tx *db.Tx, t Team, actor Member) error {
		target, found := member(t, r.AccountID)
		switch r.Action {
		case "rename":
			if !Allowed(actor.Role, PermissionSettingsManage) {
				return ErrForbidden
			}
			if !validTeamName(r.Name) {
				return ErrInvalid
			}
			_, err := tx.Exec(ctx, `UPDATE teams SET display_name=$2 WHERE team_id=$1`, team, r.Name)
			return err
		case "env_names":
			if !Allowed(actor.Role, PermissionSettingsManage) || r.ENVNamesListable == nil {
				return ErrForbidden
			}
			_, err := tx.Exec(ctx, `UPDATE teams SET env_names_listable=$2 WHERE team_id=$1`, team, *r.ENVNamesListable)
			return err
		case "private_access":
			if !Allowed(actor.Role, PermissionSettingsManage) || r.AllowPrivateAccess == nil {
				return ErrForbidden
			}
			// The switch lives in the team's policy file. The team generation moves with every
			// mutation, which fences the team's active private-access sessions
			// (machine_service_team_fence includes it): turning this off ends them like a revoked grant.
			return SetAllowPrivateAccessTx(ctx, tx, s.policy, team, account, *r.AllowPrivateAccess)
		case "role":
			if !assignableRole(r.Role) {
				return ErrInvalid
			}
			if !found || !mayManageMember(actor.Role, target.Role) || !mayGrantRole(actor.Role, r.Role) {
				return ErrForbidden
			}
			if target.DirectoryRole {
				return ErrDirectoryManaged
			}
			if !Allowed(r.Role, PermissionMembersManage) {
				if err := endInvitationsOfTx(ctx, tx, team, r.AccountID); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx, `UPDATE team_members SET role=$3,directory_role_kept=directory_user_id IS NOT NULL WHERE team_id=$1 AND account_id=$2`, team, r.AccountID, r.Role)
			return err
		case "remove":
			if !found || !mayManageMember(actor.Role, target.Role) {
				return ErrForbidden
			}
			if target.DirectoryManaged {
				return ErrDirectoryManaged
			}
			return RemoveMemberTx(ctx, tx, team, r.AccountID)
		case "leave":
			if actor.Role == "owner" {
				return ErrForbidden
			}
			if r.AccountID != "" && r.AccountID != account {
				return ErrInvalid
			}
			// A member the directory added may leave too; their directory_user_id stays on the ended membership, so
			// the sync does not add them again.
			return RemoveMemberTx(ctx, tx, team, account)
		case "transfer":
			if actor.Role != "owner" || !found || r.AccountID == account {
				return ErrForbidden
			}
			if _, err := tx.Exec(ctx, `UPDATE team_members SET role='member' WHERE team_id=$1 AND account_id IN($2,$3)`, team, account, r.AccountID); err != nil {
				return err
			}
			if err := endInvitationsOfTx(ctx, tx, team, account); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE teams SET owner_account=$2 WHERE team_id=$1`, team, r.AccountID); err != nil {
				return err
			}
			return followTransferTx(ctx, tx, team, account)
		case "delete":
			if err := deleteTeamAllowedTx(ctx, tx, team, actor, r.Confirmation); err != nil {
				return err
			}
			return DeleteTeamTx(ctx, tx, team)
		default:
			return ErrInvalid
		}
	})
}

// deleteTeamAllowedTx is the delete action's rule: the owner deletes the team, confirming its id, once no
// subscription or checkout is live.
func deleteTeamAllowedTx(ctx context.Context, tx *db.Tx, team string, actor Member, confirmation string) error {
	if actor.Role != "owner" {
		return ErrForbidden
	}
	if confirmation != team {
		return ErrInvalid
	}
	var billingActive bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM billing_workspaces w WHERE w.team_id=$1 AND ((w.provider_subscription_id IS NOT NULL AND w.state NOT IN ('canceled','incomplete_expired') AND NOT w.cancel_at_period_end) OR EXISTS(SELECT 1 FROM billing_workspace_operations o WHERE o.workspace_id=w.id AND o.kind='checkout' AND (o.state IN ('pending','uncertain') OR (o.state='succeeded' AND w.provider_subscription_id IS NULL)))))`, team).Scan(&billingActive); err != nil {
		return err
	}
	if billingActive {
		return ErrBillingActive
	}
	return nil
}

// DeleteTeamTx soft-deletes a team and revokes everything it grants, inside the caller's transaction
// with the team lock held (Lock). The caller checks the owner and billing: the team delete action does, and
// account deletion does for a team whose only member is the account.
func DeleteTeamTx(ctx context.Context, tx *db.Tx, team string) error {
	if err := removeTeamMachinesTx(ctx, tx, team); err != nil {
		return err
	}
	if err := revokeDepartingResourcesTx(ctx, tx, team, ""); err != nil {
		return err
	}
	for _, q := range []string{
		// Its tunnels on people's own machines, which nobody could open or manage any more; their names are free again.
		`UPDATE tunnel_leases SET end_reason='stopped' WHERE end_reason IS NULL AND tunnel_id IN (SELECT id FROM tunnels WHERE owner_team_id=$1)`,
		`DELETE FROM endpoints WHERE owner_team_id=$1`,
		`UPDATE tunnel_routes SET desired_state='deleted',deleted_at=now(),updated_at=now(),generation=generation+1 WHERE desired_state<>'deleted' AND tunnel_id IN (SELECT id FROM tunnels WHERE owner_team_id=$1)`,
		`UPDATE tunnel_domains SET deleted_at=now(),updated_at=now(),generation=generation+1 WHERE deleted_at IS NULL AND tunnel_id IN (SELECT id FROM tunnels WHERE owner_team_id=$1)`,
		`UPDATE tunnels SET desired_state='deleted',paused_by_plan=false,deleted_at=now(),updated_at=now(),generation=generation+1 WHERE owner_team_id=$1 AND deleted_at IS NULL`,
		// A node others use goes to one of them, and it leaves the nodes of others. First: its members' relays change with it.
		`SELECT paperboat.selfhost_hand_over_v1(server_id) FROM selfhost_servers WHERE scope_kind='team' AND scope_id=$1`,
		`SELECT paperboat.selfhost_leave_all_v1('team',$1)`,
		`UPDATE team_terminal_session_grants SET active=false,generation=generation+1 WHERE team_id=$1 AND active`, `UPDATE teams SET deleted_at=now() WHERE team_id=$1`, `UPDATE team_members SET active=false,membership_generation=membership_generation+1 WHERE team_id=$1 AND active`, `UPDATE team_resource_grants SET active=false,generation=generation+1 WHERE team_id=$1 AND active`, `UPDATE team_resource_bindings SET active=false,generation=generation+1 WHERE team_id=$1 AND active`, `UPDATE team_invitations SET cancelled_at=now() WHERE team_id=$1 AND accepted_at IS NULL AND cancelled_at IS NULL`, `DELETE FROM environment_vault_team_grants WHERE team_id=$1`, `DELETE FROM environment_vault_team_members WHERE team_id=$1`, `DELETE FROM environment_vault_scopes WHERE owner_kind='team' AND owner_id=$1`, `DELETE FROM environment_vault_teams WHERE team_id=$1`, `DELETE FROM recording_keys WHERE team_id=$1`, `DELETE FROM session_recordings WHERE team_id=$1`,
		// Its company sign-in, and its domains: another team may prove them now.
		`DELETE FROM team_sso_domains WHERE team_id=$1`, `DELETE FROM team_domain_proofs WHERE team_id=$1`, `DELETE FROM team_oidc_providers WHERE team_id=$1`, `DELETE FROM team_scim WHERE team_id=$1`, `DELETE FROM team_setup_links WHERE team_id=$1`, `DELETE FROM team_company_log WHERE team_id=$1`, `DELETE FROM team_company_failures WHERE team_id=$1`, `DELETE FROM sign_in_provider_trips WHERE team_id=$1`,
		// The usage page's names and what late reports are matched to; retention removes the sums (deletedUsageTables).
		`DELETE FROM bandwidth_paths WHERE workspace_id='team:'||$1`, `DELETE FROM native_usage_authorities WHERE workspace_id='team:'||$1`} {
		if _, err := tx.Exec(ctx, q, team); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) Invite(ctx context.Context, account, team string, r InviteRequest) (Invitation, error) {
	var out Invitation
	if r.Role == "" {
		r.Role = "member"
	}
	if !assignableRole(r.Role) {
		return out, ErrInvalid
	}
	if !validID(team) || (r.AccountID == "") == (r.Email == "") || (r.AccountID != "" && !validID(r.AccountID)) {
		return out, ErrInvalid
	}
	err := s.inMembershipTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := LockTeam(ctx, tx, team); err != nil {
			return err
		}
		if r.Email != "" {
			var err error
			r.Email, err = emailpolicy.Normalize(ctx, tx, r.Email)
			if errors.Is(err, emailpolicy.ErrInvalid) {
				return ErrInvalid
			}
			if err != nil {
				return err
			}
		}
		done, digest, err := replay(ctx, tx, account, r.OperationID, "invite", []any{team, r}, &out)
		if err != nil {
			return err
		}
		t, err := readForWriteTx(ctx, tx, team, writeAccounts(account, MutationRequest{AccountID: r.AccountID}))
		if err != nil {
			return err
		}
		if t.Suspended {
			if _, ok := currentMember(t, account); !ok || t.Deleted {
				return ErrForbidden
			}
			return ErrSuspended
		}
		if done {
			// A replay answers with the stored invitation, so authorize the role it holds
			// (a re-invite keeps the pending invitation's role, which can differ from r.Role).
			role := r.Role
			if out.Role != "" {
				role = out.Role
			}
			m, ok := member(t, account)
			if !ok || t.Deleted || !mayGrantRole(m.Role, role) {
				return ErrForbidden
			}
			return SSOGuardTx(ctx, tx, team, account)
		}
		m, err := check(t, account, r.ExpectedGeneration)
		if err != nil {
			return err
		}
		if !mayGrantRole(m.Role, r.Role) {
			return ErrForbidden
		}
		if err = SSOGuardTx(ctx, tx, team, account); err != nil {
			return err
		}
		if _, ok := member(t, r.AccountID); ok {
			return ErrAlreadyMember
		}
		pending, err := checkNewInvitation(ctx, tx, team, r)
		if err != nil {
			return err
		}
		if pending != "" {
			out, err = s.reinviteTx(ctx, tx, account, m.Role, pending, r)
			if err != nil {
				return err
			}
			return save(ctx, tx, account, r.OperationID, digest, withoutURL(out))
		}
		if err = reserveInvitationSeatTx(ctx, tx, team); err != nil {
			return err
		}
		id, err := uuid.NewRandom()
		if err != nil {
			return err
		}
		out = Invitation{InvitationID: "invitation_" + id.String(), TeamID: team, AccountID: r.AccountID, Email: r.Email, Role: r.Role, Generation: t.Generation + 1}
		err = tx.QueryRow(ctx, `INSERT INTO team_invitations
 (invitation_id,team_id,recipient_account,recipient_email,created_by,expires_at,role)
 VALUES($1,$2,nullif($3,''),nullif($4,''),$5,now()+$6*interval '1 second',$7) RETURNING expires_at`, out.InvitationID, team, r.AccountID, r.Email, account, s.mail.InvitationLifetimeSeconds, r.Role).Scan(&out.ExpiresAt)
		if err != nil {
			return err
		}
		if out.URL, err = s.enqueueInvitation(ctx, tx, out.InvitationID, false); err != nil {
			return err
		}
		if err = advance(ctx, tx, team); err != nil {
			return err
		}
		if err = AuditTx(ctx, tx, account, team, "invitation.sent", r.OperationID, map[string]any{"recipient_account": r.AccountID}); err != nil {
			return err
		}
		return save(ctx, tx, account, r.OperationID, digest, withoutURL(out))
	})
	return out, err
}

// withoutURL is the invitation as a receipt keeps it: the link in it is a secret.
func withoutURL(i Invitation) Invitation { i.URL = ""; return i }

func (s *Service) Accept(ctx context.Context, account, id string, r AcceptRequest) (Team, error) {
	var out Team
	if !validID(id) {
		return out, ErrInvalid
	}
	locked, err := s.invitationTeam(ctx, id)
	if err != nil {
		return out, err
	}
	err = s.inMembershipTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := LockTeam(ctx, tx, locked); err != nil {
			return err
		}
		done, digest, err := replay(ctx, tx, account, r.OperationID, "accept", []any{id, r}, &out)
		if err != nil {
			return err
		}
		if done {
			current, e := readForWriteTx(ctx, tx, out.TeamID, []string{account})
			if e != nil {
				return e
			}
			if _, ok := member(current, account); !ok || current.Deleted {
				return ErrForbidden
			}
			out, err = joinedTx(ctx, tx, account, current)
			return err
		}
		if out, err = acceptTx(ctx, tx, account, locked, id, r.OperationID); err != nil {
			return err
		}
		if err = save(ctx, tx, account, r.OperationID, digest, out); err != nil {
			return err
		}
		out, err = joinedTx(ctx, tx, account, out)
		return err
	})
	return out, err
}

// joinedTx is t as its new member sees it: only that they joined while the SSO sign-in is due, which joining does not ask for.
func joinedTx(ctx context.Context, tx *db.Tx, account string, t Team) (Team, error) {
	_, err := SSOCheckTx(ctx, tx, t.TeamID, account)
	if err == ErrSSORequired {
		role := viewerRole(t, account)
		t, err = receipt(t), nil
		t.MyRole = role
	}
	return t, err
}

// acceptTx makes the recipient of a usable invitation a member. The caller holds the lock of the team locked.
func acceptTx(ctx context.Context, tx *db.Tx, account, locked, id, operation string) (Team, error) {
	var out Team
	var team, role string
	var recipient bool
	var expires time.Time
	var usable bool
	err := tx.QueryRow(ctx, `SELECT i.team_id,i.role,`+invitationRecipientSQL+`,i.expires_at,i.accepted_at IS NULL AND i.cancelled_at IS NULL AND i.expires_at>now() FROM team_invitations i JOIN users viewer ON viewer.id=$2 AND viewer.status='active' WHERE i.invitation_id=$1 FOR UPDATE OF i`, id, account).Scan(&team, &role, &recipient, &expires, &usable)
	if err == pgx.ErrNoRows {
		return out, ErrNotFound
	}
	if err != nil {
		return out, err
	}
	if team != locked {
		return out, ErrConflict
	}
	if !recipient {
		return out, ErrForbidden
	}
	if !usable {
		return out, ErrExpired
	}
	t, err := readForWriteTx(ctx, tx, team, []string{account})
	if err != nil {
		return out, err
	}
	if t.Suspended {
		return out, ErrSuspended
	}
	if t.Deleted {
		return out, ErrForbidden
	}
	if _, ok := member(t, account); ok {
		return out, ErrConflict
	}
	if err = capacity(ctx, tx, account, team); err != nil {
		return out, err
	}
	// Whom the team invited by hand and its directory gives it no more is a member by hand: the next sync must not take them out.
	const byHand = `EXISTS(SELECT 1 FROM team_invitations i WHERE i.invitation_id=$4 AND i.directory_user_id IS NULL)`
	const listed = `EXISTS(SELECT 1 FROM team_scim_users s JOIN teams t USING(team_id) WHERE s.team_id=$1 AND s.id=team_members.directory_user_id AND s.active
 AND (NOT t.directory_mapped_only OR EXISTS(SELECT 1 FROM team_scim_members g JOIN team_directory_group_roles r USING(team_id,group_id) WHERE g.team_id=$1 AND g.user_id=s.id)))`
	if _, err = tx.Exec(ctx, `INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,$3,true) ON CONFLICT(team_id,account_id) DO UPDATE SET membership_generation=team_members.membership_generation+1,role=EXCLUDED.role,active=true,joined_at=now(),
 directory_user_id=CASE WHEN team_members.directory_user_id LIKE 'grp:%' OR `+byHand+` AND NOT `+listed+` THEN NULL ELSE team_members.directory_user_id END,
 directory_role_kept=team_members.directory_user_id NOT LIKE 'grp:%' IS TRUE AND `+byHand+` AND `+listed, team, account, role, id); err != nil {
		return out, err
	}
	if _, err = tx.Exec(ctx, `UPDATE team_invitations SET recipient_account=$2,accepted_at=now() WHERE invitation_id=$1`, id, account); err != nil {
		return out, err
	}
	// A directory that lists the person too links them, with their role and groups, in its next sync and not tomorrow.
	if _, err = tx.Exec(ctx, `UPDATE team_scim SET revision=revision+1 WHERE team_id=$1`, team); err != nil {
		return out, err
	}
	// What the policy says about the provider's groups holds for them from now on.
	if _, err = FollowProviderGroupsTx(ctx, tx, team); err != nil {
		return out, err
	}
	if err = advance(ctx, tx, team); err != nil {
		return out, err
	}
	out, err = readForWriteTx(ctx, tx, team, []string{account})
	if err != nil {
		return out, err
	}
	if err = AuditTx(ctx, tx, account, team, "member.joined", operation, nil); err != nil {
		return out, err
	}
	return out, nil
}

func (s *Service) CancelInvite(ctx context.Context, account, team, id string, r MutationRequest) (Team, error) {
	return s.mutate(ctx, account, team, r.OperationID, "cancel_invite", r.ExpectedGeneration, []any{id, r}, func(ctx context.Context, tx *db.Tx, t Team, m Member) error {
		if !Allowed(m.Role, PermissionMembersManage) {
			return ErrForbidden
		}
		tag, err := tx.Exec(ctx, `UPDATE team_invitations SET cancelled_at=now() WHERE team_id=$1 AND invitation_id=$2 AND accepted_at IS NULL AND cancelled_at IS NULL`, team, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrExpired
		}
		return nil
	})
}

// Exact terminal-operation retries reconcile their already committed outcome.
// Other retries still require the actor's current administrative authority.
func replayAuthority(current, result Team, account, kind string, request any) error {
	if kind == "delete" || kind == "leave" || kind == "transfer" {
		if current.Generation != result.Generation {
			return ErrConflict
		}
		switch kind {
		case "delete":
			if current.Deleted && result.Deleted && current.OwnerAccount == account {
				return nil
			}
		case "leave":
			if _, ok := member(current, account); !ok && !current.Deleted {
				return nil
			}
		case "transfer":
			r, ok := request.(MutationRequest)
			if ok && !current.Deleted && current.OwnerAccount == r.AccountID {
				return nil
			}
		}
		return ErrForbidden
	}
	actor, ok := member(current, account)
	if !ok || current.Deleted || !Allowed(actor.Role, PermissionSettingsManage) {
		return ErrForbidden
	}
	if kind == "role" || kind == "remove" {
		r, ok := request.(MutationRequest)
		if !ok {
			return ErrInvalid
		}
		for _, m := range current.Members {
			if m.AccountID == r.AccountID && !mayManageMember(actor.Role, m.Role) {
				return ErrForbidden
			}
		}
	}
	return nil
}
