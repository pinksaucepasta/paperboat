// Package passkeys keeps the passkeys that sign people in to the console of a server with its own accounts, and operators
// in to the admin panel. Each of the two apps is an App: its passkeys belong to its own address and open nothing else.
//
// A passkey stands for the password and the second factor together, so the browser must have checked the person (fingerprint,
// face or PIN) each time. The checks are github.com/go-webauthn/webauthn's; this package keeps what they need. Prior art:
// teleport lib/auth/webauthn (login.go: a counter that did not go up is logged, not refused).
package passkeys

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/protocol/webauthncose"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

const (
	// Maximum is how many passkeys one person has in one app.
	Maximum = 10
	// MaxResponse bounds what a browser answers with.
	MaxResponse = 32 << 10

	signInLifetime = 5 * time.Minute
	maxModulus     = 8192 / 8         // bytes of an RSA key
	addLifetime    = 15 * time.Minute // as long as an unfinished sign-in: the offer after it uses one
)

var (
	// ErrRefused is the one answer to a passkey that does not sign in, whatever is wrong with it.
	ErrRefused = errors.New("the passkey was not accepted")
	// ErrUnknown is an ErrRefused for a passkey that is not here (any more): the page tells the password manager to forget it.
	ErrUnknown = fmt.Errorf("%w: unknown passkey", ErrRefused)
	// ErrLast: without this passkey its owner could not sign in any more.
	ErrLast = errors.New("the last way to sign in")
	// ErrExpired: the browser's answer to adding came too late, twice, or for somebody else.
	ErrExpired  = errors.New("the passkey was made too late")
	ErrLimit    = errors.New("the account has all the passkeys it can have")
	ErrKnown    = errors.New("the passkey is there already")
	ErrNotFound = errors.New("no such passkey")
	ErrName     = errors.New("a passkey needs a name of 1 to 64 characters")
	// ErrOff: no passkey can belong to this app's address.
	ErrOff = errors.New("passkeys are off here")
)

// App is one of the two places passkeys sign in to. A nil App has none.
type App struct {
	web                *webauthn.WebAuthn
	name, owner, offer string // app name in passkey_challenges; owner column; the table and key of passkey_offer_answered
}

// Console is the console at origin, whose passkeys belong to people's accounts.
func Console(origin string) (*App, error) {
	return newApp(origin, "Paperboat", App{name: "console", owner: "user_id", offer: "user_credentials WHERE user_id=$1"})
}

// Admin is the admin panel at origin, whose passkeys belong to operators.
func Admin(origin string) (*App, error) {
	return newApp(origin, "Paperboat Admin", App{name: "admin", owner: "operator_id", offer: "operator_accounts WHERE id=$1"})
}

// newApp answers nil for an address no passkey can belong to: none, or an IP address.
func newApp(origin, title string, app App) (*App, error) {
	at, err := url.Parse(origin)
	if err != nil {
		return nil, err
	}
	if at.Hostname() == "" || net.ParseIP(at.Hostname()) != nil {
		return nil, nil
	}
	timeout := func(d time.Duration) webauthn.TimeoutConfig {
		return webauthn.TimeoutConfig{Enforce: true, Timeout: d, TimeoutUVD: d}
	}
	residentKey := true
	app.web, err = webauthn.New(&webauthn.Config{
		RPID: at.Hostname(), RPDisplayName: title, RPOrigins: []string{at.Scheme + "://" + at.Host},
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{RequireResidentKey: &residentKey,
			ResidentKey: protocol.ResidentKeyRequirementRequired, UserVerification: protocol.VerificationRequired},
		Timeouts: webauthn.TimeoutsConfig{Login: timeout(signInLifetime), Registration: timeout(addLifetime)},
	})
	if err != nil {
		return nil, err
	}
	return &app, nil
}

// Passkey is one as its owner sees it.
type Passkey struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

// List is an owner's passkeys. UserHandle is what the browser knows the owner by: with it the page tells the password
// manager which passkeys still work.
type List struct {
	UserHandle string    `json:"user_handle"`
	Passkeys   []Passkey `json:"passkeys"`
	Maximum    int       `json:"maximum"`
}

// AfterSignIn goes with a finished sign-in: which passkeys work, and at most once in an account's life the offer to add one,
// which is what the browser is to be asked. The sign-in was the proof that adding needs.
type AfterSignIn struct {
	UserHandle string   `json:"user_handle"`
	Accepted   []string `json:"accepted"`
	Offer      any      `json:"offer,omitempty"`
}

type queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// user is an owner for the library.
type user struct {
	id, name    string
	credentials []webauthn.Credential
}

func (u user) WebAuthnID() []byte                         { return []byte(u.id) }
func (u user) WebAuthnName() string                       { return u.name }
func (u user) WebAuthnDisplayName() string                { return u.name }
func (u user) WebAuthnCredentials() []webauthn.Credential { return u.credentials }

func encode(raw []byte) string { return base64.RawURLEncoding.EncodeToString(raw) }

// keep stores what the browser is asked for; owner is empty for signing in.
func (a *App) keep(ctx context.Context, q queryer, owner string, session *webauthn.SessionData) error {
	raw, err := json.Marshal(session)
	if err != nil {
		return err
	}
	if _, err = q.Exec(ctx, `DELETE FROM paperboat.passkey_challenges WHERE expires_at<now()`); err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO paperboat.passkey_challenges(challenge,app,owner_id,session,expires_at) VALUES($1,$2,$3,$4,$5)`,
		session.Challenge, a.name, owner, raw, session.Expires)
	return err
}

// take uses up a challenge that was made here, for owner, and is still good.
func (a *App) take(ctx context.Context, q queryer, owner, challenge string) (session webauthn.SessionData, found bool, err error) {
	var raw []byte
	err = q.QueryRow(ctx, `DELETE FROM paperboat.passkey_challenges WHERE challenge=$1 AND app=$2 AND owner_id=$3 AND expires_at>now() RETURNING session`,
		challenge, a.name, owner).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return session, false, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &session)
	}
	return session, err == nil, err
}

// StartSignIn is what the browser is asked to sign in with: any passkey it has for this address.
func (a *App) StartSignIn(ctx context.Context, q queryer) (any, error) {
	if a == nil {
		return nil, ErrOff
	}
	options, session, err := a.web.BeginDiscoverableLogin()
	if err != nil {
		return nil, err
	}
	return options.Response, a.keep(ctx, q, "", session)
}

// Proof is a passkey that was checked, for UseTx.
type Proof struct {
	Owner      string // the account or the operator
	id         string
	credential []byte
}

// Check verifies the browser's answer. Whatever is wrong is ErrRefused; the challenge is used up either way.
func (a *App) Check(ctx context.Context, q queryer, response []byte) (Proof, error) {
	if a == nil {
		return Proof{}, ErrOff
	}
	answer, err := protocol.ParseCredentialRequestResponseBytes(response)
	if err != nil {
		return Proof{}, fmt.Errorf("%w: %w", ErrRefused, err)
	}
	session, found, err := a.take(ctx, q, "", answer.Response.CollectedClientData.Challenge)
	if err != nil {
		return Proof{}, err
	}
	if !found {
		return Proof{}, fmt.Errorf("%w: unknown or used challenge", ErrRefused)
	}
	proof := Proof{id: encode(answer.RawID)}
	var raw []byte
	err = q.QueryRow(ctx, `SELECT `+a.owner+`,credential FROM paperboat.sign_in_passkeys WHERE credential_id=$1 AND `+a.owner+` IS NOT NULL`, proof.id).Scan(&proof.Owner, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		// The console's vault has passkeys of the same address, which the browser offers here too: those must not be forgotten.
		var vault bool
		if err = q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.environment_vault_passkeys WHERE credential_id=$1)`, proof.id).Scan(&vault); err != nil {
			return Proof{}, err
		}
		if vault {
			return Proof{}, fmt.Errorf("%w: it opens a vault only", ErrRefused)
		}
		return Proof{}, ErrUnknown
	}
	if err != nil {
		return Proof{}, err
	}
	var stored webauthn.Credential
	if err = json.Unmarshal(raw, &stored); err != nil {
		return Proof{}, err
	}
	owner := user{id: proof.Owner, credentials: []webauthn.Credential{stored}}
	_, used, err := a.web.ValidatePasskeyLogin(func(_, _ []byte) (webauthn.User, error) { return owner, nil }, session, answer)
	if err != nil {
		return Proof{}, fmt.Errorf("%w: %w", ErrRefused, err)
	}
	if used.Authenticator.CloneWarning {
		slog.WarnContext(ctx, "a passkey's counter did not go up: it may have been copied", "app", a.name, "owner", proof.Owner)
		used.Authenticator.CloneWarning = false // of this sign-in, not of the passkey
	}
	proof.credential, err = json.Marshal(used)
	return proof, err
}

