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
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
	"github.com/pinksaucepasta/paperboat/shared/addrlimit"
)

const (
	maxName = 80
	// mailsPerHour bounds what one address gets from forms anybody can send, asked for from one network;
	// mailsPerHourInAll what it gets from all networks together.
	mailsPerHour      = 5
	mailsPerHourInAll = 20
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
// signedIn: the person is, so wrong ones lock the account; otherwise the network they come from.
func (s *Service) spendTx(ctx context.Context, tx *db.Tx, c checked, signedIn bool) (bool, error) {
	if c.userID == "" || c.stored == "" {
		return false, nil
	}
	refuse, fail := credentials.People.RefuseGuess, credentials.People.FailGuess
	if signedIn {
		refuse, fail = credentials.People.RefuseLocked, credentials.People.Fail
	}
	if err := refuse(ctx, tx, c.userID); err != nil {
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
		locked, err := fail(ctx, tx, c.userID)
		if err != nil {
			return false, err
		}
		return false, s.failedTx(ctx, tx, c.userID, "password", locked)
	}
	if c.stronger != "" {
		return credentials.People.ChangePassword(ctx, tx, c.userID, stored, c.stronger)
	}
	return true, nil
}

// PasswordSignIn answers ErrWrongCredentials for a wrong password, an unknown address and a locked account alike.
func (s *Service) PasswordSignIn(ctx context.Context, email, password string) (Outcome, error) {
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
		if right, err = s.spendTx(ctx, tx, c, false); err != nil || !right {
			return err
		}
		out, err = s.beginTx(ctx, tx, c.userID, methodPassword)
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
	mailed, err := transactionalmail.On(ctx, s.Store.Pool())
	if err != nil {
		return Outcome{}, "", err
	}
	if err = auth.MayRegister(rules, email, mailed, audit.ClientFrom(ctx).IP); err != nil {
		return Outcome{}, "", err
	}
	if err = auth.CheckRoom(ctx, s.Store.Pool(), rules); err != nil {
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
			out, err = s.beginTx(ctx, tx, userID, methodPassword)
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
	if errors.Is(err, ErrMailOff) { // removed since it was read above: sign up as without mail
		return s.SignUp(ctx, email, name, password)
	}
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
	if mailOn, err := transactionalmail.On(ctx, s.Store.Pool()); err != nil {
		return err
	} else if !mailOn {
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
		err = tx.QueryRow(ctx, `SELECT u.id FROM users u JOIN user_credentials c ON c.user_id=u.id WHERE (u.canonical_email=$1 OR paperboat.canonical_email_address(u.primary_email)=$1) AND u.status IN ('active','waiting')`, canonical).Scan(&userID)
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
// up the mails for a forgotten password on the sign-up page, nor another network's from their own.
func mayMailTx(ctx context.Context, tx *db.Tx, form, email string) (bool, error) {
	sum := sha256.Sum256([]byte(email))
	bucket := "sign-in-mail:" + form + ":" + hex.EncodeToString(sum[:])
	now := time.Now().UTC()
	take := func(which string, limit int) (bool, error) {
		// The row is named by the end of its hour: every other counter in this table deletes rows older than a minute.
		count, err := tx.Queries().TakeAuthRateLimit(ctx, dbsqlc.TakeAuthRateLimitParams{BucketKey: bucket + which, RateWindow: now.Truncate(time.Hour).Add(time.Hour), Cutoff: now.Add(-time.Minute)})
		return err == nil && int(count) <= limit, err
	}
	// The network first: what it is refused does not count for everybody.
	if may, err := take(":from:"+addrlimit.Key(audit.ClientFrom(ctx).IP), mailsPerHour); err != nil || !may {
		return false, err
	}
	return take(":all", mailsPerHourInAll)
}

// ChangePassword is for a signed-in person who proves who they are (proveTx; never with a recovery code, as in the admin panel). Every other
// sign-in ends; joined computers, API tokens and AI agents stay.
func (s *Service) ChangePassword(ctx context.Context, userID, sessionID string, p Proof, next string) error {
	if rules, err := signinrules.Read(ctx, s.Store.Pool()); err != nil {
		return err
	} else if !rules.Password {
		return ErrPasswordOff
	}
	c, err := s.check(ctx, byID, userID, p.Password)
	if err != nil {
		return err
	}
	hash, err := credentials.HashPassword(ctx, next)
	if err != nil {
		return err
	}
	var refused error
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		if refused, err = s.proveTx(ctx, tx, c, userID, p); err != nil || refused != nil {
			return err
		}
		// A next authenticator somebody else began with the old password goes with it.
		if err = credentials.People.DropNext(ctx, tx, userID); err != nil {
			return err
		}
		if c.stored == "" {
			tag, err := tx.Exec(ctx, `UPDATE user_credentials SET password_hash=$2 WHERE user_id=$1 AND password_hash IS NULL`, userID, hash)
			if err != nil || tag.RowsAffected() == 0 {
				refused = ErrWrongCredentials // it has one by now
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
		kept, err := keptPasskeysTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		return s.NoticeTx(ctx, tx, userID, "Your password was changed", append(kept, "AI agents, API tokens and computers stay connected until you end them.")...)
	})
	if err != nil {
		return err
	}
	return refused
}

// Proof is what a signed-in person brings to a change of how they sign in.
type Proof struct {
	Password, Code string
	SignedInAt     time.Time // of the session
}

// recentSignIn is how old a sign-in may be that stands for the proof of somebody with neither a password nor an authenticator.
const recentSignIn = 15 * time.Minute

func (p Proof) signedInJustNow() bool { return time.Since(p.SignedInAt) <= recentSignIn }

// proven runs apply once the person proved who they are.
func (s *Service) proven(ctx context.Context, userID string, p Proof, apply func(ctx context.Context, tx *db.Tx) error) error {
	c, err := s.check(ctx, byID, userID, p.Password)
	if err != nil {
		return err
	}
	var refused error
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		if refused, err = s.proveTx(ctx, tx, c, userID, p); err != nil || refused != nil {
			return err
		}
		return apply(ctx, tx)
	})
	if err == nil {
		err = refused
	}
	return err
}

// proveTx is the fresh proof that a change of how somebody signs in needs, so that a stolen open session is not enough: the
// password (c, of userID) where there is one that signs in here, and a code of the authenticator when the second factor is on; with neither, a
// sign-in just now. refused says what was wrong; the caller commits, so that it counts.
func (s *Service) proveTx(ctx context.Context, tx *db.Tx, c checked, userID string, p Proof) (refused, err error) {
	rules, err := signinrules.Read(ctx, tx)
	if err != nil {
		return nil, err
	}
	if !rules.Password {
		c.stored = "" // switched off: nobody can be expected to know it, and it cannot be reset
	}
	if c.stored != "" {
		if right, err := s.spendTx(ctx, tx, c, true); err != nil {
			return nil, err
		} else if !right {
			return ErrWrongCredentials, nil
		}
	}
	on, err := credentials.People.Enrolled(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	if !on {
		if c.stored == "" && !p.signedInJustNow() {
			return ErrSignInAgain, nil
		}
		return nil, nil
	}
	right, err := credentials.People.SpendTOTP(ctx, tx, s.Key, userID, p.Code, time.Now(), true)
	if err != nil || right {
		return nil, err
	}
	return ErrWrongCode, s.failTx(ctx, tx, userID)
}

func cleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxName || strings.ContainsFunc(name, unicode.IsControl) {
		return "", ErrName
	}
	return name, nil
}
