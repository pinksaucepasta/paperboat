package signin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
	"github.com/pinksaucepasta/paperboat/server/internal/ipblocks"
	"github.com/pinksaucepasta/paperboat/server/internal/signinlinks"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
)

const (
	maxName = 80
	// mailsPerHour bounds what one address gets from forms anybody can send.
	mailsPerHour = 5
)

// passwordRules reads the rules and refuses what they refuse before any account is looked at: the caller's address, and
// passwords where they are off.
func (s *Service) passwordRules(ctx context.Context) (signinrules.Rules, error) {
	rules, err := signinrules.Read(ctx, s.Store.Pool())
	switch {
	case err != nil:
		return rules, err
	case !rules.SignInFrom(audit.ClientFrom(ctx).IP):
		return rules, signinrules.ErrAddress
	case !rules.Password:
		return rules, ErrPasswordOff
	}
	return rules, nil
}

const (
	byEmail = `SELECT u.id,coalesce(c.password_hash,'') FROM paperboat.users u JOIN paperboat.user_credentials c ON c.user_id=u.id WHERE lower(u.primary_email)=$1`
	byID    = `SELECT u.id,coalesce(c.password_hash,'') FROM paperboat.users u JOIN paperboat.user_credentials c ON c.user_id=u.id WHERE u.id=$1`
)

// checked is a password that was compared with no transaction open: hashing takes long, and a row lock must not wait for it.
type checked struct {
	userID, stored string
	ok             bool
	stronger       string // the hash to store when the stored one is weaker than today's
}

// check compares a password with an account's. An account that does not exist, or has no password, takes as long.
func (s *Service) check(ctx context.Context, query, arg, password string) (checked, error) {
	var c checked
	err := s.Store.Pool().QueryRow(ctx, query, arg).Scan(&c.userID, &c.stored)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return checked{}, err
	}
	if err != nil || c.stored == "" {
		_, _, err = credentials.VerifyPassword(ctx, credentials.NoPassword, password)
		return c, err
	}
	ok, outdated, err := credentials.VerifyPassword(ctx, c.stored, password)
	if err != nil {
		return checked{}, err
	}
	if ok && outdated {
		if c.stronger, err = credentials.Rehash(ctx, password); err != nil {
			return checked{}, err
		}
	}
	c.ok = ok
	return c, nil
}

// spendTx counts the result of a check. False: wrong, or changed meanwhile. ErrLocked: nothing counts now, right or wrong.
func (s *Service) spendTx(ctx context.Context, tx *db.Tx, c checked) (bool, error) {
	if c.userID == "" || c.stored == "" {
		return false, nil
	}
	if err := credentials.People.RefuseLocked(ctx, tx, c.userID); err != nil {
		return false, err
	}
	var id, stored string
	if err := tx.QueryRow(ctx, byID, c.userID).Scan(&id, &stored); err != nil {
		return false, err
	}
	if stored != c.stored {
		return false, nil // changed since it was checked: this attempt proved the old one
	}
	if !c.ok {
		_, err := s.failTx(ctx, tx, c.userID, "password")
		return false, err
	}
	if c.stronger != "" {
		return credentials.People.ChangePassword(ctx, tx, c.userID, stored, c.stronger)
	}
	return true, nil
}

// Waiting is an unfinished sign-in as the browser holds it.
type Waiting struct{ Cookie, CSRF string }

