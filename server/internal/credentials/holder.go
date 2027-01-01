package credentials

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
)

const (
	MaxFailures = 5
	Lockout     = 15 * time.Minute
)

var (
	// ErrLocked: too many wrong passwords or codes; nothing is checked for fifteen minutes.
	ErrLocked = errors.New("too many wrong tries")
	// ErrNoFactor: there is no authenticator in the state the call needs.
	ErrNoFactor = errors.New("no authenticator in that state")
	// ErrNoKey: without the server's encryption key an authenticator's secret cannot be stored safely.
	ErrNoKey = errors.New("the second factor needs the server encryption key")
)

// Kind names whose credentials a call works on. The names are constants of this package, never input.
type Kind struct {
	accounts, id          string // password_hash, failed_attempts, locked_until
	totp, recovery, owner string
	endPending            []string // what ends the holder's half-finished sign-ins
}

var (
	// Operators are the hosted service's own staff accounts, apart from people's.
	Operators = Kind{accounts: "operator_accounts", id: "id", totp: "operator_totp", recovery: "operator_recovery_codes", owner: "operator_id",
		endPending: []string{`UPDATE operator_sessions SET revoked_at=now() WHERE operator_id=$1 AND mfa_pending AND revoked_at IS NULL`}}
	// People are the accounts of a server with its own sign-in, its admins too: one account, one login.
	People = Kind{accounts: "user_credentials", id: "user_id", totp: "user_totp", recovery: "user_recovery_codes", owner: "user_id",
		endPending: []string{`DELETE FROM pending_sign_ins WHERE user_id=$1`,
			`UPDATE operator_sessions SET revoked_at=now() WHERE operator_id=(SELECT id FROM operator_accounts WHERE user_id=$1) AND mfa_pending AND revoked_at IS NULL`}}
)

// RefuseLocked answers ErrLocked while wrong tries have the holder locked. Every code is checked behind it, so a session that
// is signed in already cannot go on guessing. It locks the row: guesses made at the same time then count one after the other.
func (k Kind) RefuseLocked(ctx context.Context, tx *db.Tx, holder string) error {
	var until *time.Time
	if err := tx.QueryRow(ctx, `SELECT locked_until FROM `+k.accounts+` WHERE `+k.id+`=$1 FOR UPDATE`, holder).Scan(&until); err != nil {
		return err
	}
	if until != nil && time.Now().Before(*until) {
		return ErrLocked
	}
	return nil
}

// Fail counts a wrong code, or a wrong password of somebody who is signed in (FailGuess: of somebody who is not). The fifth in
// a row locks the holder for fifteen minutes and ends the half-finished sign-ins, so that guessing codes needs the password
// again each time.
func (k Kind) Fail(ctx context.Context, tx *db.Tx, holder string) (locked bool, err error) {
	var failures int
	if err = tx.QueryRow(ctx, `UPDATE `+k.accounts+` SET failed_attempts=failed_attempts+1 WHERE `+k.id+`=$1 RETURNING failed_attempts`, holder).Scan(&failures); err != nil || failures < MaxFailures {
		return false, err
	}
	if _, err = tx.Exec(ctx, `UPDATE `+k.accounts+` SET failed_attempts=0,locked_until=$2 WHERE `+k.id+`=$1`, holder, time.Now().Add(Lockout)); err != nil {
		return true, err
	}
	for _, query := range k.endPending {
		if _, err = tx.Exec(ctx, query, holder); err != nil {
			return true, err
		}
	}
	return true, nil
}

