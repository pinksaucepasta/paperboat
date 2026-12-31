package signin

import (
	"context"
	"crypto/subtle"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/passkeys"
	"github.com/pinksaucepasta/paperboat/server/internal/signinlinks"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

// LinkInfo is what the page of a one-time link shows and asks for.
type LinkInfo struct {
	Kind          string    `json:"kind"`
	ExpiresAt     time.Time `json:"expires_at"`
	Email         string    `json:"email"`
	TeamName      string    `json:"team_name,omitempty"`
	NeedsName     bool      `json:"needs_name"`
	NeedsPassword bool      `json:"needs_password"`

	userID string // the account the link is for, if there is one
	teamID string // invitation
	link   signinlinks.Link
}

// linkTx reads a link and what it needs from the person. It uses nothing up.
func linkTx(ctx context.Context, tx *db.Tx, token, browser string) (LinkInfo, error) {
	l, err := signinlinks.ReadTx(ctx, tx, token)
	if err != nil {
		return LinkInfo{}, err
	}
	out := LinkInfo{Kind: l.Kind, ExpiresAt: l.ExpiresAt, Email: l.Email, userID: l.UserID, link: l}
	if out.userID == "" {
		err = tx.QueryRow(ctx, `SELECT id FROM users WHERE canonical_email=paperboat.canonical_email_address($1) OR paperboat.canonical_email_address(primary_email)=paperboat.canonical_email_address($1)`, l.Email).Scan(&out.userID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return LinkInfo{}, err
		}
	}
	switch l.Kind {
	case signinlinks.Reset:
		out.NeedsPassword = true
	case signinlinks.Invitation, signinlinks.FirstAdmin:
		out.NeedsName, out.NeedsPassword = out.userID == "", true
	case signinlinks.ConfirmEmail:
		if out.userID != "" {
			return LinkInfo{}, signinlinks.ErrInvalid // the address got its account another way meanwhile
		}
		out.NeedsPassword = browser == "" || subtle.ConstantTimeCompare(credentials.Hash(browser), l.Browser) != 1
	}
	if l.InvitationID == "" {
		return out, nil
	}
	err = tx.QueryRow(ctx, `SELECT t.team_id,coalesce(t.display_name,t.team_id) FROM team_invitations i JOIN teams t USING(team_id)
 WHERE i.invitation_id=$1 AND i.accepted_at IS NULL AND i.cancelled_at IS NULL AND i.expires_at>now() AND t.deleted_at IS NULL AND NOT t.suspended`, l.InvitationID).Scan(&out.teamID, &out.TeamName)
	if errors.Is(err, pgx.ErrNoRows) {
		return LinkInfo{}, signinlinks.ErrInvalid // accepted, cancelled, or the team is gone
	}
	return out, err
}

// InspectLink says what a link is for. It never uses the link up: mail programs open links on their own.
func (s *Service) InspectLink(ctx context.Context, token, browser string) (out LinkInfo, err error) {
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out, err = linkTx(ctx, tx, token, browser)
		return err
	})
	return out, err
}

// LinkUse is what the person entered on the page of a link.
type LinkUse struct {
	Token, Name, Password string
	Browser               string // the cookie of the browser that signed up
	AdminPanel            bool   // the request comes from the admin panel's address: only there a link opens the panel
}

// UseLink does what the link is for, once.
func (s *Service) UseLink(ctx context.Context, in LinkUse) (Outcome, error) {
	info, err := s.InspectLink(ctx, in.Token, in.Browser)
	if err != nil {
		return Outcome{}, err
	}
	use := linkUse{LinkUse: in, LinkInfo: info}
	if info.NeedsName {
		if use.Name, err = cleanName(in.Name); err != nil {
			return Outcome{}, err
		}
	}
	admin := info.Kind == signinlinks.Admin || info.Kind == signinlinks.FirstAdmin
	if admin && !in.AdminPanel {
		return Outcome{}, ErrForbidden
	}
	if !admin {
		if _, err = s.passwordRules(ctx); err != nil {
			return Outcome{}, err
		}
	}
	// Passwords are hashed before the transaction, so that no row lock waits for it.
	switch {
	case info.Kind == signinlinks.Invitation && info.userID != "":
		if use.present, err = s.check(ctx, byID, info.userID, in.Password); err != nil {
			return Outcome{}, err
		}
	case info.Kind == signinlinks.ConfirmEmail:
		if info.NeedsPassword {
			if use.present.ok, _, err = credentials.VerifyPassword(ctx, info.link.PasswordHash, in.Password); err != nil {
				return Outcome{}, err
			}
		} else {
			use.present.ok = true
		}
	case info.Kind != signinlinks.Admin || in.Password != "":
		if use.hash, err = credentials.HashPassword(ctx, in.Password); err != nil {
			return Outcome{}, err
		}
	}
	return s.useLink(ctx, use)
}

