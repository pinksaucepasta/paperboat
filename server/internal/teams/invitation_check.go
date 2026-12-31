package teams

import (
	"context"
	"errors"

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

// CheckInvitations says for each address what Invite would do with it, in order, before seats are paid for them. It only
// reads, in one snapshot and without the membership lock, so nobody's change waits for it.
func (s *Service) CheckInvitations(ctx context.Context, account, team string, r InvitationCheckRequest) ([]InvitationCheck, error) {
	if r.Role == "" {
		r.Role = "member"
	}
	if !validID(team) || !assignableRole(r.Role) || len(r.Emails) == 0 || len(r.Emails) > maximumInvitationCheck {
		return nil, ErrInvalid
	}
	var out []InvitationCheck
	err := s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = make([]InvitationCheck, 0, len(r.Emails))
		role, err := viewerRoleTx(ctx, tx, team, account)
		if err != nil {
			return err
		}
		if role == "" {
			return ErrForbidden
		}
		var deleted, suspended bool
		if err = tx.QueryRow(ctx, `SELECT deleted_at IS NOT NULL,suspended FROM teams WHERE team_id=$1`, team).Scan(&deleted, &suspended); err != nil {
			return err
		}
		if deleted || !mayGrantRole(role, r.Role) {
			return ErrForbidden
		}
		if suspended {
			return ErrSuspended
		}
		if _, err = SSOCheckTx(ctx, tx, team, account); err != nil {
			return err
		}
		fresh := map[string]bool{} // addresses a new invitation goes to, as the server spells them
		for _, email := range r.Emails {
			seat, err := invitationSeatTx(ctx, tx, team, role, r.Role, email, fresh)
			if err != nil && !isInvitationRefusal(err) {
				return err
			}
			out = append(out, InvitationCheck{Email: email, Seat: seat, Refused: err})
		}
		return nil
	})
	return out, err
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

func invitationSeatTx(ctx context.Context, tx *db.Tx, team, inviterRole, role, email string, fresh map[string]bool) (seat bool, err error) {
	if email, err = emailpolicy.Normalize(ctx, tx, email); err != nil || fresh[email] {
		return false, err
	}
	pending, err := invitationAnswerTx(ctx, tx, team, InviteRequest{Email: email, Role: role}, len(fresh))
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
	fresh[email] = true
	return true, nil
}
