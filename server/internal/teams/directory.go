package teams

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Directory sync and SSO (PLAN F19-03..06) change membership through these functions only, inside
// the caller's transaction, which holds the team lock. Every change is audited with the directory
// (or the signing-in account, for JIT) as the actor, and advances the team generation so active
// sessions of a removed member end at once.

var (
	// ErrDirectoryManaged: the member's membership, or the role a group gives them, is owned by the team's directory.
	ErrDirectoryManaged = errors.New("this member is managed by your company directory; change them there")
	// ErrSSORequired: the team requires a recent SSO sign-in and the account has none.
	ErrSSORequired = errors.New("this team requires signing in through your company's SSO")
	// ErrDomainNotVerified: with Require SSO on, invitations go only to verified domains.
	ErrDomainNotVerified = errors.New("this team requires SSO: invite addresses in its verified domains")
)

func directoryAudit(ctx context.Context, tx *db.Tx, actor, team, action string, metadata map[string]any, changes ...audit.Change) error {
	actorType := audit.ActorDirectory
	if actor != "" {
		actorType = audit.ActorUser
	}
	metadata, err := activityMetadata(metadata, true)
	if err != nil {
		return err
	}
	return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: actorType, EventType: action, ResourceType: "team", ResourceID: team, Metadata: metadata, Changes: audit.Changed(changes...)})
}

// ProvisionMemberTx makes account an active member with role, managed by directoryUser when it is
// set (directory sync) or unmanaged (JIT). actor is empty for the directory. An existing member
// keeps their membership; only a directory-managed role is updated. From a directory role may be empty: no group gives one.
// Then whoever was in the team before the directory listed them keeps theirs (directory_role_kept), until a group gives one;
// everybody else is an ordinary member, or has the role the team gives them by hand. It reports whether anything changed.
func ProvisionMemberTx(ctx context.Context, tx *db.Tx, team, account, role, directoryUser, actor string) (bool, error) {
	mapped := role != ""
	if !mapped && directoryUser != "" {
		role = "member"
	}
	if !assignableRole(role) {
		return false, ErrInvalid
	}
	var owner string
	var current *string
	var managed *string
	var kept, invited bool // invited: they came by the directory's own invitation, with the role it gave
	err := tx.QueryRow(ctx, `SELECT t.owner_account,m.role,m.directory_user_id,coalesce(m.directory_role_kept,false),
 EXISTS(SELECT 1 FROM team_invitations i WHERE i.team_id=$1 AND i.recipient_account=$2 AND i.directory_user_id=$3 AND i.accepted_at>=m.joined_at)
 FROM teams t LEFT JOIN team_members m ON m.team_id=t.team_id AND m.account_id=$2 AND m.active WHERE t.team_id=$1 AND t.deleted_at IS NULL`, team, account, directoryUser).Scan(&owner, &current, &managed, &kept, &invited)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, err
	}
	switch {
	case current == nil:
		if _, err = tx.Exec(ctx, `INSERT INTO team_members(team_id,account_id,membership_generation,role,active,directory_user_id) VALUES($1,$2,1,$3,true,NULLIF($4,'')) ON CONFLICT(team_id,account_id) DO UPDATE SET membership_generation=team_members.membership_generation+1,role=EXCLUDED.role,active=true,joined_at=now(),directory_user_id=EXCLUDED.directory_user_id,directory_returns=NULL,directory_role_kept=false,sso_exempt=false`, team, account, role, directoryUser); err != nil {
			return false, err
		}
		action := "member.joined_by_sso"
		if directoryUser != "" {
			action = "directory.member_added"
		}
		return true, directoryAudit(ctx, tx, actor, team, action, map[string]any{"target_account": account, "role": role})
	case account == owner || directoryUser == "":
		return false, nil
	}
	first := (managed == nil || *managed == GroupLink(account)) && !invited
	keeps := !mapped && (kept || first)
	if keeps {
		role = *current
	}
	if *current == role && kept == keeps && managed != nil && *managed == directoryUser {
		return false, nil
	}
	if _, err = tx.Exec(ctx, `UPDATE team_members SET role=$3,directory_user_id=$4,directory_role_kept=$5 WHERE team_id=$1 AND account_id=$2 AND active`, team, account, role, directoryUser, keeps); err != nil {
		return false, err
	}
	if *current == role {
		return true, nil
	}
	if !Allowed(role, PermissionMembersManage) {
		if err = endInvitationsOfTx(ctx, tx, team, account); err != nil {
			return false, err
		}
	}
	return true, directoryAudit(ctx, tx, actor, team, "directory.member_role_changed", map[string]any{"target_account": account, "role": role})
}