// UseTx records a checked passkey's use in the transaction that signs in; one removed meanwhile is refused.
func (a *App) UseTx(ctx context.Context, tx *db.Tx, p Proof) error {
	tag, err := tx.Exec(ctx, `UPDATE paperboat.sign_in_passkeys SET credential=$3,last_used_at=now() WHERE credential_id=$1 AND `+a.owner+`=$2`, p.id, p.Owner, p.credential)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrUnknown
	}
	return err
}

func (a *App) stored(ctx context.Context, q queryer, owner string) ([]webauthn.Credential, error) {
	rows, err := q.Query(ctx, `SELECT credential FROM paperboat.sign_in_passkeys WHERE `+a.owner+`=$1 ORDER BY created_at,credential_id`, owner)
	if err != nil {
		return nil, err
	}
	raw, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return nil, err
	}
	out := make([]webauthn.Credential, len(raw))
	for i := range raw {
		if err = json.Unmarshal(raw[i], &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// StartAddTx is what the browser is asked to make a passkey with. The caller has fresh proof that owner is asking; name is
// the address the browser shows it under. The PRF extension is asked for so that the same passkey can open ENV later
// (console/lib/envvault/passkeys.ts); its value stays in the browser.
func (a *App) StartAddTx(ctx context.Context, tx *db.Tx, owner, name string) (any, error) {
	if a == nil {
		return nil, ErrOff
	}
	stored, err := a.stored(ctx, tx, owner)
	if err != nil {
		return nil, err
	}
	if len(stored) >= Maximum {
		return nil, ErrLimit
	}
	options, session, err := a.web.BeginRegistration(user{id: owner, name: name, credentials: stored},
		webauthn.WithExclusions(webauthn.Credentials(stored).CredentialDescriptors()), webauthn.WithExtensions(webauthn.WithExtensionPRFSupport()))
	if err != nil {
		return nil, err
	}
	return options.Response, a.keep(ctx, tx, owner, session)
}

// AddTx stores the passkey the browser made and answers its name: the password manager's where it is a known one, else made
// from what the browser calls itself.
func (a *App) AddTx(ctx context.Context, tx *db.Tx, owner string, response []byte, browser string) (string, error) {
	if a == nil {
		return "", ErrOff
	}
	answer, err := protocol.ParseCredentialCreationResponseBytes(response)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrRefused, err)
	}
	session, found, err := a.take(ctx, tx, owner, answer.Response.CollectedClientData.Challenge)
	if err != nil {
		return "", err
	}
	if !found {
		return "", ErrExpired
	}
	if !verifiable(answer.Response.AttestationObject.AuthData.AttData.CredentialPublicKey) {
		return "", fmt.Errorf("%w: its key is not one to check at every sign-in", ErrRefused)
	}
	made, err := a.web.CreateCredential(user{id: owner}, session, answer)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrRefused, err)
	}
	// Answered with it; the row's lock also makes two passkeys added at once count one after the other.
	if err = a.AnswerOfferTx(ctx, tx, owner); err != nil {
		return "", err
	}
	have, err := a.List(ctx, tx, owner)
	if err != nil {
		return "", err
	}
	if len(have.Passkeys) >= Maximum {
		return "", ErrLimit
	}
	raw, err := json.Marshal(made)
	if err != nil {
		return "", err
	}
	name := freeName(nameOf(made, browser), have.Passkeys)
	tag, err := tx.Exec(ctx, `INSERT INTO paperboat.sign_in_passkeys(credential_id,`+a.owner+`,name,credential) VALUES($1,$2,$3,$4) ON CONFLICT (credential_id) DO NOTHING`, encode(made.ID), owner, name, raw)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrKnown
	}
	return name, err
}

// verifiable refuses an RSA key so large that each sign-in with it would keep this server busy. Prior art: pocket-id
// backend/internal/service/webauthn_service.go.
func verifiable(key []byte) bool {
	parsed, err := webauthncose.ParsePublicKey(key)
	if err != nil {
		return false
	}
	rsa, is := parsed.(webauthncose.RSAPublicKeyData)
	return !is || len(rsa.Modulus) <= maxModulus
}

// AnswerOfferTx keeps that the owner added a passkey, or does not want to. No sign-in offers one again.
func (a *App) AnswerOfferTx(ctx context.Context, tx *db.Tx, owner string) error {
	table, where, _ := strings.Cut(a.offer, " WHERE ")
	_, err := tx.Exec(ctx, `UPDATE paperboat.`+table+` SET passkey_offer_answered=true WHERE `+where, owner)
	return err
}

