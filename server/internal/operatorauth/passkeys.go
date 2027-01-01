package operatorauth

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/server/internal/announcements"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/passkeys"
)

// Passkeys of the admin panel. One stands for the password and the authenticator together, so a sign-in with it is complete;
// only an operator who has no authenticator yet still sets one up first, which stays the way back in.

// StartPasskeySignIn is what the browser is asked to sign in with.
func (s *Service) StartPasskeySignIn(ctx context.Context) (any, error) {
	if err := s.mayLogin(ctx); err != nil {
		return nil, err
	}
	return s.Passkeys.StartSignIn(ctx, s.Store.Pool())
}

// PasskeySignIn answers passkeys.ErrRefused for a passkey that is unknown, wrong, or of an operator who may not act.
func (s *Service) PasskeySignIn(ctx context.Context, response []byte) (session Session, err error) {
	if err = s.mayLogin(ctx); err != nil {
		return Session{}, err
	}
	proof, err := s.Passkeys.Check(ctx, s.Store.Pool(), response)
	if err != nil {
		return Session{}, err
	}
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := s.Passkeys.UseTx(ctx, tx, proof); err != nil {
			return err
		}
		if session, err = s.BeginTx(ctx, tx, proof.Owner, false); err != nil || session.MFA == MFAEnroll {
			return err
		}
		p, err := s.loadSession(ctx, tx, session.Token, session.CSRF)
		if err != nil {
			return err
		}
		account := session.Account
		if session, err = s.signedInTx(ctx, tx, p, session.Token, "operator.signed_in", map[string]any{"with": "passkey"}); err != nil {
			return err
		}
		session.Account = account
		session.Passkeys, err = s.Passkeys.AfterSignInTx(ctx, tx, p.operatorID, p.email, false)
		return err
	})
	if errors.Is(err, ErrInvalid) {
		err = passkeys.ErrRefused // disabled meanwhile, or the account is
	}
	if err != nil {
		return Session{}, err
	}
	return session, nil
}

// PasskeyList is an operator's passkeys. NeedsPassword: adding one asks for the password beside the code.
type PasskeyList struct {
	passkeys.List
	NeedsPassword bool `json:"needs_password"`
}

func (s *Service) PasskeysOf(ctx context.Context, token string) (PasskeyList, error) {
	account, err := s.Authenticate(ctx, token, "", false)
	if err != nil {
		return PasskeyList{}, err
	}
	stored, err := s.passwordOf(ctx, account.ID)
	if err != nil {
		return PasskeyList{}, err
	}
	list, err := s.Passkeys.List(ctx, s.Store.Pool(), account.ID)
	return PasskeyList{List: list, NeedsPassword: stored != unsetPassword}, err
}

// StartPasskey is what the browser is asked to make a passkey with, for an operator who proves who they are again: the
// password, where there is one, and a code.
func (s *Service) StartPasskey(ctx context.Context, token, csrf, password, code string) (options any, err error) {
	if err = s.mayLogin(ctx); err != nil {
		return nil, err
	}
	stored, proven, err := s.provePassword(ctx, token, csrf, password)
	if err != nil {
		return nil, err
	}
	err = s.confirmed(ctx, token, csrf, code, proven || stored == unsetPassword, "operator.passkey_failed", func(ctx context.Context, tx *db.Tx, p pendingSession) (err error) {
		options, err = s.Passkeys.StartAddTx(ctx, tx, p.operatorID, p.email)
		return err
	})
	return options, err
}

// changePasskeys runs change for a complete session, and tells an operator who is an account what happened, if anything.
func (s *Service) changePasskeys(ctx context.Context, token, csrf string, change func(ctx context.Context, tx *db.Tx, p pendingSession) (notice string, err error)) error {
	return s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		p, err := s.loadSession(ctx, tx, token, csrf)
		if err != nil {
			return err
		}
		if p.pending {
			return ErrMFAState
		}
		notice, err := change(ctx, tx, p)
		if err != nil || notice == "" {
			return err
		}
		// The panel's own bell always has it; the mail goes to an operator who is an account.
		if err = announcements.AdminNoticeTx(ctx, tx, p.operatorID, notice, "Not you? Check your passkeys.", "/settings?tab=me"); err != nil {
			return err
		}
		if s.Notice == nil || p.holder == p.operatorID {
			return nil
		}
		return s.Notice(ctx, tx, p.holder, notice, "You find your passkeys for it in its settings, under My sign-in.")
	})
}

func (s *Service) passkeyEvent(ctx context.Context, tx *db.Tx, p pendingSession, event, name string, changes ...audit.Change) error {
	return s.audit().WriteTx(ctx, tx, audit.Event{ActorUserID: p.operatorID, ActorType: audit.ActorAdmin, EventType: event, ResourceType: "operator_mfa", ResourceID: p.operatorID, TargetName: name, Changes: changes})
}

// AddPasskey stores what the browser made for StartPasskey, or for the offer after a sign-in.
func (s *Service) AddPasskey(ctx context.Context, token, csrf string, response []byte, browser string) error {
	return s.changePasskeys(ctx, token, csrf, func(ctx context.Context, tx *db.Tx, p pendingSession) (string, error) {
		name, err := s.Passkeys.AddTx(ctx, tx, p.operatorID, response, browser)
		if err != nil {
			return "", err
		}
		return "A passkey for the admin panel was added", s.passkeyEvent(ctx, tx, p, "operator.passkey_added", name)
	})
}

func (s *Service) RenamePasskey(ctx context.Context, token, csrf, id, name string) error {
	return s.changePasskeys(ctx, token, csrf, func(ctx context.Context, tx *db.Tx, p pendingSession) (string, error) {
		before, after, err := s.Passkeys.RenameTx(ctx, tx, p.operatorID, id, name)
		if err != nil || before == after {
			return "", err
		}
		return "", s.passkeyEvent(ctx, tx, p, "operator.passkey_renamed", after, audit.Change{Field: "name", Before: before, After: after})
	})
}

func (s *Service) RemovePasskey(ctx context.Context, token, csrf, id string) error {
	return s.changePasskeys(ctx, token, csrf, func(ctx context.Context, tx *db.Tx, p pendingSession) (string, error) {
		name, err := s.Passkeys.RemoveTx(ctx, tx, p.operatorID, id)
		if err != nil {
			return "", err
		}
		return "A passkey for the admin panel was removed", s.passkeyEvent(ctx, tx, p, "operator.passkey_removed", name)
	})
}

// AnswerPasskeyOffer is "Not now": no sign-in offers this operator a passkey again.
func (s *Service) AnswerPasskeyOffer(ctx context.Context, token, csrf string) error {
	return s.changePasskeys(ctx, token, csrf, func(ctx context.Context, tx *db.Tx, p pendingSession) (string, error) {
		return "", s.Passkeys.AnswerOfferTx(ctx, tx, p.operatorID)
	})
}