// Clear ends the count of wrong tries, from this network too: the whole sign-in was right.
func (k Kind) Clear(ctx context.Context, tx *db.Tx, holder string) error {
	if _, err := tx.Exec(ctx, `UPDATE `+k.accounts+` SET failed_attempts=0,locked_until=NULL WHERE `+k.id+`=$1`, holder); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM auth_rate_limits WHERE bucket_key=$1`, k.guesses(holder, network(ctx)))
	return err
}

// Enrolled says whether the holder has a confirmed authenticator.
func (k Kind) Enrolled(ctx context.Context, tx *db.Tx, holder string) (on bool, err error) {
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+k.totp+` WHERE `+k.owner+`=$1 AND confirmed_at IS NOT NULL)`, holder).Scan(&on)
	return on, err
}

// NewSecret makes an authenticator secret: the base32 key the app takes and its encrypted form.
func NewSecret(key string) (encoded string, cipher []byte, err error) {
	if key == "" {
		return "", nil, ErrNoKey
	}
	secret := make([]byte, 20)
	_, _ = rand.Read(secret) // never fails
	encoded = base32NoPad.EncodeToString(secret)
	cipher, err = secrets.EncryptBytes([]byte(key), []byte(encoded))
	return encoded, cipher, err
}

// StartTOTP stores a new authenticator that waits for its first code; one that waited before is replaced.
func (k Kind) StartTOTP(ctx context.Context, tx *db.Tx, holder string, cipher []byte) error {
	tag, err := tx.Exec(ctx, `INSERT INTO `+k.totp+` AS t(`+k.owner+`,secret_cipher) VALUES($1,$2)
 ON CONFLICT (`+k.owner+`) DO UPDATE SET secret_cipher=EXCLUDED.secret_cipher,last_used_step=0,created_at=now() WHERE t.confirmed_at IS NULL`, holder, cipher)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNoFactor
	}
	return err
}

// match says which step of the authenticator with this encrypted secret the code proves; 0: none.
func match(key string, cipher []byte, code string, now time.Time, lastUsed int64) (int64, error) {
	if key == "" {
		return 0, ErrNoKey
	}
	plain, err := secrets.DecryptBytes([]byte(key), cipher)
	if err != nil {
		return 0, err
	}
	secret, err := base32NoPad.DecodeString(string(plain))
	if err != nil {
		return 0, err
	}
	return matchTOTP(secret, code, now, lastUsed), nil
}

// SpendTOTP checks an authenticator code and uses it up. confirmed says which authenticator: the working one, or the one that
// waits for its first code, which the right code confirms. A wrong code is false; the caller counts it with Fail.
func (k Kind) SpendTOTP(ctx context.Context, tx *db.Tx, key, holder, code string, now time.Time, confirmed bool) (bool, error) {
	if key == "" {
		return false, ErrNoKey
	}
	var cipher []byte
	var lastUsed int64
	err := tx.QueryRow(ctx, `SELECT secret_cipher,last_used_step FROM `+k.totp+` WHERE `+k.owner+`=$1 AND (confirmed_at IS NOT NULL)=$2 FOR UPDATE`, holder, confirmed).Scan(&cipher, &lastUsed)
	if err == pgx.ErrNoRows {
		return false, ErrNoFactor
	}
	if err != nil {
		return false, err
	}
	if err = k.RefuseLocked(ctx, tx, holder); err != nil {
		return false, err
	}
	step, err := match(key, cipher, NormalizeCode(code), now, lastUsed)
	if err != nil || step == 0 {
		return false, err
	}
	_, err = tx.Exec(ctx, `UPDATE `+k.totp+` SET last_used_step=$2,confirmed_at=coalesce(confirmed_at,now()) WHERE `+k.owner+`=$1`, holder, step)
	return err == nil, err
}

// SpendRecovery uses up one recovery code and says how many are left.
func (k Kind) SpendRecovery(ctx context.Context, tx *db.Tx, holder, code string) (ok bool, left int, err error) {
	if err = k.RefuseLocked(ctx, tx, holder); err != nil {
		return false, 0, err
	}
	tag, err := tx.Exec(ctx, `UPDATE `+k.recovery+` SET used_at=now() WHERE `+k.owner+`=$1 AND code_hash=$2 AND used_at IS NULL`, holder, Hash(NormalizeCode(code)))
	if err != nil || tag.RowsAffected() != 1 {
		return false, 0, err
	}
	left, err = k.RecoveryLeft(ctx, tx, holder)
	return err == nil, left, err
}

// RecoveryLeft counts the unused recovery codes.
func (k Kind) RecoveryLeft(ctx context.Context, tx *db.Tx, holder string) (left int, err error) {
	err = tx.QueryRow(ctx, `SELECT count(*) FROM `+k.recovery+` WHERE `+k.owner+`=$1 AND used_at IS NULL`, holder).Scan(&left)
	return left, err
}

// NewRecoveryCodes replaces the holder's recovery codes; the old ones stop working.
func (k Kind) NewRecoveryCodes(ctx context.Context, tx *db.Tx, holder string) ([]string, error) {
	if _, err := tx.Exec(ctx, `DELETE FROM `+k.recovery+` WHERE `+k.owner+`=$1`, holder); err != nil {
		return nil, err
	}
	codes := make([]string, 0, RecoveryCodeCount)
	for range RecoveryCodeCount {
		code := newRecoveryCode()
		if _, err := tx.Exec(ctx, `INSERT INTO `+k.recovery+`(`+k.owner+`,code_hash) VALUES($1,$2)`, holder, Hash(NormalizeCode(code))); err != nil {
			return nil, err
		}
		codes = append(codes, code)
	}
	return codes, nil
}

// RemoveFactor deletes the authenticator and the recovery codes, and the lock that guarded them.
func (k Kind) RemoveFactor(ctx context.Context, tx *db.Tx, holder string) error {
	for _, table := range []string{k.totp, k.recovery} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE `+k.owner+`=$1`, holder); err != nil {
			return err
		}
	}
	return k.Clear(ctx, tx, holder)
}

