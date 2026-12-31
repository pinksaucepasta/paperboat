package teams

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
)

type InvitationCheckRequest struct {
	Emails []string `json:"emails"`
	Role   string   `json:"role,omitempty"`
}

// InvitationCheck is what inviting one address would do now.
type InvitationCheck struct {
	Email string
	// Seat: the invitation would take a seat; an open one is only sent again.
	Seat bool
	// Refused is why the server would not make it, whatever the seats; nil when it would.
	Refused error
}

const maximumInvitationCheck = 20

var errOnlyChecked = errors.New("only checked")

// CheckInvitations says for each address what Invite would do with it, in order, before seats are paid for them. It makes
// the invitations in a transaction that it rolls back, so that two spellings of one address and the limits count as they will.
func (s *Service) CheckInvitations(ctx context.Context, account, team string, r InvitationCheckRequest) ([]InvitationCheck, error) {
	if r.Role == "" {
		r.Role = "member"
	}
	if !validID(team) || !assignableRole(r.Role) || len(r.Emails) == 0 || len(r.Emails) > maximumInvitationCheck {
		return nil, ErrInvalid
	}
	var out []InvitationCheck
	err := s.inMembershipTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = make([]InvitationCheck, 0, len(r.Emails))
		if err := LockTeam(ctx, tx, team); err != nil {
			return err
		}
		t, err := readForWriteTx(ctx, tx, team, []string{account})
		if err != nil {
			return err
		}
		m, ok := currentMember(t, account)
		if !ok || t.Deleted || !mayGrantRole(m.Role, r.Role) {
			return ErrForbidden
		}
		if t.Suspended {
			return ErrSuspended
		}
		if err = SSOGuardTx(ctx, tx, team, account); err != nil {
			return err
		}
		for _, email := range r.Emails {
			seat, err := checkInvitationTx(ctx, tx, account, team, m.Role, r.Role, email)
			if err != nil && !isInvitationRefusal(err) {
				return err
			}
			out = append(out, InvitationCheck{Email: email, Seat: seat, Refused: err})
		}
		return errOnlyChecked
	})
	if errors.Is(err, errOnlyChecked) {
		return out, nil
	}
	return nil, err
}

// isInvitationRefusal: an answer about the address, not a failure to look.
func isInvitationRefusal(err error) bool {
	for _, refusal := range []error{emailpolicy.ErrInvalid, ErrAlreadyMember, ErrDomainNotVerified, ErrLimit, ErrForbidden} {
		if errors.Is(err, refusal) {
			return true
		}
	}
	return false
}

func checkInvitationTx(ctx context.Context, tx *db.Tx, account, team, inviterRole, role, email string) (seat bool, err error) {
	if email, err = emailpolicy.Normalize(ctx, tx, email); err != nil {
		return false, err
	}
	pending, err := checkNewInvitation(ctx, tx, team, InviteRequest{Email: email, Role: role})
	if err != nil {
		return false, err
	}
	if pending != "" {
		var held string
		if err = tx.QueryRow(ctx, `SELECT role FROM team_invitations WHERE invitation_id=$1`, pending).Scan(&held); err == nil && !mayGrantRole(inviterRole, held) {
			err = ErrForbidden
		}
		return false, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO team_invitations(invitation_id,team_id,recipient_email,created_by,expires_at,role)
 VALUES($1,$2,$3,$4,now()+interval '1 hour',$5)`, "invitation_"+uuid.NewString(), team, email, account, role)
	return err == nil, err
}