// DeprovisionMemberTx removes a directory-managed member exactly like `pb team remove`. The owner
// is never removed by the directory; that refusal is audited. reason is why, in the team's log.
func DeprovisionMemberTx(ctx context.Context, tx *db.Tx, team, account, reason string) error {
	var owner string
	if err := tx.QueryRow(ctx, `SELECT owner_account FROM teams WHERE team_id=$1`, team).Scan(&owner); err != nil {
		return err
	}
	if account == owner {
		return directoryAudit(ctx, tx, "", team, "directory.owner_kept", map[string]any{"target_account": account, "reason": reason})
	}
	if err := RemoveMemberTx(ctx, tx, team, account); err != nil {
		return err
	}
	return directoryAudit(ctx, tx, "", team, "directory.member_removed", map[string]any{"target_account": account, "reason": reason})
}

// endInvitationsOfTx cancels what account invited people with, who may invite nobody any more.
func endInvitationsOfTx(ctx context.Context, tx *db.Tx, team, account string) error {
	_, err := tx.Exec(ctx, `UPDATE team_invitations SET cancelled_at=now() WHERE team_id=$1 AND created_by=$2 AND accepted_at IS NULL AND cancelled_at IS NULL`, team, account)
	return err
}

// ReasonNoGroup is why somebody left whom a group had put into the team.
const ReasonNoGroup = "no longer in a group"

// GroupLink marks a member whom a group named at sign-in put into the team, in the column that says who manages a member.
func GroupLink(account string) string { return "grp:" + account }

// FollowGroupTx gives a member with GroupLink the role their groups give now, or takes them out of the team ("" as role).
// The caller holds LockTeam.
func FollowGroupTx(ctx context.Context, tx *db.Tx, team, account, role string) (left bool, err error) {
	if role == "" {
		if err = DeprovisionMemberTx(ctx, tx, team, account, ReasonNoGroup); err != nil {
			return false, err
		}
		// Who comes back into a group comes back here.
		if _, err = tx.Exec(ctx, `UPDATE team_members SET directory_user_id=NULL WHERE team_id=$1 AND account_id=$2`, team, account); err != nil {
			return false, err
		}
		return true, advance(ctx, tx, team)
	}
	changed, err := ProvisionMemberTx(ctx, tx, team, account, role, GroupLink(account), "")
	if err != nil || !changed {
		return false, err
	}
	return false, advance(ctx, tx, team)
}

// EndInvitationsTx cancels the open invitations of people whom the directory turned off, by these addresses, however they were
// written; one that is written later is a new decision. An address that the directory lists as active too is left alone.
func EndInvitationsTx(ctx context.Context, tx *db.Tx, team string, emails []string, reason string) error {
	tag, err := tx.Exec(ctx, `WITH off AS (SELECT lower(e) AS email FROM unnest($2::text[]) e WHERE e<>'' AND NOT EXISTS(SELECT 1 FROM team_scim_users s WHERE s.team_id=$1 AND s.active AND s.email=lower(e)))
 UPDATE team_invitations i SET cancelled_at=now() WHERE i.team_id=$1 AND i.accepted_at IS NULL AND i.cancelled_at IS NULL
 AND (paperboat.canonical_email_address(i.recipient_email) IN (SELECT paperboat.canonical_email_address(email) FROM off)
  OR i.recipient_account IN (SELECT u.id FROM users u JOIN off ON lower(u.primary_email)=off.email WHERE u.email_verified UNION SELECT c.account_id FROM team_company_identities c JOIN off ON lower(c.email)=off.email WHERE c.team_id=$1))`, team, emails)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if err = directoryAudit(ctx, tx, "", team, "invitation.cancelled", map[string]any{"reason": reason}); err != nil {
		return err
	}
	return advance(ctx, tx, team)
}

