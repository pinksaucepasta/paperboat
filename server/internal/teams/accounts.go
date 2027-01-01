package teams

import (
	"cmp"
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
)

// What sign-in does to teams on a server with its own accounts (package signin): the invitation behind a link is accepted
// with the account it makes, and a new person joins the team the admin chose.

// AcceptLinkedTx makes account a member through the invitation whose link it holds: the link is the proof, so the account's
// address need not be confirmed. The caller holds LockTeam of the invitation's team.
func AcceptLinkedTx(ctx context.Context, tx *db.Tx, account, team, invitation string) (Team, error) {
	if _, err := tx.Exec(ctx, `UPDATE team_invitations SET recipient_account=$2 WHERE invitation_id=$1 AND accepted_at IS NULL AND cancelled_at IS NULL`, invitation, account); err != nil {
		return Team{}, err
	}
	return acceptTx(ctx, tx, account, team, invitation, "link:"+invitation)
}

// JoinNewAccountTx makes a new account a member of the team the admin chose for new people and returns the team's name. joined
// is false when the team is gone, suspended or full, or when they are or were in it already (this brings no former member back):
// the account goes on without it then. The caller holds LockTeam.
func JoinNewAccountTx(ctx context.Context, tx *db.Tx, account, team string) (name string, joined bool, err error) {
	err = tx.QueryRow(ctx, `SELECT coalesce(display_name,team_id) FROM teams WHERE team_id=$1 AND deleted_at IS NULL AND NOT suspended AND NOT sso_required`, team).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	var full *LimitError
	if err = capacity(ctx, tx, account, team); errors.As(err, &full) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true) ON CONFLICT DO NOTHING`, team, account)
	if err != nil || tag.RowsAffected() == 0 {
		return "", false, err
	}
	if err = advance(ctx, tx, team); err != nil {
		return "", false, err
	}
	return name, true, AuditTx(ctx, tx, account, team, "member.joined_by_registration", "registration:"+account, nil)
}

// InviteByServerTx is an invitation into a team by an admin of the server, who need not be in the team. url is the link to
// send by hand when no mail carries it. The caller holds LockTeam.
func (s *Service) InviteByServerTx(ctx context.Context, tx *db.Tx, admin, team, email, role string) (out Invitation, err error) {
	if role == "" {
		role = "member"
	}
	if !assignableRole(role) || role == "billing" {
		return out, ErrInvalid
	}
	if email, err = emailpolicy.Normalize(ctx, tx, email); err != nil {
		return out, err
	}
	var usable bool
	err = tx.QueryRow(ctx, `SELECT deleted_at IS NULL AND NOT suspended FROM teams WHERE team_id=$1`, team).Scan(&usable)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !usable {
		return out, ErrNotFound
	}
	if err != nil {
		return out, err
	}
	pending, err := checkNewInvitation(ctx, tx, team, InviteRequest{Email: email, Role: role})
	if err != nil {
		return out, err
	}
	if pending != "" {
		// The admin has invited them now too, and asked for the mail: no cooldown.
		if _, err = tx.Exec(ctx, `UPDATE team_invitations SET created_by=$2,mail_requested_at=NULL WHERE invitation_id=$1`, pending, admin); err != nil {
			return out, err
		}
		var mailed string
		out, err = s.reinviteTx(ctx, tx, admin, "owner", pending, InviteRequest{OperationID: "admin:" + uuid.NewString()}, &mailed)
		out.URL = cmp.Or(out.URL, mailed)
		return out, err
	}
	if err = reserveInvitationSeatTx(ctx, tx, team); err != nil {
		return out, err
	}
	out = Invitation{InvitationID: "invitation_" + uuid.NewString(), TeamID: team, Email: email, Role: role}
	if err = tx.QueryRow(ctx, `INSERT INTO team_invitations(invitation_id,team_id,recipient_email,created_by,expires_at,role)
 VALUES($1,$2,$3,$4,now()+$5*interval '1 second',$6) RETURNING expires_at`, out.InvitationID, team, email, admin, s.mail.InvitationLifetimeSeconds, role).Scan(&out.ExpiresAt); err != nil {
		return out, err
	}
	var mailed string
	if out.URL, err = s.enqueueInvitation(ctx, tx, out.InvitationID, true, &mailed); err != nil {
		return out, err
	}
	out.URL = cmp.Or(out.URL, mailed)
	if err = advance(ctx, tx, team); err != nil {
		return out, err
	}
	return out, AuditTx(ctx, tx, admin, team, "invitation.sent", "admin:"+out.InvitationID, map[string]any{"recipient_account": ""})
}

// CancelByServerTx takes an open invitation into a team back, for an admin of the server; ErrExpired when it is not open any
// more. The caller holds LockTeam.
func CancelByServerTx(ctx context.Context, tx *db.Tx, admin, team, invitation string) error {
	tag, err := tx.Exec(ctx, `UPDATE team_invitations SET cancelled_at=now() WHERE team_id=$1 AND invitation_id=$2 AND accepted_at IS NULL AND cancelled_at IS NULL AND expires_at>now()`, team, invitation)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrExpired
	}
	if err = advance(ctx, tx, team); err != nil {
		return err
	}
	return AuditTx(ctx, tx, admin, team, "invitation.cancelled", "admin:"+uuid.NewString(), nil)
}