// AfterSignInTx goes with a finished sign-in of owner. offers: it was one after which a passkey may be offered.
func (a *App) AfterSignInTx(ctx context.Context, tx *db.Tx, owner, name string, offers bool) (*AfterSignIn, error) {
	if a == nil {
		return nil, nil
	}
	have, err := a.List(ctx, tx, owner)
	if err != nil {
		return nil, err
	}
	out := &AfterSignIn{UserHandle: have.UserHandle, Accepted: []string{}}
	for _, p := range have.Passkeys {
		out.Accepted = append(out.Accepted, p.ID)
	}
	if !offers || len(have.Passkeys) > 0 {
		return out, nil
	}
	var answered bool
	if err = tx.QueryRow(ctx, `SELECT passkey_offer_answered FROM paperboat.`+a.offer, owner).Scan(&answered); err != nil || answered {
		return out, err
	}
	out.Offer, err = a.StartAddTx(ctx, tx, owner, name)
	return out, err
}

func (a *App) List(ctx context.Context, q queryer, owner string) (List, error) {
	if a == nil {
		return List{}, ErrOff
	}
	rows, err := q.Query(ctx, `SELECT credential_id,name,created_at,last_used_at FROM paperboat.sign_in_passkeys WHERE `+a.owner+`=$1 ORDER BY created_at,credential_id`, owner)
	if err != nil {
		return List{}, err
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Passkey])
	return List{UserHandle: encode([]byte(owner)), Passkeys: found, Maximum: Maximum}, err
}

// RenameTx answers the name the passkey had; the same as name: nothing changed.
func (a *App) RenameTx(ctx context.Context, tx *db.Tx, owner, id, name string) (before, after string, err error) {
	if a == nil {
		return "", "", ErrOff
	}
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 64 || strings.ContainsFunc(name, unicode.IsControl) {
		return "", "", ErrName
	}
	err = tx.QueryRow(ctx, `SELECT name FROM paperboat.sign_in_passkeys WHERE credential_id=$1 AND `+a.owner+`=$2 FOR UPDATE`, id, owner).Scan(&before)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrNotFound
	}
	if err == nil && before != name {
		_, err = tx.Exec(ctx, `UPDATE paperboat.sign_in_passkeys SET name=$2 WHERE credential_id=$1`, id, name)
	}
	return before, name, err
}

// RemoveTx answers the name of the passkey it removed. ErrLast: the account behind it has no password, no provider that is
// on, and no other passkey here.
func (a *App) RemoveTx(ctx context.Context, tx *db.Tx, owner, id string) (name string, err error) {
	if a == nil {
		return "", ErrOff
	}
	// The row's lock makes two that are removed at once see each other.
	if _, err = tx.Exec(ctx, `SELECT 1 FROM paperboat.`+a.offer+` FOR UPDATE`, owner); err != nil {
		return "", err
	}
	err = tx.QueryRow(ctx, `DELETE FROM paperboat.sign_in_passkeys WHERE credential_id=$1 AND `+a.owner+`=$2 RETURNING name`, id, owner).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		return "", err
	}
	account := `$1`
	if a.owner == "operator_id" {
		account = `(SELECT coalesce(user_id,'') FROM paperboat.operator_accounts WHERE id=$1)` // '': an operator of our cloud has a password
	}
	var left bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.sign_in_passkeys WHERE `+a.owner+`=$1) OR `+account+`=''
 OR EXISTS(SELECT 1 FROM paperboat.user_credentials WHERE user_id=`+account+` AND password_hash IS NOT NULL)
 OR EXISTS(SELECT 1 FROM paperboat.user_identities i JOIN paperboat.sign_in_providers p ON i.provider='oidc:'||p.id AND p.enabled WHERE i.user_id=`+account+`)`, owner).Scan(&left)
	if err == nil && !left {
		err = ErrLast
	}
	return name, err
}

// RemoveAccountsTx removes every passkey of an account, in the console and in the admin panel.
func RemoveAccountsTx(ctx context.Context, tx *db.Tx, userID string) error {
	_, err := tx.Exec(ctx, `DELETE FROM paperboat.sign_in_passkeys WHERE user_id=$1 OR operator_id=(SELECT id FROM paperboat.operator_accounts WHERE user_id=$1)`, userID)
	return err
}

// RemoveOperatorsTx removes every passkey of an operator, and those of the account the operator is.
func RemoveOperatorsTx(ctx context.Context, tx *db.Tx, operatorID string) error {
	_, err := tx.Exec(ctx, `DELETE FROM paperboat.sign_in_passkeys WHERE operator_id=$1 OR user_id=(SELECT user_id FROM paperboat.operator_accounts WHERE id=$1)`, operatorID)
	return err
}
