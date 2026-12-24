// Package operatorauth authenticates operators for the operator API: first-time password setup, login,
// and the session token with its CSRF token (stored only as hashes), authentication of each request,
// and logout. Operator accounts are separate from user accounts.
package operatorauth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"github.com/google/uuid"
	"reflect"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"golang.org/x/crypto/argon2"
)

var ErrInvalid = errors.New("invalid operator credentials")

// ErrPassword says the new password is shorter than 12 or longer than 1024 characters.
var ErrPassword = errors.New("operator password does not fit the rules")

// ErrName says an operator needs a name of 1 to 80 characters.
var ErrName = errors.New("operator name is missing or too long")
var ErrLocked = errors.New("operator account temporarily locked")
var ErrBootstrapConsumed = errors.New("operator bootstrap already consumed")

const sessionLifetime = 8 * time.Hour

type Service struct {
	Store          *db.DB
	BootstrapEmail string
	// SecretKey encrypts operators' TOTP secrets (the server's encryption key).
	SecretKey string
	// Now is the clock TOTP codes are checked against; nil means time.Now (tests move it).
	Now func() time.Time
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
func randomToken() (string, error) {
	b := make([]byte, 32)
	_, err := rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b), err
}
func hash(v string) []byte { h := sha256.Sum256([]byte(v)); return h[:] }
func passwordHash(password string) (string, error) {
	if len(password) < 12 || len(password) > 1024 {
		return "", ErrInvalid
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, 2, 19*1024, 1, 32)
	return "argon2id$v=19$m=19456,t=2,p=1$" + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(key), nil
}

// noPassword is checked in place of a password that does not exist, so the answer takes as long. It is an
// all-zero hash; verifyPassword's result for it is never used as a yes.
var noPassword = "argon2id$v=19$m=19456,t=2,p=1$" + strings.Repeat("A", 22) + "$" + strings.Repeat("A", 43)