// LinkTurnedOffTx gives members whom the directory never listed as one of the team the entry (ids) that it turned off or no longer
// has, by its address (emails), so that they leave like everybody else it took out. The owner stays.
func LinkTurnedOffTx(ctx context.Context, tx *db.Tx, team string, ids, emails []string) error {
	_, err := tx.Exec(ctx, `WITH off AS (SELECT DISTINCT ON (o.email) o.id,o.email FROM unnest($2::text[],$3::text[]) o(id,email) WHERE o.email<>''
  AND NOT EXISTS(SELECT 1 FROM team_scim_users s WHERE s.team_id=$1 AND s.active AND s.email=o.email) AND NOT EXISTS(SELECT 1 FROM team_members l WHERE l.team_id=$1 AND l.active AND l.directory_user_id=o.id) ORDER BY o.email,o.id),
 found AS (SELECT DISTINCT ON (off.id) off.id,m.account_id FROM off JOIN team_members m ON m.team_id=$1 AND m.active AND m.directory_user_id IS NULL JOIN users u ON u.id=m.account_id JOIN teams t ON t.team_id=$1 AND t.owner_account<>m.account_id
  WHERE u.primary_email=off.email AND `+AddressCountsSQL("$1")+` OR EXISTS(SELECT 1 FROM team_company_identities i WHERE i.team_id=$1 AND i.account_id=m.account_id AND lower(i.email)=off.email) ORDER BY off.id,m.account_id)
 UPDATE team_members m SET directory_user_id=f.id FROM (SELECT DISTINCT ON (account_id) id,account_id FROM found ORDER BY account_id,id) f WHERE m.team_id=$1 AND m.account_id=f.account_id`, team, ids, emails)
	return err
}

// followTransferTx takes the former owner out, in the directory's next sync, whom the company had turned off while they were the
// owner and stayed for that.
func followTransferTx(ctx context.Context, tx *db.Tx, team, former string) error {
	rows, err := tx.Query(ctx, `SELECT id,email FROM team_scim_users WHERE team_id=$1 AND NOT active AND email IN (SELECT primary_email FROM users WHERE id=$2 UNION SELECT lower(email) FROM team_company_identities WHERE team_id=$1 AND account_id=$2)`, team, former)
	if err != nil {
		return err
	}
	var ids, emails []string
	var id, email string
	if _, err = pgx.ForEachRow(rows, []any{&id, &email}, func() error {
		ids, emails = append(ids, id), append(emails, email)
		return nil
	}); err != nil {
		return err
	}
	if err = LinkTurnedOffTx(ctx, tx, team, ids, emails); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE team_scim SET revision=revision+1 WHERE team_id=$1`, team)
	return err
}

// UnlinkDirectoryTx makes every directory-managed member an ordinary member again (the directory
// was disconnected) and cancels its held invitations.
func UnlinkDirectoryTx(ctx context.Context, tx *db.Tx, team string) error {
	if _, err := tx.Exec(ctx, `UPDATE team_members SET directory_user_id=NULL,directory_returns=NULL WHERE team_id=$1 AND (directory_user_id IS NOT NULL OR directory_returns IS NOT NULL)`, team); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE team_invitations SET cancelled_at=now() WHERE team_id=$1 AND directory_user_id IS NOT NULL AND accepted_at IS NULL AND cancelled_at IS NULL`, team)
	return err
}

