// Package operatorauth authenticates operators for the operator API: first-time password setup, login,
// and the session token with its CSRF token (stored only as hashes), authentication of each request,
// and logout. On the hosted service operator accounts are separate from user accounts; on a server with its own accounts
// (OwnAccounts) an operator is an account with a role, and signs in with that account's password and second factor.
package operatorauth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
)

var ErrInvalid = errors.New("invalid operator credentials")

// ErrPassword says the new password is shorter than 12 or longer than 1024 characters, ErrPasswordCommon that everybody
// tries it first.
var (
	ErrPassword       = credentials.ErrPasswordLength
	ErrPasswordCommon = credentials.ErrPasswordCommon
)

// ErrAddress: the admin panel does not answer to this address (signinrules AdminRanges).
var ErrAddress = errors.New("operator address is not allowed")

// ErrPasswordOff: people sign in only through a provider here.
var ErrPasswordOff = errors.New("signing in with a password is off")

// ErrName says an operator needs a name of 1 to 80 characters.
var ErrName = errors.New("operator name is missing or too long")
var ErrLocked = credentials.ErrLocked
var ErrBootstrapConsumed = errors.New("operator bootstrap already consumed")

const sessionLifetime = 8 * time.Hour

const (
	// activeOperator is an operator who may act: not disabled, and neither is the account they are.
	activeOperator = `a.status='active' AND (a.user_id IS NULL OR EXISTS(SELECT 1 FROM paperboat.users u WHERE u.id=a.user_id AND u.status='active'))`
	// storedPassword is the hash an operator (a) with the credentials of their account (c) signs in with.
	storedPassword = `CASE WHEN a.user_id IS NULL THEN a.password_hash ELSE coalesce(c.password_hash,'!') END`
)

type Service struct {
	Store          *db.DB
	BootstrapEmail string
	// SecretKey encrypts operators' TOTP secrets (the server's encryption key).
	SecretKey string
	// Now is the clock TOTP codes are checked against; nil means time.Now (tests move it).
	Now func() time.Time
	// OwnAccounts: operators are accounts of this server. The first one comes from a link (package signin), not from Setup.
	OwnAccounts bool
	// Changed runs when an operator who is an account changes how they sign in: it ends the account's other sign-ins and
	// tells the person. Set with OwnAccounts.
	Changed func(ctx context.Context, tx *db.Tx, userID string) error
}

func (s *Service) clock() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

type Account struct {
	ID, Email, Name, Role string
	AuthenticatedAt       time.Time
}

// Session is a signed-in operator. After the password step it is pending: MFA says what it still needs
// (MFAEnroll or MFAVerify) and it expires in fifteen minutes; the API refuses it everywhere but the MFA routes.
type Session struct {
	Token, CSRF string
	ExpiresAt   time.Time
	Account     Account
	MFA         MFAState
}

type operatorAuthCleanupFailure struct {
	operation error
	cleanup   error
}

func (*operatorAuthCleanupFailure) Error() string {
	return "operator authentication transaction cleanup failed"
}

func (failure *operatorAuthCleanupFailure) Unwrap() []error {
	causes := make([]error, 0, 2)
	if failure.operation != nil {
		causes = append(causes, failure.operation)
	}
	if failure.cleanup != nil {
		causes = append(causes, failure.cleanup)
	}
	return causes
}

func withOperatorAuthRollbackFailure(operation, rollback error) error {
	if rollback == nil || rollback == sql.ErrTxDone {
		return operation
	}
	return &operatorAuthCleanupFailure{operation: operation, cleanup: rollback}
}

func captureOperatorAuthRollback(tx *sql.Tx, result *error) {
	if err := tx.Rollback(); err != nil {
		*result = withOperatorAuthRollbackFailure(*result, err)
	}
}

func canonicalEmail(v string) string { return strings.ToLower(strings.TrimSpace(v)) }

type queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// checkAddress applies the address rule for admins. It is about operators who are accounts; the hosted service has none.
func checkAddress(ctx context.Context, q queryer, userID *string, anyAddress bool) error {
	if userID == nil || anyAddress {
		return nil
	}
	rules, err := signinrules.Read(ctx, q)
	if err != nil {
		return err
	}
	if !rules.AdminFrom(audit.ClientFrom(ctx).IP) {
		return ErrAddress
	}
	return nil
}