func verifyPassword(encoded, password string) bool {
	fields := strings.Split(encoded, "$")
	if len(fields) != 5 || fields[0] != "argon2id" || fields[1] != "v=19" || fields[2] != "m=19456,t=2,p=1" {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(fields[3])
	if err != nil || len(salt) != 16 {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(fields[4])
	if err != nil || len(want) != 32 {
		return false
	}
	actual := argon2.IDKey([]byte(password), salt, 2, 19*1024, 1, 32)
	return subtle.ConstantTimeCompare(actual, want) == 1
}
func (s *Service) Discover(ctx context.Context, email string) (string, error) {
	email = canonicalEmail(email)
	if email == "" || len(email) > 254 || !strings.Contains(email, "@") {
		return "", ErrInvalid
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
	key, err := s.key()
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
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
	encoded, err := passwordHash(password)
	if err != nil {
		return Session{}, err
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return Session{}, err
	}
	account := Account{ID: "operator_" + id.String(), Email: email, Name: name, Role: "admin"}
	token, err := randomToken()
	if err != nil {
		return Session{}, err
	}
	csrf, err := randomToken()
	if err != nil {
		return Session{}, err
	}
	now := time.Now().UTC()
	expires := now.Add(pendingLifetime)
	// The transaction is replayed after a serialization failure; everything it writes was generated above.
	if err = db.RetrySerializable(ctx, func() error {
		return s.setupAttempt(ctx, account, encoded, hash(token), hash(csrf), expires)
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
func (s *Service) Login(ctx context.Context, email, password string) (session Session, resultErr error) {
	email = canonicalEmail(email)
	// The password hash is checked with no transaction open: the row lock is held only to record
	// the result, so slow hashing never queues other sign-ins behind it (PLAN F21-14).
	var stored string
	var lockedBefore sql.NullTime
	err := s.Store.SQL().QueryRowContext(ctx, `SELECT password_hash,locked_until FROM paperboat.operator_accounts WHERE email=$1 AND status='active'`, email).Scan(&stored, &lockedBefore)
	unknown := operatorAuthNoRowsOnly(err)
	if err != nil && !unknown {
		return Session{}, err
	}
	// An unknown email, an invited operator without a password and a locked account take as long as a wrong
	// password: the time of the answer must not tell which emails are operators.
	if unknown || stored == unsetPassword {
		verifyPassword(noPassword, password)
		return Session{}, ErrInvalid
	}
	passwordOK := verifyPassword(stored, password)
	if lockedBefore.Valid && time.Now().Before(lockedBefore.Time) {
		return Session{}, ErrLocked
	}
	var account Account
	var encoded string
	var locked sql.NullTime
	var failures int
	tx, err := s.Store.SQL().BeginTx(ctx, nil)
	if err != nil {
		return Session{}, err
	}
	defer captureOperatorAuthRollback(tx, &resultErr)
	err = tx.QueryRowContext(ctx, `SELECT id,email,role,password_hash,failed_attempts,locked_until FROM paperboat.operator_accounts WHERE email=$1 AND status='active' FOR UPDATE`, email).Scan(&account.ID, &account.Email, &account.Role, &encoded, &failures, &locked)
	if operatorAuthNoRowsOnly(err) {
		return Session{}, ErrInvalid
	}
	if err != nil {
		return Session{}, err
	}
	now := time.Now().UTC()
	if locked.Valid && now.Before(locked.Time) {
		return Session{}, ErrLocked
	}
	if encoded != stored {
		return Session{}, ErrInvalid // the password changed meanwhile; this attempt checked the old one
	}
	if !passwordOK {
		failures++
		if failures >= 5 {
			_, err = tx.ExecContext(ctx, `UPDATE paperboat.operator_accounts SET failed_attempts=0,locked_until=$2 WHERE id=$1`, account.ID, now.Add(15*time.Minute))
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE paperboat.operator_accounts SET failed_attempts=$2,locked_until=NULL WHERE id=$1`, account.ID, failures)
		}
		if err != nil {
			return Session{}, err
		}
		if err = tx.Commit(); err != nil {
			return Session{}, err
		}
		return Session{}, ErrInvalid
	}
	token, err := randomToken()
	if err != nil {
		return Session{}, err
	}
	csrf, err := randomToken()
	if err != nil {
		return Session{}, err
	}
	expires := now.Add(pendingLifetime)
	if _, err = tx.ExecContext(ctx, `INSERT INTO paperboat.operator_sessions(token_hash,operator_id,csrf_hash,expires_at,mfa_pending) VALUES($1,$2,$3,$4,true)`, hash(token), account.ID, hash(csrf), expires); err != nil {
		return Session{}, err
	}
	mfa := MFAEnroll
	var enrolled bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.operator_totp WHERE operator_id=$1 AND confirmed_at IS NOT NULL)`, account.ID).Scan(&enrolled); err != nil {
		return Session{}, err
	}
	if enrolled {
		// Wrong codes share this counter, so only the correct code clears it (Verify): a known password
		// must not buy fresh guesses at the code.
		mfa = MFAVerify
	} else if _, err = tx.ExecContext(ctx, `UPDATE paperboat.operator_accounts SET failed_attempts=0,locked_until=NULL WHERE id=$1`, account.ID); err != nil {
		return Session{}, err
	}
	if err = tx.Commit(); err != nil {
		return Session{}, err
	}
	account.AuthenticatedAt = now
	return Session{Token: token, CSRF: csrf, ExpiresAt: expires, Account: account, MFA: mfa}, nil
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
	var pending, enrolled bool
	err := s.Store.SQL().QueryRowContext(ctx, `SELECT a.id,a.email,a.display_name,a.role,s.created_at,s.csrf_hash,s.mfa_pending,EXISTS(SELECT 1 FROM paperboat.operator_totp t WHERE t.operator_id=a.id AND t.confirmed_at IS NOT NULL) FROM paperboat.operator_sessions s JOIN paperboat.operator_accounts a ON a.id=s.operator_id WHERE s.token_hash=$1 AND s.revoked_at IS NULL AND s.expires_at>now() AND a.status='active'`, hash(token)).Scan(&account.ID, &account.Email, &account.Name, &account.Role, &account.AuthenticatedAt, &csrfHash, &pending, &enrolled)
	if operatorAuthNoRowsOnly(err) {
		return Account{}, "", ErrInvalid
	}
	if err != nil {
		return Account{}, "", err
	}
	if checkCSRF && (csrf == "" || subtle.ConstantTimeCompare(hash(csrf), csrfHash) != 1) {
		return Account{}, "", ErrInvalid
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
	_, err := s.Store.SQL().ExecContext(ctx, `UPDATE paperboat.operator_sessions SET revoked_at=now() WHERE token_hash=$1 AND revoked_at IS NULL`, hash(token))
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