// HoldDirectoryInvitationTx keeps a seat for a directory user without a Paperboat account, or whose email is not in
// a domain the team verified. The invitation has the normal lifetime (lifetimeSeconds); every directory reconcile
// (each event and daily) renews it and moves its role with the group mapping while the user stays in the directory. In
// a verified domain it turns into membership at their first sign-in with that email; anyone else accepts or declines it.
// Somebody who has an account with that email gets the usual invitation mail and finds it in the console's bell; a whole
// company without accounts gets no mail.
func HoldDirectoryInvitationTx(ctx context.Context, tx *db.Tx, team, email, role, directoryUser string, lifetimeSeconds int64, mail config.TransactionalMail) (bool, error) {
	var previous string
	err := tx.QueryRow(ctx, `WITH held AS (SELECT invitation_id,role FROM team_invitations WHERE team_id=$1 AND directory_user_id=$2
 AND accepted_at IS NULL AND cancelled_at IS NULL ORDER BY created_at LIMIT 1 FOR UPDATE)
 UPDATE team_invitations i SET role=$3,expires_at=now()+$4*interval '1 second' FROM held WHERE i.invitation_id=held.invitation_id RETURNING held.role`,
		team, directoryUser, role, lifetimeSeconds).Scan(&previous)
	if err == nil {
		if previous == role {
			return false, nil
		}
		return true, directoryAudit(ctx, tx, "", team, "directory.invitation_role_changed", map[string]any{"role": role})
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	id := "inv_" + uuid.NewString()
	tag, err := tx.Exec(ctx, `INSERT INTO team_invitations(invitation_id,team_id,recipient_email,created_by,expires_at,role,directory_user_id)
 SELECT $1,t.team_id,$3,t.owner_account,now()+$6*interval '1 second',$4,$5 FROM teams t WHERE t.team_id=$2 AND t.deleted_at IS NULL
 AND NOT EXISTS(SELECT 1 FROM team_invitations i WHERE i.team_id=$2 AND i.recipient_email=$3 AND i.accepted_at IS NULL AND i.cancelled_at IS NULL)`,
		id, team, email, role, directoryUser, lifetimeSeconds)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	var known bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE status='active' AND email_verified AND paperboat.canonical_email_address(primary_email)=paperboat.canonical_email_address($1))`, email).Scan(&known); err != nil {
		return false, err
	}
	if known {
		if _, err = (&Service{mail: mail}).enqueueInvitation(ctx, tx, id, false); err != nil {
			return false, err
		}
	}
	return true, directoryAudit(ctx, tx, "", team, "directory.member_invited", map[string]any{"role": role})
}

// AddressCountsSQL says that the address of account u counts for the team: its person proved the mailbox, or the team's own company
// made the account. The word of another team's company does not.
func AddressCountsSQL(team string) string {
	return `(u.email_verified OR u.made_by_company=` + team + ` OR u.made_by_company IN (SELECT c->>'id' FROM team_identity_state s, jsonb_array_elements(s.connections) c WHERE s.team_id=` + team + `))`
}

// AcceptDirectoryInvitationsTx turns held directory invitations for a verified email into
// membership where the team verified that email's domain; called at sign-in.
func AcceptDirectoryInvitationsTx(ctx context.Context, tx *db.Tx, account, email string) error {
	if err := Lock(ctx, tx); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT invitation_id,team_id,role,directory_user_id FROM team_invitations WHERE recipient_email=lower($1) AND directory_user_id IS NOT NULL AND accepted_at IS NULL AND cancelled_at IS NULL AND expires_at>now()
 AND EXISTS(SELECT 1 FROM team_sso_domains d WHERE d.team_id=team_invitations.team_id AND d.domain=split_part(lower($1),'@',2))
 AND EXISTS(SELECT 1 FROM users u WHERE u.id=$2 AND `+AddressCountsSQL("team_invitations.team_id")+`) FOR UPDATE`, email, account)
	if err != nil {
		return err
	}
	type held struct{ id, team, role, user string }
	var invitations []held
	for rows.Next() {
		var h held
		if err := rows.Scan(&h.id, &h.team, &h.role, &h.user); err != nil {
			rows.Close()
			return err
		}
		invitations = append(invitations, h)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, h := range invitations {
		if _, err = ProvisionMemberTx(ctx, tx, h.team, account, h.role, h.user, ""); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE team_invitations SET recipient_account=$2,accepted_at=now() WHERE invitation_id=$1`, h.id, account); err != nil {
			return err
		}
		if err = advance(ctx, tx, h.team); err != nil {
			return err
		}
		if _, err = FollowProviderGroupsTx(ctx, tx, h.team); err != nil {
			return err
		}
	}
	return nil
}

// CompanyInvitationSQL is an open invitation i to team $1 for the account $2, its own confirmed address, or the work address
// $3, which the company and the team's domain vouch for.
const CompanyInvitationSQL = `i.team_id=$1 AND i.accepted_at IS NULL AND i.cancelled_at IS NULL AND i.expires_at>now()
 AND (i.recipient_account=$2 OR i.recipient_account IS NULL AND (paperboat.canonical_email_address(i.recipient_email)=paperboat.canonical_email_address($3)
  OR EXISTS(SELECT 1 FROM users u WHERE u.id=$2 AND u.email_verified AND paperboat.canonical_email_address(u.primary_email)=paperboat.canonical_email_address(i.recipient_email))))`

// AcceptCompanyInvitationTx makes account a member by the invitation of the person's work address, although the account may
// have another one; false without an invitation. The caller holds LockTeam.
func AcceptCompanyInvitationTx(ctx context.Context, tx *db.Tx, account, team, email string) (bool, error) {
	var id, role, directoryUser string
	err := tx.QueryRow(ctx, `SELECT i.invitation_id,i.role,coalesce(i.directory_user_id,'') FROM team_invitations i WHERE `+CompanyInvitationSQL+` ORDER BY i.created_at LIMIT 1 FOR UPDATE`, team, account, email).Scan(&id, &role, &directoryUser)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if directoryUser == "" {
		_, err = AcceptLinkedTx(ctx, tx, account, team, id)
		return true, err
	}
	if _, err = ProvisionMemberTx(ctx, tx, team, account, role, directoryUser, ""); err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, `UPDATE team_invitations SET recipient_account=$2,accepted_at=now() WHERE invitation_id=$1`, id, account); err != nil {
		return false, err
	}
	if _, err = FollowProviderGroupsTx(ctx, tx, team); err != nil {
		return false, err
	}
	return true, advance(ctx, tx, team)
}

// AdvanceTx moves the team generation after a batch of membership changes.
func AdvanceTx(ctx context.Context, tx *db.Tx, team string) error { return advance(ctx, tx, team) }

// AssignableRole reports whether role may be given to a member (every role but owner).
func AssignableRole(role string) bool { return assignableRole(role) }

// MayGrantRole is the rule of the members list for whoever gives a role another way: only the owner makes admins.
func MayGrantRole(actor, role string) bool { return mayGrantRole(actor, role) }

// AuditDirectoryChangeTx records an SSO or directory setting change made by account.
func AuditDirectoryChangeTx(ctx context.Context, tx *db.Tx, account, team, action string, metadata map[string]any, changes ...audit.Change) error {
	return directoryAudit(ctx, tx, account, team, action, metadata, changes...)
}

// SSOGuardTx is the SSO guardrail for one member (PLAN F19-04): with Require SSO on, the team is
// refused without an SSO sign-in within the session length. The owner and SSO-exempt members pass
// (break-glass); each such access without SSO is recorded once a day.
func SSOGuardTx(ctx context.Context, tx *db.Tx, team, account string) error {
	required, err := SSOCheckTx(ctx, tx, team, account)
	if err != nil || !required || db.Credential(ctx) != "" {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE team_members m SET sso_bypass_recorded_at=now() FROM teams t
 WHERE t.team_id=$1 AND m.team_id=t.team_id AND m.account_id=$2 AND m.active
  AND (m.sso_verified_at IS NULL OR m.sso_verified_at <= now()-make_interval(secs=>t.sso_session_seconds))
  AND (m.sso_bypass_recorded_at IS NULL OR m.sso_bypass_recorded_at < now()-interval '1 day')`, team, account)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	return directoryAudit(ctx, tx, account, team, "sso.bypassed", nil)
}