type linkUse struct {
	LinkUse
	LinkInfo
	present checked // the password of an account there is, or the one chosen at sign-up
	hash    string  // a new password
}

func (s *Service) useLink(ctx context.Context, use linkUse) (Outcome, error) {
	var out Outcome
	var wrong bool
	err := s.Teams.InMembershipTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out, wrong = Outcome{}, false
		if use.teamID != "" {
			if err := teams.LockTeam(ctx, tx, use.teamID); err != nil {
				return err
			}
		}
		// Read again, now with the row locked: two uses at once, or an account made since, start over.
		now, err := linkTx(ctx, tx, use.Token, use.Browser)
		if err != nil {
			return err
		}
		if now.userID != use.userID || now.teamID != use.teamID {
			return signinlinks.ErrInvalid
		}
		// Ending the person's sign-ins ends their open links too, so a link that no wrong password can keep is used up first.
		mayStay := use.Kind == signinlinks.Invitation || use.Kind == signinlinks.ConfirmEmail
		if !mayStay {
			if err = signinlinks.TakeTx(ctx, tx, use.Token); err != nil {
				return err
			}
		}
		switch use.Kind {
		case signinlinks.Invitation:
			out, wrong, err = s.useInvitationTx(ctx, tx, use)
		case signinlinks.ConfirmEmail:
			if !use.present.ok {
				wrong = true
				return signinlinks.FailTx(ctx, tx, use.Token)
			}
			out, err = s.useConfirmTx(ctx, tx, use)
		case signinlinks.Reset:
			out, err = s.useResetTx(ctx, tx, use)
		case signinlinks.FirstAdmin:
			out, err = s.useFirstAdminTx(ctx, tx, use)
		case signinlinks.Admin:
			out, err = s.useAdminTx(ctx, tx, use)
		default:
			err = signinlinks.ErrInvalid
		}
		if err != nil || wrong || !mayStay {
			return err
		}
		return signinlinks.TakeTx(ctx, tx, use.Token)
	})
	if errors.Is(err, credentials.ErrLocked) || err == nil && wrong {
		return Outcome{}, ErrWrongCredentials
	}
	return out, err
}

// useInvitationTx makes the account of somebody new, or takes the password of the account there is, and accepts.
func (s *Service) useInvitationTx(ctx context.Context, tx *db.Tx, use linkUse) (out Outcome, wrong bool, err error) {
	userID := use.userID
	if userID != "" {
		right, err := s.spendTx(ctx, tx, use.present, false)
		if err != nil || !right {
			return Outcome{}, true, err
		}
		if _, err = auth.ApproveTx(ctx, tx, userID, true); err != nil {
			return Outcome{}, false, err
		}
		if use.teamID != "" {
			// Only the team that invited them takes them in. Confirming the address would first put them into the team for new people,
			// and when that is this team, the invitation could never be accepted.
			if _, err = tx.Exec(ctx, `UPDATE user_credentials SET joins_team=false WHERE user_id=$1`, userID); err != nil {
				return Outcome{}, false, err
			}
		}
		if use.link.Mailed {
			if _, err = s.confirmAddressTx(ctx, tx, userID); err != nil {
				return Outcome{}, false, err
			}
		}
	} else {
		if userID, _, err = auth.CreateAccountTx(ctx, tx, auth.NewAccount{Email: use.Email, Name: use.Name, Proven: use.link.Mailed, Invited: true, Method: methodLink}); err != nil {
			return Outcome{}, false, err
		}
		if err = credentials.People.SetPassword(ctx, tx, userID, use.hash); err != nil {
			return Outcome{}, false, err
		}
	}
	if use.teamID != "" {
		if _, err = teams.AcceptLinkedTx(ctx, tx, userID, use.teamID, use.link.InvitationID); err != nil {
			return Outcome{}, false, err
		}
	}
	out, err = s.beginTx(ctx, tx, userID, methodLink)
	if use.teamID != "" {
		out.JoinedTeam = &auth.JoinedTeam{ID: use.teamID, Name: use.TeamName}
	}
	return out, false, err
}