func (s *Service) Discover(ctx context.Context, email string) (string, error) {
	email = canonicalEmail(email)
	if email == "" || len(email) > 254 || !strings.Contains(email, "@") {
		return "", ErrInvalid
	}
	if s.OwnAccounts {
		return "password", nil
	}
	var role string
	err := s.Store.SQL().QueryRowContext(ctx, `SELECT role FROM paperboat.operator_accounts WHERE email=$1 AND status='active'`, email).Scan(&role)
	if err == nil {
		return "password", nil
	}
	if !operatorAuthNoRowsOnly(err) {
		return "", err
	}
	var consumed bool
	if err = s.Store.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.operator_bootstrap)`).Scan(&consumed); err != nil {
		return "", err
	}
	if !consumed && email == canonicalEmail(s.BootstrapEmail) {
		return "setup_password", nil
	}
	return "", ErrInvalid
}

// SetupToken is what the first operator enters besides their email: it follows from the server's encryption key, so
// only someone who can read this server has it (`paperboat-server admin operator-setup-token` prints it). The first
// setup consumes it for good.
func (s *Service) SetupToken() (string, error) {
	if s.SecretKey == "" {
		return "", ErrMFAUnavailable
	}
	mac := hmac.New(sha256.New, []byte(s.SecretKey))
	mac.Write([]byte("operator-setup:" + canonicalEmail(s.BootstrapEmail)))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// Setup sets a new operator's password: the first operator's with the server's setup token, anyone else's with the
// token of their invitation. name is what colleagues see; ErrName says it is missing or too long.
func (s *Service) Setup(ctx context.Context, email, token, password, name string) (Session, error) {
	email = canonicalEmail(email)
	if name = strings.TrimSpace(name); !validName(name) {
		return Session{}, ErrName
	}
	if s.OwnAccounts {
		return Session{}, ErrInvalid // an admin's account comes from a link
	}
	want, err := s.SetupToken()
	if err != nil {
		return Session{}, err
	}
	if email == "" || email != canonicalEmail(s.BootstrapEmail) || !hmac.Equal([]byte(want), []byte(token)) {
		return s.setupInvited(ctx, email, token, password, name)
	}
	return s.setupFirst(ctx, email, password, name)
}

func (s *Service) setupFirst(ctx context.Context, email, password, name string) (Session, error) {
	encoded, err := credentials.HashPassword(password)
	if err != nil {
		return Session{}, err
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return Session{}, err
	}
	account := Account{ID: "operator_" + id.String(), Email: email, Name: name, Role: "admin"}
	token, csrf := credentials.Token(), credentials.Token()
	now := time.Now().UTC()
	expires := now.Add(pendingLifetime)
	// The transaction is replayed after a serialization failure; everything it writes was generated above.
	if err = db.RetrySerializable(ctx, func() error {
		return s.setupAttempt(ctx, account, encoded, credentials.Hash(token), credentials.Hash(csrf), expires)
	}); err != nil {
		return Session{}, err
	}
	account.AuthenticatedAt = now
	return Session{Token: token, CSRF: csrf, ExpiresAt: expires, Account: account, MFA: MFAEnroll}, nil
}

func (s *Service) setupAttempt(ctx context.Context, account Account, encoded string, tokenHash, csrfHash []byte, expires time.Time) (resultErr error) {
	tx, err := db.BeginSerializable(ctx, s.Store.SQL())
	if err != nil {
		return err
	}
	defer captureOperatorAuthRollback(tx, &resultErr)
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(543882134)`); err != nil {
		return err
	}
	var consumed bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.operator_bootstrap)`).Scan(&consumed); err != nil {
		return err
	}
	if consumed {
		return ErrBootstrapConsumed
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO paperboat.operator_accounts(id,email,password_hash,display_name) VALUES($1,$2,$3,$4)`, account.ID, account.Email, encoded, account.Name); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO paperboat.operator_bootstrap(singleton,consumed_at,operator_id) VALUES(true,now(),$1)`, account.ID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO paperboat.operator_sessions(token_hash,operator_id,csrf_hash,expires_at,mfa_pending) VALUES($1,$2,$3,$4,true)`, tokenHash, account.ID, csrfHash, expires); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Service) Login(ctx context.Context, email, password string) (Session, error) {
	email = canonicalEmail(email)
	if s.OwnAccounts {
		rules, err := signinrules.Read(ctx, s.Store.Pool())
		if err != nil {
			return Session{}, err
		}
		if !rules.AdminFrom(audit.ClientFrom(ctx).IP) {
			return Session{}, ErrAddress
		}
		if !rules.Password {
			return Session{}, ErrPasswordOff
		}
	}
	// The password hash is checked with no transaction open: the row lock is held only to record
	// the result, so slow hashing never queues other sign-ins behind it (PLAN F21-14).
	read := `SELECT a.id,a.email,a.display_name,a.role,a.user_id,` + storedPassword + ` FROM paperboat.operator_accounts a LEFT JOIN paperboat.user_credentials c ON c.user_id=a.user_id WHERE a.email=$1 AND ` + activeOperator
	var stored string
	var account Account
	var userID *string
	err := s.Store.SQL().QueryRowContext(ctx, read, email).Scan(&account.ID, &account.Email, &account.Name, &account.Role, &userID, &stored)
	unknown := operatorAuthNoRowsOnly(err)
	if err != nil && !unknown {
		return Session{}, err
	}
	// An unknown email, an invited operator without a password and a locked account take as long as a wrong
	// password: the time of the answer must not tell which emails are operators.
	if unknown || stored == unsetPassword {
		credentials.VerifyPassword(credentials.NoPassword, password)
		return Session{}, ErrInvalid
	}
	passwordOK, outdated := credentials.VerifyPassword(stored, password)
	stronger := ""
	if passwordOK && outdated {
		if stronger, err = credentials.Rehash(password); err != nil {
			return Session{}, err
		}
	}
	var session Session
	var refused error
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		session, refused = Session{}, nil
		kind, holder := holderOf(account.ID, userID)
		if err := kind.RefuseLocked(ctx, tx, holder); err != nil {
			return err
		}
		var again Account
		var encoded string
		var user *string
		err := tx.QueryRow(ctx, read, email).Scan(&again.ID, &again.Email, &again.Name, &again.Role, &user, &encoded)
		if operatorAuthNoRowsOnly(err) || err == nil && (encoded != stored || again.ID != account.ID) {
			refused = ErrInvalid // disabled, or the password changed meanwhile: this attempt checked the old one
			return nil
		}
		if err != nil {
			return err
		}
		if !passwordOK {
			refused = ErrInvalid
			_, err = kind.Fail(ctx, tx, holder)
			return err
		}
		if stronger != "" {
			if _, err = kind.ChangePassword(ctx, tx, holder, stored, stronger); err != nil {
				return err
			}
		}
		session, err = s.BeginTx(ctx, tx, again.ID, false)
		return err
	})
	if err == nil {
		err = refused
	}
	if err != nil {
		return Session{}, err
	}
	return session, nil
}

