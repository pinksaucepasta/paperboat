package signin

import (
	"context"
	"errors"
	"fmt"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/passkeys"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
)

// Passkeys of the console. One takes the place of the password and the second factor, so it follows the password's rule:
// where an admin switched passwords off, people sign in through their provider only, and a passkey would go round it. It never
// counts as the way back into an account (Disconnect).

// passkeyError says a refusal of package passkeys in this package's words.
func passkeyError(err error) error {
	for _, known := range []struct{ is, says error }{
		{passkeys.ErrUnknown, fmt.Errorf("%w: %w", ErrPasskeyUnknown, ErrPasskeyRefused)}, {passkeys.ErrLast, ErrLastMethod},
		{passkeys.ErrRefused, ErrPasskeyRefused}, {passkeys.ErrLimit, ErrPasskeyLimit}, {passkeys.ErrKnown, ErrPasskeyKnown},
		{passkeys.ErrExpired, ErrExpired}, {passkeys.ErrNotFound, ErrNotFound}, {passkeys.ErrName, ErrInvalid}, {passkeys.ErrOff, ErrNotFound},
	} {
		if errors.Is(err, known.is) {
			return fmt.Errorf("%w: %w", known.says, err)
		}
	}
	return err
}

// StartPasskeySignIn is what the browser is asked to sign in with.
func (s *Service) StartPasskeySignIn(ctx context.Context) (any, error) {
	if _, err := s.passwordRules(ctx); err != nil {
		return nil, err
	}
	options, err := s.Passkeys.StartSignIn(ctx, s.Store.Pool())
	return options, passkeyError(err)
}

// PasskeySignIn answers ErrPasskeyRefused for a passkey that is wrong or unknown (then ErrPasskeyUnknown too), and for a disabled account.
func (s *Service) PasskeySignIn(ctx context.Context, response []byte) (out Outcome, err error) {
	if _, err = s.passwordRules(ctx); err != nil {
		return Outcome{}, err
	}
	proof, err := s.Passkeys.Check(ctx, s.Store.Pool(), response)
	if err != nil {
		return Outcome{}, passkeyError(err)
	}
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		if err = s.Passkeys.UseTx(ctx, tx, proof); err != nil {
			return err
		}
		out, err = s.beginTx(ctx, tx, proof.Owner, methodPasskey)
		return err
	})
	if errors.Is(err, auth.ErrAccountBanned) {
		err = ErrPasskeyRefused
	}
	if err != nil {
		return Outcome{}, passkeyError(err)
	}
	return out, nil
}

// afterPasskeysTx goes with a finished sign-in; where it offers a passkey, that is once.
func (s *Service) afterPasskeysTx(ctx context.Context, tx *db.Tx, userID string, offers bool) (*passkeys.AfterSignIn, error) {
	if s.Passkeys == nil {
		return nil, nil
	}
	rules, err := signinrules.Read(ctx, tx)
	if err != nil || !rules.Password {
		return nil, err
	}
	name, err := emailTx(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	return s.Passkeys.AfterSignInTx(ctx, tx, userID, name, offers)
}

// keptPasskeysTx is what the notice of a new password says about the passkeys, which stay.
func keptPasskeysTx(ctx context.Context, tx *db.Tx, userID string) ([]string, error) {
	var console, panel bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM sign_in_passkeys WHERE user_id=$1),EXISTS(SELECT 1 FROM sign_in_passkeys p JOIN operator_accounts o ON o.id=p.operator_id WHERE o.user_id=$1)`, userID).Scan(&console, &panel)
	if err != nil {
		return nil, err
	}
	where := ""
	switch {
	case console && panel:
		where = "under Account and in the admin panel"
	case console:
		where = "under Account"
	case panel:
		where = "in the admin panel, under My sign-in"
	default:
		return nil, nil
	}
	return []string{"Your passkeys still work. Remove any not yours " + where + "."}, nil
}

func emailTx(ctx context.Context, tx *db.Tx, userID string) (email string, err error) {
	err = tx.QueryRow(ctx, `SELECT primary_email FROM users WHERE id=$1`, userID).Scan(&email)
	return email, err
}

func (s *Service) PasskeysOf(ctx context.Context, userID string) (passkeys.List, error) {
	list, err := s.Passkeys.List(ctx, s.Store.Pool(), userID)
	return list, passkeyError(err)
}

// StartPasskey is what the browser is asked to make a passkey with, for a signed-in person who proves who they are again.
func (s *Service) StartPasskey(ctx context.Context, userID, current, code string) (options any, err error) {
	if _, err = s.passwordRules(ctx); err != nil {
		return nil, err
	}
	c, err := s.check(ctx, byID, userID, current)
	if err != nil {
		return nil, err
	}
	var refused error
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		if refused, err = s.proveTx(ctx, tx, c, userID, code); err != nil || refused != nil {
			return err
		}
		name, err := emailTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		options, err = s.Passkeys.StartAddTx(ctx, tx, userID, name)
		return err
	})
	if err == nil {
		err = refused
	}
	if err != nil {
		return nil, passkeyError(err)
	}
	return options, nil
}

func (s *Service) passkeyEventTx(ctx context.Context, tx *db.Tx, userID, event, name string, changes ...audit.Change) error {
	return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: event, ResourceType: "user", ResourceID: userID, TargetName: name, Changes: changes})
}

// AddPasskey stores what the browser made for StartPasskey, or for the offer after a sign-in.
func (s *Service) AddPasskey(ctx context.Context, userID string, response []byte) error {
	return passkeyError(s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		name, err := s.Passkeys.AddTx(ctx, tx, userID, response, auth.BrowserName(audit.ClientFrom(ctx).UserAgent))
		if err != nil {
			return err
		}
		if err = s.passkeyEventTx(ctx, tx, userID, "user.passkey_added", name); err != nil {
			return err
		}
		return s.NoticeTx(ctx, tx, userID, "A passkey was added to your account", "It signs in without your password until you remove it under Account.")
	}))
}

func (s *Service) RenamePasskey(ctx context.Context, userID, id, name string) error {
	return passkeyError(s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		before, after, err := s.Passkeys.RenameTx(ctx, tx, userID, id, name)
		if err != nil || before == after {
			return err
		}
		return s.passkeyEventTx(ctx, tx, userID, "user.passkey_renamed", after, audit.Change{Field: "name", Before: before, After: after})
	}))
}

func (s *Service) RemovePasskey(ctx context.Context, userID, id string) error {
	return passkeyError(s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		name, err := s.Passkeys.RemoveTx(ctx, tx, userID, id)
		if err != nil {
			return err
		}
		if err = s.passkeyEventTx(ctx, tx, userID, "user.passkey_removed", name); err != nil {
			return err
		}
		return s.NoticeTx(ctx, tx, userID, "A passkey was removed from your account")
	}))
}

// AnswerPasskeyOffer is "Not now": no sign-in offers this person a passkey again.
func (s *Service) AnswerPasskeyOffer(ctx context.Context, userID string) error {
	return s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		return s.Passkeys.AnswerOfferTx(ctx, tx, userID)
	})
}