// useConfirmTx makes the account that somebody asked for with an address that is now proven to be theirs.
func (s *Service) useConfirmTx(ctx context.Context, tx *db.Tx, use linkUse) (Outcome, error) {
	userID, joined, err := auth.CreateAccountTx(ctx, tx, auth.NewAccount{Email: use.Email, Name: use.link.Name, Proven: true, Admitted: true, Method: methodPassword})
	if err != nil {
		return Outcome{}, err
	}
	if err = credentials.People.SetPassword(ctx, tx, userID, use.link.PasswordHash); err != nil {
		return Outcome{}, err
	}
	out, err := s.beginTx(ctx, tx, userID, methodLink)
	out.JoinedTeam = joined
	return out, err
}

// useResetTx sets a new password and ends every sign-in of the person. The second factor is still asked for, and its lock
// stays: a link must not buy fresh guesses at the code.
func (s *Service) useResetTx(ctx context.Context, tx *db.Tx, use linkUse) (Outcome, error) {
	var joined *auth.JoinedTeam
	var err error
	if use.link.Mailed {
		if joined, err = s.confirmAddressTx(ctx, tx, use.userID); err != nil {
			return Outcome{}, err
		}
	}
	// After it, so that the notice names only what is left.
	if err = s.newPasswordTx(ctx, tx, use.userID, use.hash); err != nil {
		return Outcome{}, err
	}
	out, err := s.beginTx(ctx, tx, use.userID, methodLink)
	out.JoinedTeam = joined
	return out, err
}

func (s *Service) newPasswordTx(ctx context.Context, tx *db.Tx, userID, hash string) error {
	if err := credentials.People.SetPassword(ctx, tx, userID, hash); err != nil {
		return err
	}
	if err := credentials.People.DropNext(ctx, tx, userID); err != nil {
		return err
	}
	if err := s.endSignInsTx(ctx, tx, userID, ""); err != nil {
		return err
	}
	if err := endAgentsTx(ctx, tx, userID); err != nil {
		return err
	}
	if err := s.eventTx(ctx, tx, userID, "user.password_reset", nil); err != nil {
		return err
	}
	kept, err := keptPasskeysTx(ctx, tx, userID)
	if err != nil {
		return err
	}
	return s.NoticeTx(ctx, tx, userID, "A new password was set through a link", kept...)
}

// useFirstAdminTx makes the first admin of the server. The link came from the server's own machine, so the address counts as
// theirs and the address rule for admins does not apply to this one session.
func (s *Service) useFirstAdminTx(ctx context.Context, tx *db.Tx, use linkUse) (Outcome, error) {
	found, err := operatorauth.ActiveAdminTx(ctx, tx)
	if err != nil {
		return Outcome{}, err
	}
	if found {
		return Outcome{}, signinlinks.ErrInvalid
	}
	userID := use.userID
	if userID == "" {
		if userID, _, err = auth.CreateAccountTx(ctx, tx, auth.NewAccount{Email: use.Email, Name: use.Name, Proven: true, Invited: true, Method: methodLink}); err != nil {
			return Outcome{}, err
		}
		err = credentials.People.SetPassword(ctx, tx, userID, use.hash)
	} else if _, err = auth.ApproveTx(ctx, tx, userID, true); err == nil {
		if _, err = s.confirmAddressTx(ctx, tx, userID); err == nil {
			err = s.newPasswordTx(ctx, tx, userID, use.hash)
		}
	}
	if err != nil {
		return Outcome{}, err
	}
	operatorID, err := operatorauth.GrantTx(ctx, tx, userID, "admin")
	if err != nil {
		return Outcome{}, err
	}
	return s.beginAdminTx(ctx, tx, operatorID, true)
}