// BeginTx opens a session that still needs the second factor, for an operator who just proved who they are. anyAddress is
// for a sign-in opened on the server's own machine: the address rule does not apply to it.
func (s *Service) BeginTx(ctx context.Context, tx *db.Tx, operatorID string, anyAddress bool) (Session, error) {
	session := Session{Token: credentials.Token(), CSRF: credentials.Token(), ExpiresAt: time.Now().UTC().Add(pendingLifetime), MFA: MFAEnroll}
	var userID *string
	err := tx.QueryRow(ctx, `SELECT a.id,a.email,a.display_name,a.role,a.user_id FROM operator_accounts a WHERE a.id=$1 AND `+activeOperator, operatorID).Scan(&session.Account.ID, &session.Account.Email, &session.Account.Name, &session.Account.Role, &userID)
	if operatorAuthNoRowsOnly(err) {
		return Session{}, ErrInvalid
	}
	if err != nil {
		return Session{}, err
	}
	session.Account.AuthenticatedAt = time.Now().UTC()
	if _, err = tx.Exec(ctx, `INSERT INTO operator_sessions(token_hash,operator_id,csrf_hash,expires_at,mfa_pending,any_address) VALUES($1,$2,$3,$4,true,$5)`, credentials.Hash(session.Token), operatorID, credentials.Hash(session.CSRF), session.ExpiresAt, anyAddress); err != nil {
		return Session{}, err
	}
	kind, holder := holderOf(operatorID, userID)
	enrolled, err := kind.Enrolled(ctx, tx, holder)
	if err != nil {
		return Session{}, err
	}
	if enrolled {
		// Wrong codes share the count of wrong passwords, so only the right code clears it (Verify): a known password
		// must not buy fresh guesses at the code.
		session.MFA = MFAVerify
		return session, nil
	}
	return session, kind.Clear(ctx, tx, holder)
}

