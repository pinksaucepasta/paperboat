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
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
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

	ErrLocksYouOut         Error = "would_lock_you_out"
	ErrLastAdminSignIn     Error = "last_admin_sign_in"
	ErrEveryoneJoins       Error = "everyone_joins_team"
	ErrTeamNotFound        Error = "team_not_found"
	ErrProviderUnreachable Error = "provider_unreachable"
)

// The steps a sign-in can wait at, and the state it ends in.
const (
	StateSignedIn     = "signed_in"
	StateConfirmEmail = "confirm_email"
	stepPassword      = "password"
	stepFactor        = "second_factor"
	stepFactorSetup   = "second_factor_setup"

	pendingLifetime = 15 * time.Minute
	// answerFloor hides how long the work for an address took, where the answer must not say whether it has an account.
	answerFloor = 500 * time.Millisecond

	methodPassword = "password"
	methodLink     = "link"
)

type Service struct {
	Store     *db.DB
	Auth      *auth.Service
	Devices   *auth.DeviceService
	Operators *operatorauth.Service
	Teams     *teams.Service
	// Key encrypts second-factor and provider secrets.
	Key string
	// Mail is the deployment's mail policy; without a mail server links are copied by hand.
	Mail config.TransactionalMail
	// ConsoleOrigin and AdminOrigin are where links lead and the only addresses a provider sends people back to.
	ConsoleOrigin, AdminOrigin string
	// HTTP reaches the providers (ProviderClient).
	HTTP *http.Client

	mu    sync.Mutex
	known map[string]knownIssuer
}

// Outcome is how far a sign-in is, and the cookies that hold it.
type Outcome struct {
	State      string
	JoinedTeam *auth.JoinedTeam
	Session    *auth.Session         // console: the session, or the unfinished sign-in under the same cookie names
	Operator   *operatorauth.Session // admin panel
}

// identity is a person at a provider.
type identity struct{ provider, subject, email string }

func (i identity) name() string { return "oidc:" + i.provider }

