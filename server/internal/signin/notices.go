package signin

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/server/internal/announcements"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

type mail struct {
	subject string
	content transactionalmail.Content
}

func (s *Service) mailTx(ctx context.Context, tx *db.Tx, to string, m mail) error {
	err := transactionalmail.EnqueueTx(ctx, tx, "mail_"+uuid.NewString(), nil, transactionalmail.Compose(s.Mail, to, m.subject, m.content))
	if errors.Is(err, transactionalmail.ErrOff) {
		return ErrMailOff
	}
	return err
}

// NoticeTx tells a person that how they sign in changed, or that a machine was added: by mail, or in the console when there is no mail server or the
// address is not confirmed.
func (s *Service) NoticeTx(ctx context.Context, tx *db.Tx, userID, what string, more ...string) error {
	mailed, err := s.mailNoticeTx(ctx, tx, userID, what, more)
	if err != nil || mailed {
		return err
	}
	// The bell shows the time itself and has room for little: the address comes last, and a long text never stops the change.
	otherwise := "Not you? Set a new password and sign out everywhere else, or ask your admin."
	if s.OutsideProvider {
		otherwise = "Not you? Sign out everywhere else and contact support."
	}
	says := append(slices.Clone(more), otherwise)
	if ip := audit.ClientFrom(ctx).IP; ip != "" {
		says = append(says, "From "+ip+".")
	}
	_, err = tx.Exec(ctx, `INSERT INTO announcements(id,kind,title,body,severity,audience_kind,audience_value,starts_at,created_by,idempotency_key) VALUES($1,'notice',$2,$3,'warning','user',$4,now(),'system',$1)`,
		"announcement_"+uuid.NewString(), what, announcements.Clip(strings.Join(says, " "), announcements.MaxBody), userID)
	return err
}

// AdminPanelNoticeTx tells an admin that how they sign in to the admin panel changed. Only by mail: the console says nothing about the
// panel, whose audit log has every change.
func (s *Service) AdminPanelNoticeTx(ctx context.Context, tx *db.Tx, userID, what string, more ...string) error {
	_, err := s.mailNoticeTx(ctx, tx, userID, what, more)
	return err
}

// mailNoticeTx reports whether the notice could be mailed: there is a mail server and the address is confirmed.
func (s *Service) mailNoticeTx(ctx context.Context, tx *db.Tx, userID, what string, more []string) (bool, error) {
	var email string
	var confirmed bool
	if err := tx.QueryRow(ctx, `SELECT primary_email,email_verified FROM users WHERE id=$1`, userID).Scan(&email, &confirmed); err != nil {
		return false, err
	}
	mailOn, err := transactionalmail.OnTx(ctx, tx)
	if err != nil || !mailOn || !confirmed {
		return false, err
	}
	when := "This happened on " + transactionalmail.Time(time.Now())
	if ip := audit.ClientFrom(ctx).IP; ip != "" {
		when += " from " + ip
	}
	when = strings.Join(append([]string{when + "."}, more...), " ")
	otherwise := "If this was not you, set a new password and sign out everywhere else, or ask the admin of your server."
	if s.OutsideProvider {
		otherwise = "If this was not you, sign out everywhere else and contact support."
	}
	return true, s.mailTx(ctx, tx, email, mail{what, transactionalmail.Content{Heading: what, Paragraphs: []string{when, otherwise},
		Button: &transactionalmail.Button{Label: "Open Paperboat", URL: s.ConsoleOrigin}, Why: "You got this because something changed on your Paperboat account."}})
}

func accountExistsMail(console string) mail {
	return mail{"You already have a Paperboat account", transactionalmail.Content{Heading: "You already have an account",
		Paragraphs: []string{"Somebody, probably you, asked for a new account with this address. It has one already, so nothing was made.",
			"Sign in with your password. If you forgot it, choose “Forgot password” on the sign-in page."},
		Button: &transactionalmail.Button{Label: "Sign in", URL: console}, Why: "You got this because somebody entered this address on the sign-up page."}}
}

func confirmMail(url string) mail {
	return mail{"Confirm your address for Paperboat", transactionalmail.Content{Heading: "Confirm your address",
		Paragraphs: []string{"Your account is made when you open this link. It works once, for 24 hours.", "If you did not ask for an account, do nothing."},
		Button:     &transactionalmail.Button{Label: "Confirm and sign in", URL: url}, Why: "You got this because somebody entered this address on the sign-up page."}}
}

func approvedMail(console string) mail {
	return mail{"You can sign in to Paperboat", transactionalmail.Content{Heading: "You can sign in now",
		Paragraphs: []string{"An admin of the server approved your account."},
		Button:     &transactionalmail.Button{Label: "Sign in", URL: console}, Why: "You got this because somebody made an account with this address."}}
}

func resetMail(url string, byAdmin bool) mail {
	first := "Somebody, probably you, asked for a new password."
	if byAdmin {
		first = "An admin of your server made this link so that you can set a new password."
	}
	return mail{"Set a new Paperboat password", transactionalmail.Content{Heading: "Set a new password",
		Paragraphs: []string{first, "The link works once, for 20 minutes. Using it signs you out everywhere and disconnects your AI agents.", "If you did not ask for it, do nothing: your password stays."},
		Button:     &transactionalmail.Button{Label: "Set a new password", URL: url}, Why: "You got this because this address has a Paperboat account."}}
}

func serverInvitationMail(url string, expires time.Time) mail {
	return mail{"Paperboat invitation", transactionalmail.Content{Heading: "You are invited to Paperboat",
		Paragraphs: []string{"The admin of a Paperboat server invited you. The link makes your account and works once, until " + transactionalmail.Time(expires) + "."},
		Button:     &transactionalmail.Button{Label: "Accept the invitation", URL: url}, Why: "You got this because the server's admin invited this address."}}
}