// PasswordSignIn answers ErrWrongCredentials for a wrong password, an unknown address and a locked account alike. waiting is
// a sign-in through a provider that waits for this password, when the person said yes to connecting the provider with it.
func (s *Service) PasswordSignIn(ctx context.Context, email, password string, waiting Waiting) (Outcome, error) {
	if _, err := s.passwordRules(ctx); err != nil {
		return Outcome{}, err
	}
	email, err := emailpolicy.Check(email)
	if err != nil {
		return Outcome{}, ErrWrongCredentials // nobody can have it, so the quick answer tells nothing
	}
	c, err := s.check(ctx, byEmail, email, password)
	if err != nil {
		return Outcome{}, err
	}
	var out Outcome
	var right bool
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = Outcome{}
		var err error
		if right, err = s.spendTx(ctx, tx, c); err != nil || !right {
			return err
		}
		var connect *identity
		if waiting != (Waiting{}) {
			w, err := takeWaitingTx(ctx, tx, waiting.Cookie, stepPassword)
			if err == nil {
				err = w.checkCSRF(waiting.CSRF)
			}
			if err == nil && w.userID != c.userID {
				err = ErrExpired // it waits for somebody else
			}
			if err == nil {
				err = dropWaitingTx(ctx, tx, waiting.Cookie)
			}
			if err != nil {
				return err
			}
			connect = w.connect
		}
		out, err = s.beginTx(ctx, tx, c.userID, methodPassword, connect)
		return err
	})
	if errors.Is(err, credentials.ErrLocked) || err == nil && !right {
		return Outcome{}, ErrWrongCredentials
	}
	return out, err
}

// SignUp makes an account, or with a mail server mails a link that makes it. Whether somebody may sign up is answered before
// any account is looked at. With a mail server the answer never says whether the address has an account; without one there
// is nobody to tell but the caller. browser is the cookie to set: with it the link needs no password.
func (s *Service) SignUp(ctx context.Context, email, name, password string) (out Outcome, browser string, err error) {
	rules, err := s.passwordRules(ctx)
	if err != nil {
		return Outcome{}, "", err
	}
	if name, err = cleanName(name); err != nil {
		return Outcome{}, "", err
	}
	if email, err = emailpolicy.Check(email); err != nil {
		return Outcome{}, "", err
	}
	mailed := s.Mail.Enabled()
	if err = auth.MayRegister(rules, email, mailed, audit.ClientFrom(ctx).IP); err != nil {
		return Outcome{}, "", err
	}
	hash, err := credentials.HashPassword(ctx, password)
	if err != nil {
		return Outcome{}, "", err
	}
	if !mailed {
		err = s.Teams.InMembershipTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			out = Outcome{}
			userID, joined, err := auth.CreateAccountTx(ctx, tx, auth.NewAccount{Email: email, Name: name, Method: methodPassword})
			if err != nil {
				return err
			}
			if err = credentials.People.SetPassword(ctx, tx, userID, hash); err != nil {
				return err
			}
			out, err = s.beginTx(ctx, tx, userID, methodPassword, nil)
			out.JoinedTeam = joined
			return err
		})
		return out, "", err
	}
	defer floor(ctx, time.Now())
	browser = credentials.Token()
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := ipblocks.Check(ctx, tx, audit.ClientFrom(ctx).IP); err != nil {
			return auth.MapIPBlocked(err)
		}
		canonical, err := emailpolicy.Normalize(ctx, tx, email)
		if err != nil {
			return err
		}
		if may, err := mayMailTx(ctx, tx, "sign-up", canonical); err != nil || !may {
			return err
		}
		// To the address of the account, never to another spelling of it, which may be somebody else's.
		var account string
		err = tx.QueryRow(ctx, `SELECT primary_email FROM users WHERE canonical_email=$1 OR paperboat.canonical_email_address(primary_email)=$1`, canonical).Scan(&account)
		if err == nil {
			return s.mailTx(ctx, tx, account, accountExistsMail(s.ConsoleOrigin))
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		token, err := signinlinks.CreateTx(ctx, tx, signinlinks.Link{Kind: signinlinks.ConfirmEmail, Email: email, Mailed: true, CreatedBy: "registration",
			ExpiresAt: time.Now().Add(signinlinks.ConfirmLifetime), Name: name, PasswordHash: hash, Browser: credentials.Hash(browser)})
		if err != nil {
			return err
		}
		return s.mailTx(ctx, tx, canonicalInput(email), confirmMail(signinlinks.URL(s.ConsoleOrigin, token)))
	})
	if err != nil {
		return Outcome{}, "", err
	}
	return Outcome{State: StateConfirmEmail}, browser, nil
}