// Authenticate accepts only a complete session: password and second factor both proven.
func (s *Service) Authenticate(ctx context.Context, token, csrf string, checkCSRF bool) (Account, error) {
	account, state, err := s.AuthenticatePending(ctx, token, csrf, checkCSRF)
	if err == nil && state != MFAVerified {
		return Account{}, ErrInvalid
	}
	return account, err
}

// AuthenticatePending accepts a session at any stage and says which: the MFA routes and "who am I" use it.
func (s *Service) AuthenticatePending(ctx context.Context, token, csrf string, checkCSRF bool) (Account, MFAState, error) {
	if token == "" {
		return Account{}, "", ErrInvalid
	}
	var account Account
	var csrfHash []byte
	var pending, enrolled, anyAddress bool
	var userID *string
	err := s.Store.Pool().QueryRow(ctx, `SELECT a.id,a.email,a.display_name,a.role,a.user_id,s.created_at,s.csrf_hash,s.mfa_pending,s.any_address,
 CASE WHEN a.user_id IS NULL THEN EXISTS(SELECT 1 FROM paperboat.operator_totp t WHERE t.operator_id=a.id AND t.confirmed_at IS NOT NULL)
 ELSE EXISTS(SELECT 1 FROM paperboat.user_totp t WHERE t.user_id=a.user_id AND t.confirmed_at IS NOT NULL) END
 FROM paperboat.operator_sessions s JOIN paperboat.operator_accounts a ON a.id=s.operator_id WHERE s.token_hash=$1 AND s.revoked_at IS NULL AND s.expires_at>now() AND `+activeOperator, credentials.Hash(token)).
		Scan(&account.ID, &account.Email, &account.Name, &account.Role, &userID, &account.AuthenticatedAt, &csrfHash, &pending, &anyAddress, &enrolled)
	if operatorAuthNoRowsOnly(err) {
		return Account{}, "", ErrInvalid
	}
	if err != nil {
		return Account{}, "", err
	}
	if checkCSRF && (csrf == "" || subtle.ConstantTimeCompare(credentials.Hash(csrf), csrfHash) != 1) {
		return Account{}, "", ErrInvalid
	}
	if err = checkAddress(ctx, s.Store.Pool(), userID, anyAddress); err != nil {
		return Account{}, "", err
	}
	switch {
	case !pending:
		return account, MFAVerified, nil
	case enrolled:
		return account, MFAVerify, nil
	}
	return account, MFAEnroll, nil
}
func (s *Service) Logout(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	_, err := s.Store.SQL().ExecContext(ctx, `UPDATE paperboat.operator_sessions SET revoked_at=now() WHERE token_hash=$1 AND revoked_at IS NULL`, credentials.Hash(token))
	return err
}

// operatorAuthNoRowsOnly keeps invalid credentials distinct from a database
// outage. A mixed or incomplete error tree cannot prove that the row was
// simply absent.
func operatorAuthNoRowsOnly(err error) bool {
	seen := make(map[error]struct{}, 8)
	visited := 0
	var walk func(error) bool
	walk = func(current error) bool {
		if current == nil {
			return false
		}
		value := reflect.ValueOf(current)
		switch value.Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
			if value.IsNil() {
				return false
			}
		}
		if value.Comparable() {
			if _, exists := seen[current]; exists {
				return false
			}
			seen[current] = struct{}{}
		}
		visited++
		if visited > 8 {
			return false
		}
		if value.Type() == reflect.TypeOf(sql.ErrNoRows) && value.Interface() == sql.ErrNoRows {
			return true
		}
		if joined, ok := current.(interface{ Unwrap() []error }); ok {
			children := joined.Unwrap()
			if len(children) == 0 {
				return false
			}
			for _, child := range children {
				if !walk(child) {
					return false
				}
			}
			return true
		}
		if wrapped, ok := current.(interface{ Unwrap() error }); ok {
			return walk(wrapped.Unwrap())
		}
		return false
	}
	return walk(err)
}
