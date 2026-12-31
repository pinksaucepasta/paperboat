// Package signin is how people sign in on a server with its own accounts: with a password, with an OIDC provider, or through
// a one-time link, and then with the second factor. It also makes accounts from those, keeps the rules an admin sets, and
// lets a person see and change how they sign in. A server whose edition brings a sign-in provider does not use it.
//
// Who may sign in is asked in one place (auth.Service.MaySignInTx), who may make an account in another
// (auth.CreateAccountTx). A sign-in that still needs something is a row of pending_sign_ins, never a session.
package signin

import (
	"context"
	"crypto/subtle"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/accountdeletion"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/operatoractions"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/passkeys"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// Error is a refusal the caller is told; its text is the code of the answer.
type Error string

func (e Error) Error() string { return string(e) }

const (
	ErrWrongCredentials Error = "wrong_credentials"
	ErrPasswordOff      Error = "password_sign_in_off"
	ErrMailOff          Error = "mail_off"
	ErrWrongCode        Error = "wrong_code"
	ErrExpired          Error = "sign_in_expired"
	ErrFactorOn         Error = "second_factor_on"
	ErrFactorOff        Error = "second_factor_off"
	ErrFactorRequired   Error = "second_factor_required"
	ErrProviderRefused  Error = "provider_refused"
	ErrEmailTaken       Error = "email_belongs_to_account"
	ErrEmailUnconfirmed Error = "provider_email_unconfirmed"
	ErrAccountExists    Error = "account_exists"
	ErrProviderInUse    Error = "provider_in_use"
	ErrLastMethod       Error = "last_sign_in_method"
	ErrNotFound         Error = "not_found"
	ErrName             Error = "name_required"
	ErrInvalid          Error = "invalid_request"
	ErrForbidden        Error = "forbidden"
	ErrSignInAgain      Error = "reauthentication_required"
	ErrPasskeyRefused   Error = "passkey_refused"
	ErrPasskeyUnknown   Error = "passkey_unknown"
	ErrPasskeyLimit     Error = "passkey_limit"
	ErrPasskeyKnown     Error = "passkey_known"
	ErrNotWaiting       Error = "not_waiting"

	ErrLocksYouOut         Error = "would_lock_you_out"
	ErrLastAdminSignIn     Error = "last_admin_sign_in"
	ErrConnectFirst        Error = "connect_provider_first"
	ErrEveryoneJoins       Error = "everyone_joins_team"
	ErrTeamNotFound        Error = "team_not_found"
	ErrProviderUnreachable Error = "provider_unreachable"
	ErrProviderIDTaken     Error = "provider_id_taken"
)

// The steps a sign-in can wait at, and the state it ends in.
const (
	StateSignedIn     = "signed_in"
	StateConfirmEmail = "confirm_email"
	StateWaiting      = "waiting"
	stepFactor        = "second_factor"
	stepFactorSetup   = "second_factor_setup"

	pendingLifetime = 15 * time.Minute
	// answerFloor hides how long the work for an address took, where the answer must not say whether it has an account.
	answerFloor = 500 * time.Millisecond

	methodPassword = "password"
	methodLink     = "link"
	methodPasskey  = "passkey"
)

type Service struct {
	Store     *db.DB
	Auth      *auth.Service
	Devices   *auth.DeviceService
	Operators *operatorauth.Service
	Teams     *teams.Service
	// Key encrypts second-factor and provider secrets.
	Key string
	// Mail is what mails look like and link to; without a mail server (transactionalmail.On) links are copied by hand.
	Mail config.TransactionalMail
	// ConsoleOrigin and AdminOrigin are where links lead and the only addresses a provider sends people back to.
	ConsoleOrigin, AdminOrigin string
	// PublicBaseURL is this API as providers reach it.
	PublicBaseURL string
	// OIDC asks the providers (ProviderClient).
	OIDC *oidclogin.Client
	// Passkeys are the console's; nil where none can belong to its address.
	Passkeys *passkeys.App
	// Accounts deletes who is declined.
	Accounts *accountdeletion.Service
}

// Outcome is how far a sign-in is, and the cookies that hold it.
type Outcome struct {
	State      string
	Waiting    string // StateWaiting: whose account
	JoinedTeam *auth.JoinedTeam
	Session    *auth.Session         // console: the session, or the unfinished sign-in under the same cookie names
	Operator   *operatorauth.Session // admin panel
	Passkeys   *passkeys.AfterSignIn // signed in to the console
}

// identity is a person at a provider.
type identity struct{ provider, subject, email string }

func (i identity) name() string { return "oidc:" + i.provider }

// beginTx continues a sign-in that proved who the person is: to waiting for an admin, to the second factor, to setting one up, or to the session.
func (s *Service) beginTx(ctx context.Context, tx *db.Tx, userID, method string) (Outcome, error) {
	err := s.Auth.MaySignInTx(ctx, tx, userID)
	if errors.Is(err, auth.ErrWaiting) {
		var in bool
		if in, err = letInvitedInTx(ctx, tx, userID); err == nil && !in {
			return Outcome{State: StateWaiting, Waiting: userID}, nil
		}
	}
	if err != nil {
		return Outcome{}, err
	}
	enrolled, err := credentials.People.Enrolled(ctx, tx, userID)
	if err != nil {
		return Outcome{}, err
	}
	if enrolled && method != methodPasskey { // a passkey is both factors
		// Only the right code clears the count of wrong ones.
		return s.pendingTx(ctx, tx, userID, stepFactor, method)
	}
	required, err := factorRequiredTx(ctx, tx, userID)
	if err != nil {
		return Outcome{}, err
	}
	if required && !enrolled {
		if err = credentials.People.Clear(ctx, tx, userID); err != nil {
			return Outcome{}, err
		}
		return s.pendingTx(ctx, tx, userID, stepFactorSetup, method)
	}
	return s.finishTx(ctx, tx, userID, method, method == methodPassword)
}

// factorRequiredTx: the rules ask everybody for a second factor, and always an admin.
func factorRequiredTx(ctx context.Context, tx *db.Tx, userID string) (bool, error) {
	rules, err := signinrules.Read(ctx, tx)
	if err != nil || rules.SecondFactorRequired {
		return err == nil, err
	}
	var staff bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM operator_accounts WHERE user_id=$1 AND status='active')`, userID).Scan(&staff)
	return staff, err
}

func (s *Service) pendingTx(ctx context.Context, tx *db.Tx, userID, step, method string) (Outcome, error) {
	if _, err := tx.Exec(ctx, `DELETE FROM pending_sign_ins WHERE expires_at<now()`); err != nil {
		return Outcome{}, err
	}
	session := &auth.Session{UserID: userID, Token: credentials.Token(), CSRFToken: credentials.Token(), ExpiresAt: time.Now().Add(pendingLifetime)}
	_, err := tx.Exec(ctx, `INSERT INTO pending_sign_ins(token_hash,csrf_hash,user_id,step,method,expires_at) VALUES($1,$2,$3,$4,$5,$6)`,
		credentials.Hash(session.Token), credentials.Hash(session.CSRFToken), userID, step, method, session.ExpiresAt)
	return Outcome{State: step, Session: session}, err
}

// finishTx makes the session. It is a new one with a new cookie, so nobody who knew the unfinished sign-in's cookie has it.
// offers: a passkey may be offered now.
func (s *Service) finishTx(ctx context.Context, tx *db.Tx, userID, method string, offers bool) (Outcome, error) {
	if err := credentials.People.Clear(ctx, tx, userID); err != nil {
		return Outcome{}, err
	}
	session, err := s.Auth.CreateOwnSessionTx(ctx, tx, userID, method)
	if err != nil {
		return Outcome{}, err
	}
	after, err := s.afterPasskeysTx(ctx, tx, userID, offers)
	return Outcome{State: StateSignedIn, Session: &session, Passkeys: after}, err
}

// waiting is an unfinished sign-in.
type waiting struct {
	userID, step, method string
	csrf                 []byte
}

// takeWaitingTx reads the unfinished sign-in the cookie holds, with its row locked, at one of steps.
func takeWaitingTx(ctx context.Context, tx *db.Tx, cookie string, step string) (waiting, error) {
	var w waiting
	err := tx.QueryRow(ctx, `SELECT user_id,step,method,csrf_hash FROM pending_sign_ins WHERE token_hash=$1 AND expires_at>now() AND step=$2 FOR UPDATE`, credentials.Hash(cookie), step).
		Scan(&w.userID, &w.step, &w.method, &w.csrf)
	if errors.Is(err, pgx.ErrNoRows) {
		return waiting{}, ErrExpired
	}
	return w, err
}

func (w waiting) checkCSRF(token string) error {
	if token == "" || subtle.ConstantTimeCompare(credentials.Hash(token), w.csrf) != 1 {
		return auth.ErrCSRF
	}
	return nil
}

func dropWaitingTx(ctx context.Context, tx *db.Tx, cookie string) error {
	_, err := tx.Exec(ctx, `DELETE FROM pending_sign_ins WHERE token_hash=$1`, credentials.Hash(cookie))
	return err
}

// failTx counts a wrong code and records it.
func (s *Service) failTx(ctx context.Context, tx *db.Tx, userID string) error {
	locked, err := credentials.People.Fail(ctx, tx, userID)
	if err != nil {
		return err
	}
	return s.failedTx(ctx, tx, userID, "code", locked)
}

func (s *Service) failedTx(ctx context.Context, tx *db.Tx, userID, what string, locked bool) error {
	return s.eventTx(ctx, tx, userID, "user.sign_in_failed", map[string]any{"wrong": what, "locked": locked})
}

func (s *Service) eventTx(ctx context.Context, tx *db.Tx, userID, event string, metadata map[string]any) error {
	return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: event, ResourceType: "user", ResourceID: userID, Metadata: metadata})
}

// confirmAddressTx is for somebody who opened a link in the mailbox of the account's address. The first time, everything that
// could sign in before goes: whoever made the account need not be who has the mailbox. The authenticator of somebody with a role
// in the admin panel stays: a mailbox alone must not open the panel.
func (s *Service) confirmAddressTx(ctx context.Context, tx *db.Tx, userID string) (*auth.JoinedTeam, error) {
	var confirmed bool
	if err := tx.QueryRow(ctx, `SELECT email_verified FROM users WHERE id=$1`, userID).Scan(&confirmed); err != nil || confirmed {
		return nil, err
	}
	staff, err := operatorauth.StaffTx(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	if !staff {
		if err := credentials.People.RemoveFactor(ctx, tx, userID); err != nil {
			return nil, err
		}
	}
	if err := passkeys.RemoveAccountsTx(ctx, tx, userID); err != nil {
		return nil, err
	}
	for _, query := range []string{
		`DELETE FROM user_identities WHERE user_id=$1`,
		`UPDATE peer_endpoint_certificates SET revoked_at=now(),revocation_reason='account_revoked' WHERE user_id=$1 AND revoked_at IS NULL`,
	} {
		if _, err := tx.Exec(ctx, query, userID); err != nil {
			return nil, err
		}
	}
	if err := operatoractions.RevokeUserAuthority(ctx, tx, userID, "address_confirmed"); err != nil {
		return nil, err
	}
	return auth.ConfirmAddressTx(ctx, tx, userID)
}

// endAgentsTx ends the tokens of the person's AI agents. Whoever gets back into an account with a new password ends them; an
// ordinary change of the password keeps them.
func endAgentsTx(ctx context.Context, tx *db.Tx, userID string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM agent_tokens WHERE user_id=$1`, userID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM agent_consents WHERE user_id=$1`, userID)
	return err
}

func (s *Service) endSignInsTx(ctx context.Context, tx *db.Tx, userID, keep string) error {
	if _, err := s.Devices.EndSignInsTx(ctx, tx, userID, keep); err != nil {
		return err
	}
	return operatorauth.EndSessionsTx(ctx, tx, userID)
}

// OperatorChangedTx ends an admin's sign-ins after they changed their password or second factor in the admin panel, whose own
// sessions operatorauth ends, and tells them.
func (s *Service) OperatorChangedTx(ctx context.Context, tx *db.Tx, userID string) error {
	if _, err := s.Devices.EndSignInsTx(ctx, tx, userID, ""); err != nil {
		return err
	}
	kept, err := keptPasskeysTx(ctx, tx, userID)
	if err != nil {
		return err
	}
	return s.NoticeTx(ctx, tx, userID, "Your password or second factor was changed", kept...)
}

// floor waits until the answer took as long as it takes for any address.
func floor(ctx context.Context, start time.Time) {
	select {
	case <-ctx.Done():
	case <-time.After(time.Until(start.Add(answerFloor))):
	}
}

func canonicalInput(email string) string { return strings.ToLower(strings.TrimSpace(email)) }