// ChangePassword stores the hash next when the present one is still before. The count of wrong tries stays: a hash made
// stronger at a sign-in must not buy fresh guesses at the code.
func (k Kind) ChangePassword(ctx context.Context, tx *db.Tx, holder, before, next string) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE `+k.accounts+` SET password_hash=$2 WHERE `+k.id+`=$1 AND password_hash=$3`, holder, next, before)
	return err == nil && tag.RowsAffected() == 1, err
}

// SetPassword stores the hash next, whatever was there. Guesses at the one before count no more; wrong codes do.
func (k Kind) SetPassword(ctx context.Context, tx *db.Tx, holder, next string) error {
	if _, err := tx.Exec(ctx, `UPDATE `+k.accounts+` SET password_hash=$2 WHERE `+k.id+`=$1`, holder, next); err != nil {
		return err
	}
	return k.forgetGuesses(ctx, tx, holder)
}

// StartNext stores the authenticator that is to replace the working one, which keeps working until ConfirmNext.
func (k Kind) StartNext(ctx context.Context, tx *db.Tx, holder string, cipher []byte, until time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE `+k.totp+` SET next_secret_cipher=$2,next_expires_at=$3 WHERE `+k.owner+`=$1`, holder, cipher, until)
	return err
}

// DropNext forgets an authenticator that StartNext stored.
func (k Kind) DropNext(ctx context.Context, tx *db.Tx, holder string) error {
	_, err := tx.Exec(ctx, `UPDATE `+k.totp+` SET next_secret_cipher=NULL,next_expires_at=NULL WHERE `+k.owner+`=$1`, holder)
	return err
}

// ConfirmNext swaps in the next authenticator when the code is one of its codes. False: a wrong code, for Fail.
func (k Kind) ConfirmNext(ctx context.Context, tx *db.Tx, key, holder, code string, now time.Time) (bool, error) {
	var cipher []byte
	err := tx.QueryRow(ctx, `SELECT next_secret_cipher FROM `+k.totp+` WHERE `+k.owner+`=$1 AND next_secret_cipher IS NOT NULL AND next_expires_at>now() FOR UPDATE`, holder).Scan(&cipher)
	if err == pgx.ErrNoRows {
		return false, ErrNoFactor
	}
	if err != nil {
		return false, err
	}
	if err = k.RefuseLocked(ctx, tx, holder); err != nil {
		return false, err
	}
	step, err := match(key, cipher, NormalizeCode(code), now, 0)
	if err != nil || step == 0 {
		return false, err
	}
	_, err = tx.Exec(ctx, `UPDATE `+k.totp+` SET secret_cipher=next_secret_cipher,confirmed_at=now(),last_used_step=$2,next_secret_cipher=NULL,next_expires_at=NULL WHERE `+k.owner+`=$1`, holder, step)
	return err == nil, err
}