// Forgot mails a link for a new password when the address has an account. The answer is the same when it has none.
func (s *Service) Forgot(ctx context.Context, email string) error {
	if _, err := s.passwordRules(ctx); err != nil {
		return err
	}
	if !s.Mail.Enabled() {
		return ErrMailOff
	}
	defer floor(ctx, time.Now())
	return s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// As at sign-up, every form of an address is one account; the mail goes to the form the account has.
		canonical, err := emailpolicy.Normalize(ctx, tx, email)
		if err != nil {
			return err
		}
		var userID string
		err = tx.QueryRow(ctx, `SELECT u.id FROM users u JOIN user_credentials c ON c.user_id=u.id WHERE (u.canonical_email=$1 OR paperboat.canonical_email_address(u.primary_email)=$1) AND u.status='active'`, canonical).Scan(&userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if may, err := mayMailTx(ctx, tx, "forgot", canonical); err != nil || !may {
			return err
		}
		_, _, err = s.resetLinkTx(ctx, tx, userID, "forgot")
		return err
	})
}

// mayMailTx counts the mails that forms anybody can send make for one address, each form apart: nobody may use
// up the mails for a forgotten password on the sign-up page.
func mayMailTx(ctx context.Context, tx *db.Tx, form, email string) (bool, error) {
	sum := sha256.Sum256([]byte(email))
	now := time.Now().UTC()
	// The row is named by the end of its hour: every other counter in this table deletes rows older than a minute.
	count, err := tx.Queries().TakeAuthRateLimit(ctx, dbsqlc.TakeAuthRateLimitParams{BucketKey: "sign-in-mail:" + form + ":" + hex.EncodeToString(sum[:]), RateWindow: now.Truncate(time.Hour).Add(time.Hour), Cutoff: now.Add(-time.Minute)})
	return int(count) <= mailsPerHour, err
}

// ChangePassword is for a signed-in person: the present password, or none for somebody who has only used a provider so far,
// and a code of the authenticator when the second factor is on (never a recovery code, as in the admin panel). Every other
// sign-in ends; joined computers, API tokens and AI agents stay.
func (s *Service) ChangePassword(ctx context.Context, userID, sessionID, current, code, next string) error {
	c, err := s.check(ctx, byID, userID, current)
	if err != nil {
		return err
	}
	hash, err := credentials.HashPassword(ctx, next)
	if err != nil {
		return err
	}
	var wrong, wrongCode bool
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		wrong, wrongCode = false, false
		if c.stored != "" {
			right, err := s.spendTx(ctx, tx, c)
			if err != nil || !right {
				wrong = true
				return err
			}
		}
		on, err := credentials.People.Enrolled(ctx, tx, userID)
		if err != nil {
			return err
		}
		if on {
			right, err := credentials.People.SpendTOTP(ctx, tx, s.Key, userID, code, time.Now(), true)
			if err != nil {
				return err
			}
			if !right {
				wrongCode = true
				_, err = s.failTx(ctx, tx, userID, "code")
				return err
			}
			if err = credentials.People.DropNext(ctx, tx, userID); err != nil {
				return err
			}
		}
		if c.stored == "" {
			tag, err := tx.Exec(ctx, `UPDATE user_credentials SET password_hash=$2 WHERE user_id=$1 AND password_hash IS NULL`, userID, hash)
			if err != nil || tag.RowsAffected() == 0 {
				wrong = true // it has one by now
				return err
			}
		} else if err = credentials.People.SetPassword(ctx, tx, userID, hash); err != nil {
			return err
		}
		if err := s.endSignInsTx(ctx, tx, userID, sessionID); err != nil {
			return err
		}
		if err := s.eventTx(ctx, tx, userID, "user.password_changed", nil); err != nil {
			return err
		}
		return s.NoticeTx(ctx, tx, userID, "Your password was changed", "Your AI agents, API tokens and computers stay connected; you end them on their own pages.")
	})
	switch {
	case err != nil:
		return err
	case wrongCode:
		return ErrWrongCode
	case wrong:
		return ErrWrongCredentials
	}
	return nil
}

func cleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxName || strings.ContainsFunc(name, unicode.IsControl) {
		return "", ErrName
	}
	return name, nil
}