// useAdminTx opens the admin panel from any address for an admin who is locked out, with a new password or without the lost
// second factor when they asked for that on the server’s machine.
func (s *Service) useAdminTx(ctx context.Context, tx *db.Tx, use linkUse) (Outcome, error) {
	operatorID, _, err := operatorauth.AccountOperatorTx(ctx, tx, use.userID)
	if errors.Is(err, operatorauth.ErrNotFound) {
		return Outcome{}, signinlinks.ErrInvalid
	}
	if err != nil {
		return Outcome{}, err
	}
	if use.link.ResetsFactor {
		if err = credentials.People.RemoveFactor(ctx, tx, use.userID); err != nil {
			return Outcome{}, err
		}
		// A passkey is a second factor too, and may be on what was lost.
		if err = passkeys.RemoveAccountsTx(ctx, tx, use.userID); err != nil {
			return Outcome{}, err
		}
		if err = s.endSignInsTx(ctx, tx, use.userID, ""); err != nil {
			return Outcome{}, err
		}
		if err = s.eventTx(ctx, tx, use.userID, "user.second_factor_off", map[string]any{"by": "admin link"}); err != nil {
			return Outcome{}, err
		}
		if err = s.NoticeTx(ctx, tx, use.userID, "Two-step sign-in was turned off"); err != nil {
			return Outcome{}, err
		}
	}
	if use.hash != "" {
		if err = s.newPasswordTx(ctx, tx, use.userID, use.hash); err != nil {
			return Outcome{}, err
		}
	}
	// Wrong passwords that somebody else typed must not keep the admin out of the way back in.
	if err = credentials.People.Clear(ctx, tx, use.userID); err != nil {
		return Outcome{}, err
	}
	return s.beginAdminTx(ctx, tx, operatorID, true)
}

func (s *Service) beginAdminTx(ctx context.Context, tx *db.Tx, operatorID string, anyAddress bool) (Outcome, error) {
	session, err := s.Operators.BeginTx(ctx, tx, operatorID, anyAddress)
	if err != nil {
		return Outcome{}, err
	}
	state := stepFactorSetup
	if session.MFA == operatorauth.MFAVerify {
		state = stepFactor
	}
	return Outcome{State: state, Operator: &session}, nil
}

// resetLinkTx makes a link for a new password: mailed, or returned to hand over.
func (s *Service) resetLinkTx(ctx context.Context, tx *db.Tx, userID, by string) (url string, expires time.Time, err error) {
	var email string
	if err = tx.QueryRow(ctx, `SELECT primary_email FROM users WHERE id=$1`, userID).Scan(&email); err != nil {
		return "", expires, err
	}
	mailOn, err := transactionalmail.OnTx(ctx, tx)
	if err != nil {
		return "", expires, err
	}
	expires = time.Now().Add(signinlinks.ResetLifetime)
	token, err := signinlinks.CreateTx(ctx, tx, signinlinks.Link{Kind: signinlinks.Reset, Email: email, UserID: userID, Mailed: mailOn, CreatedBy: by, ExpiresAt: expires})
	if err != nil {
		return "", expires, err
	}
	url = signinlinks.URL(s.ConsoleOrigin, token)
	if mailOn {
		return "", expires, s.mailTx(ctx, tx, email, resetMail(url, by != "forgot"))
	}
	return url, expires, nil
}

// AdminLinkTx makes the link that `paperboat-server admin link` prints: for the first admin while there is none, otherwise a
// sign-in for the admin with this address that works from anywhere.
func AdminLinkTx(ctx context.Context, tx *db.Tx, adminOrigin, email string, resetsFactor bool) (url string, l signinlinks.Link, err error) {
	l = signinlinks.Link{Kind: signinlinks.FirstAdmin, Email: canonicalInput(email), CreatedBy: "server", ExpiresAt: time.Now().Add(signinlinks.AdminLifetime)}
	found, err := operatorauth.ActiveAdminTx(ctx, tx)
	if err != nil {
		return "", l, err
	}
	if found {
		var role string
		err = tx.QueryRow(ctx, `SELECT u.id FROM users u WHERE lower(u.primary_email)=$1`, l.Email).Scan(&l.UserID)
		if err == nil {
			_, role, err = operatorauth.AccountOperatorTx(ctx, tx, l.UserID)
		}
		if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, operatorauth.ErrNotFound) || err == nil && role != "admin" {
			return "", l, ErrNotFound
		}
		if err != nil {
			return "", l, err
		}
		l.Kind, l.ResetsFactor = signinlinks.Admin, resetsFactor
	}
	token, err := signinlinks.CreateTx(ctx, tx, l)
	if err != nil {
		return "", l, err
	}
	return signinlinks.URL(adminOrigin, token), l, nil
}