// beginTx continues a sign-in that proved who the person is: to the second factor, to setting one up, or to the session.
// connect is a provider that becomes theirs once the sign-in is complete.
func (s *Service) beginTx(ctx context.Context, tx *db.Tx, userID, method string, connect *identity) (Outcome, error) {
	if err := s.Auth.MaySignInTx(ctx, tx, userID); err != nil {
		return Outcome{}, err
	}
	enrolled, err := credentials.People.Enrolled(ctx, tx, userID)
	if err != nil {
		return Outcome{}, err
	}
	if enrolled {
		// Wrong codes share the count of wrong passwords, so only the right code clears it.
		return s.pendingTx(ctx, tx, userID, stepFactor, method, connect)
	}
	required, err := factorRequiredTx(ctx, tx, userID)
	if err != nil {
		return Outcome{}, err
	}
	if required {
		if err = credentials.People.Clear(ctx, tx, userID); err != nil {
			return Outcome{}, err
		}
		return s.pendingTx(ctx, tx, userID, stepFactorSetup, method, connect)
	}
	return s.finishTx(ctx, tx, userID, method, connect)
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

func (s *Service) pendingTx(ctx context.Context, tx *db.Tx, userID, step, method string, connect *identity) (Outcome, error) {
	if _, err := tx.Exec(ctx, `DELETE FROM pending_sign_ins WHERE expires_at<now()`); err != nil {
		return Outcome{}, err
	}
	session := &auth.Session{UserID: userID, Token: credentials.Token(), CSRFToken: credentials.Token(), ExpiresAt: time.Now().Add(pendingLifetime)}
	var provider, subject, email *string
	if connect != nil {
		provider, subject, email = &connect.provider, &connect.subject, &connect.email
	}
	_, err := tx.Exec(ctx, `INSERT INTO pending_sign_ins(token_hash,csrf_hash,user_id,step,method,provider_id,provider_subject,provider_email,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		credentials.Hash(session.Token), credentials.Hash(session.CSRFToken), userID, step, method, provider, subject, email, session.ExpiresAt)
	return Outcome{State: step, Session: session}, err
}

// finishTx makes the session. It is a new one with a new cookie, so nobody who knew the unfinished sign-in's cookie has it.
func (s *Service) finishTx(ctx context.Context, tx *db.Tx, userID, method string, connect *identity) (Outcome, error) {
	if err := credentials.People.Clear(ctx, tx, userID); err != nil {
		return Outcome{}, err
	}
	if connect != nil {
		if err := s.connectTx(ctx, tx, userID, *connect); err != nil {
			return Outcome{}, err
		}
	}
	session, err := s.Auth.CreateOwnSessionTx(ctx, tx, userID, method)
	return Outcome{State: StateSignedIn, Session: &session}, err
}

// waiting is an unfinished sign-in.
type waiting struct {
	userID, step, method string
	csrf                 []byte
	connect              *identity
}

// takeWaitingTx reads the unfinished sign-in the cookie holds, with its row locked, at one of steps.
func takeWaitingTx(ctx context.Context, tx *db.Tx, cookie string, step string) (waiting, error) {
	var w waiting
	var provider, subject, email *string
	err := tx.QueryRow(ctx, `SELECT user_id,step,method,csrf_hash,provider_id,provider_subject,provider_email FROM pending_sign_ins WHERE token_hash=$1 AND expires_at>now() AND step=$2 FOR UPDATE`, credentials.Hash(cookie), step).
		Scan(&w.userID, &w.step, &w.method, &w.csrf, &provider, &subject, &email)
	if errors.Is(err, pgx.ErrNoRows) {
		return waiting{}, ErrExpired
	}
	if err != nil {
		return waiting{}, err
	}
	if provider != nil && subject != nil {
		w.connect = &identity{provider: *provider, subject: *subject}
		if email != nil {
			w.connect.email = *email
		}
	}
	return w, nil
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

// failTx counts a wrong password or code and records it.
func (s *Service) failTx(ctx context.Context, tx *db.Tx, userID, what string) (locked bool, err error) {
	if locked, err = credentials.People.Fail(ctx, tx, userID); err != nil {
		return locked, err
	}
	return locked, s.eventTx(ctx, tx, userID, "user.sign_in_failed", map[string]any{"wrong": what, "locked": locked})
}

func (s *Service) eventTx(ctx context.Context, tx *db.Tx, userID, event string, metadata map[string]any) error {
	return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: event, ResourceType: "user", ResourceID: userID, Metadata: metadata})
}

// confirmAddressTx is for somebody who opened a link in the mailbox of the account's address. The first time, everything that
// could sign in before goes: whoever made the account need not be who has the mailbox.
func (s *Service) confirmAddressTx(ctx context.Context, tx *db.Tx, userID string) (*auth.JoinedTeam, error) {
	var confirmed bool
	if err := tx.QueryRow(ctx, `SELECT email_verified FROM users WHERE id=$1`, userID).Scan(&confirmed); err != nil || confirmed {
		return nil, err
	}
	if err := credentials.People.RemoveFactor(ctx, tx, userID); err != nil {
		return nil, err
	}
	for _, query := range []string{
		`DELETE FROM user_identities WHERE user_id=$1`,
		`UPDATE api_tokens SET revoked_at=now(),revoked_by='address_confirmed' WHERE account_id=$1 AND revoked_at IS NULL`,
		`UPDATE recipes SET revoked_at=now(),revoked_by='address_confirmed' WHERE account_id=$1 AND revoked_at IS NULL`,
		`UPDATE cli_client_sessions SET state='revoked',revoked_at=now(),revocation_reason='address_confirmed',version=version+1 WHERE user_id=$1 AND state='active' AND (api_token_id IS NOT NULL OR recipe_id IS NOT NULL)`,
	} {
		if _, err := tx.Exec(ctx, query, userID); err != nil {
			return nil, err
		}
	}
	if err := endAgentsTx(ctx, tx, userID); err != nil {
		return nil, err
	}
	if err := s.endSignInsTx(ctx, tx, userID, ""); err != nil {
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
	if err := s.Devices.EndSignInsTx(ctx, tx, userID, keep); err != nil {
		return err
	}
	return operatorauth.EndSessionsTx(ctx, tx, userID)
}

// OperatorChangedTx ends an admin's sign-ins after they changed their password or second factor in the admin panel, whose own
// sessions operatorauth ends, and tells them.
func (s *Service) OperatorChangedTx(ctx context.Context, tx *db.Tx, userID string) error {
	if err := s.Devices.EndSignInsTx(ctx, tx, userID, ""); err != nil {
		return err
	}
	return s.NoticeTx(ctx, tx, userID, "Your password or second factor was changed")
}

// floor waits until the answer took as long as it takes for any address.
func floor(ctx context.Context, start time.Time) {
	select {
	case <-ctx.Done():
	case <-time.After(time.Until(start.Add(answerFloor))):
	}
}

func canonicalInput(email string) string { return strings.ToLower(strings.TrimSpace(email)) }
