package usermachines

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/viewerallow"
)

// TerminalWiderShareError is a person who cannot be removed alone: a share for more people lets them in.
type TerminalWiderShareError struct{ Share string } // a team's name or a domain

func (e *TerminalWiderShareError) Error() string {
	return "the terminal is shared with everyone in " + e.Share
}

// RemoveTerminalParticipant keeps one person out of the terminal, whichever shares let them in, until its owner shares it
// with them again. The join code lets nobody new in after it, or they would be back with it; everybody else stays.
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
	if guest, err := s.removeTerminalGuest(ctx, account, sessionID, target); err != nil {
		return SharedTerminalSession{}, err
	} else if !guest {
		if err := s.removeTerminalAccount(ctx, account, current, target, operation, expected); err != nil {
			return SharedTerminalSession{}, err
		}
	}
	return s.TerminalSessionSharing(ctx, account, sessionID)
}

// removeTerminalGuest reports whether target is a guest who joined with the code: a session of this terminal, not an
// account. Without it their connection ends at the next check.
func (s *Service) removeTerminalGuest(ctx context.Context, account, sessionID, target string) (found bool, err error) {
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		removed, err := tx.Exec(ctx, `DELETE FROM terminal_guest_sessions WHERE terminal_session_id=$1 AND id=$2`, sessionID, target)
		if found = err == nil && removed.RowsAffected() > 0; !found {
			return err
		}
		return s.closeCodeTx(ctx, tx, account, sessionID)
	})
	return found, err
}

// closeCodeTx ends the join code for new people, as its expiry does; the guests who are in stay until their own expiry.
func (s *Service) closeCodeTx(ctx context.Context, tx *db.Tx, account, sessionID string) error {
	closed, err := tx.Exec(ctx, `UPDATE terminal_code_access SET expires_at=now() WHERE terminal_session_id=$1 AND enabled AND expires_at>now()`, sessionID)
	if err != nil || closed.RowsAffected() == 0 {
		return err
	}
	return s.auditTerminalCode(ctx, tx, account, sessionID, map[string]any{"enabled": false})
}

func (s *Service) removeTerminalAccount(ctx context.Context, account string, current SharedTerminalSession, target, operation string, expected uint64) error {
	person, err := s.terminalPerson(ctx, account, current, target)
	if err != nil {
		return err
	}
	address := person.address
	if person.policy.Audience == "team" && person.browserTeam {
		var team string
		if err := s.db.Pool().QueryRow(ctx, `SELECT coalesce(nullif(display_name,''),team_id) FROM teams WHERE team_id=$1`, person.policy.TeamID).Scan(&team); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return &TerminalWiderShareError{Share: team}
	}
	for _, entry := range person.policy.AllowedEmails {
		if domain, whole := strings.CutPrefix(entry, "*@"); whole && address != "" && viewerallow.Terminal.Allows([]string{entry}, address) {
			return &TerminalWiderShareError{Share: domain}
		}
	}
	if !person.inTeam && (address == "" || !slices.Contains(person.policy.AllowedEmails, address)) {
		return ErrTerminalParticipantGone
	}
	if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return s.closeCodeTx(ctx, tx, account, current.ID) }); err != nil {
		return err
	}
	if person.inTeam {
		if _, err := teams.NewService(s.db).RemoveTerminalParticipant(ctx, account, current.Sharing.TeamID, current.ID, target, operation, expected); err != nil {
			return err
		}
	}
	err = s.editTerminalBrowserPolicy(ctx, account, current.ID, func(policy *TerminalBrowserAccessPolicy) bool {
		if address == "" || !slices.Contains(policy.AllowedEmails, address) {
			return false
		}
		policy.AllowedEmails, policy.InteractiveEmails = without(policy.AllowedEmails, address), without(policy.InteractiveEmails, address)
		if len(policy.AllowedEmails) == 0 {
			policy.Audience = "owner"
		}
		return true
	})
	if err != nil && person.inTeam {
		return &TerminalAccessHalfChangedError{Now: "They are out of the team share now, but can still open the terminal in a browser.", Err: err}
	}
	return err
}