// SSOCheckTx is SSOGuardTx's decision without its record, so a read-only transaction can take it; required is the team's
// setting.
func SSOCheckTx(ctx context.Context, tx *db.Tx, team, account string) (required bool, err error) {
	var ok, member bool
	err = tx.QueryRow(ctx, `SELECT t.sso_required,team_member_sso_ok(t.team_id,$2),EXISTS(SELECT 1 FROM team_members m WHERE m.team_id=t.team_id AND m.account_id=$2 AND m.active)
 FROM teams t WHERE t.team_id=$1`, team, account).Scan(&required, &ok, &member)
	// An agent that an admin removed from the team is refused whether or not the team asks for a sign-in.
	if err == nil && !ok && (required || member && db.Credential(ctx) != "") {
		noteSSOTeam(ctx, team)
		err = ErrSSORequired
	}
	return required, err
}

type ssoTeamKey struct{}

// WithSSOTeam lets the refusal of a request name the team that asks for the sign-in: the checks of this package write it to
// asking. Who reads it still asks whether the person is a member there.
func WithSSOTeam(ctx context.Context, asking *atomic.Pointer[string]) context.Context {
	return context.WithValue(ctx, ssoTeamKey{}, asking)
}

func noteSSOTeam(ctx context.Context, team string) {
	if asking, ok := ctx.Value(ssoTeamKey{}).(*atomic.Pointer[string]); ok {
		asking.Store(&team)
	}
}

// SSOCheckTunnelTx asks a member for the sign-in of the team a tunnel belongs to, whoever made it (ErrSSORequired).
func SSOCheckTunnelTx(ctx context.Context, tx *db.Tx, tunnel, account string) error {
	var team string
	err := tx.QueryRow(ctx, `SELECT coalesce((SELECT x.owner_team_id FROM tunnels x JOIN team_members m ON m.team_id=x.owner_team_id AND m.account_id=$2 AND m.active
 WHERE x.id=$1 AND NOT team_member_sso_ok(x.owner_team_id,$2)),'')`, tunnel, account).Scan(&team)
	if err == nil && team != "" {
		noteSSOTeam(ctx, team)
		return ErrSSORequired
	}
	return err
}

// RecordSSOSignInTx marks an SSO sign-in through organization for every team of it the account
// belongs to (audited per team) and queues JIT provisioning where allowed.
func RecordSSOSignInTx(ctx context.Context, tx *db.Tx, organization, account, email string) error {
	rows, err := tx.Query(ctx, `SELECT record_team_sso_signin($1,$2,$3)`, organization, account, email)
	if err != nil {
		return err
	}
	var verified []string
	for rows.Next() {
		var team string
		if err := rows.Scan(&team); err != nil {
			rows.Close()
			return err
		}
		verified = append(verified, team)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, team := range verified {
		if err := directoryAudit(ctx, tx, account, team, "sso.signed_in", nil); err != nil {
			return err
		}
	}
	return nil
}
