package signin

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
)

// Signing in with an OIDC provider: the authorization code flow with PKCE, a state used once by the browser that began, and a
// nonce in the signed ID token. A person is known by the provider's own subject, never by their address.

// The purposes of a trip to a provider.
const (
	PurposeSignIn     = "sign_in"
	PurposeConnect    = "connect"
	PurposeAdminPanel = "admin_panel"

	tripLifetime   = 10 * time.Minute
	issuerLifetime = time.Hour
	maxReply       = 1 << 20
)

type provider struct {
	id, name, issuer, clientID          string
	enabled, registrations, trustsEmail bool
	secret                              []byte
}

const providerColumns = `id,name,issuer,client_id,coalesce(client_secret_cipher,''::bytea),enabled,registrations,trusts_email`

func scanProvider(row pgx.Row) (p provider, err error) {
	err = row.Scan(&p.id, &p.name, &p.issuer, &p.clientID, &p.secret, &p.enabled, &p.registrations, &p.trustsEmail)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return p, err
}

// boundedReply ends a provider's answer that is larger than any real one.
type boundedReply struct{ next http.RoundTripper }

func (b boundedReply) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := b.next.RoundTrip(r)
	if err == nil {
		response.Body = struct {
			io.Reader
			io.Closer
		}{io.LimitReader(response.Body, maxReply), response.Body}
	}
	return response, err
}

// ProviderClient reaches providers: ten seconds, no redirects, bounded answers. A provider on a private address is fine: on a
// self-hosted server it often stands next to it, and only an admin adds one.
func ProviderClient() *http.Client {
	//paperboat:allow-source-policy default-http owner=signin reason=bounded_reply_timeout_and_no_redirects
	return &http.Client{Timeout: 10 * time.Second, Transport: boundedReply{http.DefaultTransport},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

type knownIssuer struct {
	provider *oidc.Provider
	until    time.Time
}

// issuer reads what the provider publishes about itself, at most once an hour. Its signing keys are read when needed.
func (s *Service) issuer(ctx context.Context, address string) (*oidc.Provider, error) {
	s.mu.Lock()
	known, ok := s.known[address]
	s.mu.Unlock()
	if ok && time.Now().Before(known.until) {
		return known.provider, nil
	}
	found, err := oidc.NewProvider(oidc.ClientContext(ctx, s.HTTP), address)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrProviderUnreachable, err)
	}
	var claims struct {
		Keys     string `json:"jwks_uri"`
		UserInfo string `json:"userinfo_endpoint"`
	}
	if err = found.Claims(&claims); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrProviderUnreachable, err)
	}
	endpoints := []string{found.Endpoint().AuthURL, found.Endpoint().TokenURL, claims.Keys}
	if claims.UserInfo != "" {
		endpoints = append(endpoints, claims.UserInfo)
	}
	for _, endpoint := range endpoints {
		if u, err := url.Parse(endpoint); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return nil, fmt.Errorf("%w: it names an address without HTTPS, or with a user name", ErrProviderUnreachable)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.known == nil || len(s.known) > 100 {
		s.known = map[string]knownIssuer{}
	}
	s.known[address] = knownIssuer{found, time.Now().Add(issuerLifetime)}
	return found, nil
}

// callbackURL is one of two addresses: the console's or the admin panel's.
func (s *Service) callbackURL(id, purpose string) string {
	origin := s.ConsoleOrigin
	if purpose == PurposeAdminPanel {
		origin = s.AdminOrigin
	}
	return strings.TrimRight(origin, "/") + "/login/provider/" + id
}

func (s *Service) exchange(p provider, found *oidc.Provider, purpose string) (oauth2.Config, error) {
	config := oauth2.Config{ClientID: p.clientID, Endpoint: found.Endpoint(), RedirectURL: s.callbackURL(p.id, purpose), Scopes: []string{oidc.ScopeOpenID, "profile", "email"}}
	if len(p.secret) == 0 {
		return config, nil
	}
	secret, err := secrets.Decrypt(s.Key, p.secret)
	config.ClientSecret = secret
	return config, err
}

// StartProvider begins a trip: the provider's page to open, and the cookie that binds the way back to this browser. userID is
// who connects the provider.
func (s *Service) StartProvider(ctx context.Context, id, purpose, userID string) (address, browser string, err error) {
	if purpose != PurposeSignIn && purpose != PurposeAdminPanel && (purpose != PurposeConnect || userID == "") {
		return "", "", ErrInvalid
	}
	if purpose == PurposeSignIn {
		if err = signinrules.CheckAddress(ctx, s.Store.Pool()); err != nil {
			return "", "", err
		}
	}
	p, err := scanProvider(s.Store.Pool().QueryRow(ctx, `SELECT `+providerColumns+` FROM paperboat.sign_in_providers WHERE id=$1 AND enabled`, id))
	if err != nil {
		return "", "", err
	}
	found, err := s.issuer(ctx, p.issuer)
	if err != nil {
		return "", "", err
	}
	config, err := s.exchange(p, found, purpose)
	if err != nil {
		return "", "", err
	}
	state, nonce, verifier := credentials.Token(), credentials.Token(), oauth2.GenerateVerifier()
	browser = credentials.Token()
	if _, err = s.Store.Pool().Exec(ctx, `DELETE FROM paperboat.sign_in_provider_trips WHERE expires_at<now()`); err != nil {
		return "", "", err
	}
	if _, err = s.Store.Pool().Exec(ctx, `INSERT INTO paperboat.sign_in_provider_trips(state_hash,browser_hash,provider_id,purpose,user_id,nonce,code_verifier,expires_at) VALUES($1,$2,$3,$4,nullif($5,''),$6,$7,$8)`,
		credentials.Hash(state), credentials.Hash(browser), id, purpose, userID, nonce, verifier, time.Now().Add(tripLifetime)); err != nil {
		return "", "", err
	}
	return config.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), browser, nil
}

type trip struct{ purpose, userID, nonce, verifier string }

// takeTrip uses the state up, whatever comes after it.
func (s *Service) takeTrip(ctx context.Context, id, state, browser string) (trip, error) {
	var t trip
	var bound []byte
	var provider string
	err := s.Store.Pool().QueryRow(ctx, `DELETE FROM paperboat.sign_in_provider_trips WHERE state_hash=$1 AND expires_at>now() RETURNING provider_id,purpose,coalesce(user_id,''),nonce,code_verifier,browser_hash`, credentials.Hash(state)).
		Scan(&provider, &t.purpose, &t.userID, &t.nonce, &t.verifier, &bound)
	if errors.Is(err, pgx.ErrNoRows) {
		return trip{}, ErrExpired
	}
	if err != nil {
		return trip{}, err
	}
	if provider != id || browser == "" || subtle.ConstantTimeCompare(credentials.Hash(browser), bound) != 1 {
		return trip{}, ErrExpired
	}
	return t, nil
}

// person is what a provider says about who signed in.
type person struct {
	identity
	name string
	// confirmed: the provider says so, or the admin trusts its addresses and it does not say otherwise.
	confirmed bool
}

type providerClaims struct {
	Email         string          `json:"email"`
	EmailVerified json.RawMessage `json:"email_verified"`
	Name          string          `json:"name"`
	Username      string          `json:"preferred_username"`
}

// verified reads true, false, and the same as text, which some providers send. said: the claim is there.
func (c providerClaims) verified() (yes, said bool) {
	switch strings.Trim(string(c.EmailVerified), `"`) {
	case "true":
		return true, true
	case "", "null":
		return false, false
	}
	return false, true
}

// ask exchanges the code and checks the signed answer: issuer, audience, expiry, signature, nonce.
func (s *Service) ask(ctx context.Context, p provider, t trip, code string) (person, error) {
	refuse := func(err error) (person, error) { return person{}, fmt.Errorf("%w: %w", ErrProviderRefused, err) }
	found, err := s.issuer(ctx, p.issuer)
	if err != nil {
		return refuse(err)
	}
	config, err := s.exchange(p, found, t.purpose)
	if err != nil {
		return person{}, err
	}
	ctx = oidc.ClientContext(ctx, s.HTTP)
	token, err := config.Exchange(ctx, code, oauth2.VerifierOption(t.verifier))
	if err != nil {
		var answer *oauth2.RetrieveError
		if errors.As(err, &answer) { // its text holds the provider's whole answer
			err = fmt.Errorf("the token endpoint answered %q", answer.ErrorCode)
		}
		return refuse(err)
	}
	raw, _ := token.Extra("id_token").(string)
	signed, err := found.Verifier(&oidc.Config{ClientID: p.clientID}).Verify(ctx, raw)
	if err != nil {
		return refuse(err)
	}
	if subtle.ConstantTimeCompare([]byte(signed.Nonce), []byte(t.nonce)) != 1 {
		return refuse(errors.New("the ID token is for another sign-in"))
	}
	if signed.Subject == "" || len(signed.Subject) > 255 {
		return refuse(errors.New("the ID token names nobody"))
	}
	var claims providerClaims
	if err = signed.Claims(&claims); err != nil {
		return refuse(err)
	}
	if claims.Email == "" {
		info, err := found.UserInfo(ctx, oauth2.StaticTokenSource(token))
		if err != nil {
			return refuse(err)
		}
		if info.Subject != signed.Subject {
			return refuse(errors.New("the provider answered about somebody else"))
		}
		// The address and whether it is confirmed count only together, from the same answer.
		var more providerClaims
		if err = info.Claims(&more); err != nil {
			return refuse(err)
		}
		if more.Name == "" {
			more.Name = claims.Name
		}
		if more.Username == "" {
			more.Username = claims.Username
		}
		claims = more
	}
	yes, said := claims.verified()
	out := person{identity: identity{provider: p.id, subject: signed.Subject, email: canonicalInput(claims.Email)}, name: claims.Name, confirmed: yes || p.trustsEmail && !said}
	if out.name, err = cleanName(out.name); err != nil {
		out.name, _ = cleanName(claims.Username)
	}
	return out, nil
}

// FinishProvider ends the trip. userID is who is signed in on this browser, for connecting a provider.
func (s *Service) FinishProvider(ctx context.Context, id, code, state, browser, userID string) (Outcome, error) {
	t, err := s.takeTrip(ctx, id, state, browser)
	if err != nil {
		return Outcome{}, err
	}
	if t.purpose == PurposeConnect && (userID == "" || t.userID != userID) {
		return Outcome{}, ErrExpired
	}
	p, err := scanProvider(s.Store.Pool().QueryRow(ctx, `SELECT `+providerColumns+` FROM paperboat.sign_in_providers WHERE id=$1 AND enabled`, id))
	if err != nil {
		return Outcome{}, err
	}
	who, err := s.ask(ctx, p, t, code)
	if err != nil {
		return Outcome{}, err
	}
	var out Outcome
	var taken bool
	err = s.Teams.InMembershipTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out, taken = Outcome{}, false
		// An admin may have switched it off, or pointed it elsewhere, while it was asked.
		now, err := scanProvider(tx.QueryRow(ctx, `SELECT `+providerColumns+` FROM sign_in_providers WHERE id=$1 AND enabled`, id))
		if err != nil {
			return err
		}
		if now.issuer != p.issuer || now.clientID != p.clientID {
			return ErrExpired
		}
		var known string
		err = tx.QueryRow(ctx, `SELECT user_id FROM user_identities WHERE provider=$1 AND provider_subject=$2`, who.identity.name(), who.subject).Scan(&known)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		switch {
		case t.purpose == PurposeConnect:
			out = Outcome{State: StateSignedIn}
			return s.connectTx(ctx, tx, userID, who.identity)
		case t.purpose == PurposeAdminPanel:
			out, err = s.providerAdminTx(ctx, tx, known)
			return err
		case known != "":
			out, err = s.beginTx(ctx, tx, known, id, nil)
			return err
		}
		out, taken, err = s.newAtProviderTx(ctx, tx, now, who)
		return err
	})
	if err == nil && taken {
		err = ErrEmailTaken // with the cookie of the sign-in that waits for the password
	}
	return out, err
}

func (s *Service) providerAdminTx(ctx context.Context, tx *db.Tx, userID string) (Outcome, error) {
	if userID == "" {
		return Outcome{}, ErrForbidden
	}
	rules, err := signinrules.Read(ctx, tx)
	if err != nil {
		return Outcome{}, err
	}
	if !rules.AdminFrom(audit.ClientFrom(ctx).IP) {
		return Outcome{}, signinrules.ErrAddress
	}
	operatorID, _, err := operatorauth.AccountOperatorTx(ctx, tx, userID)
	if errors.Is(err, operatorauth.ErrNotFound) {
		return Outcome{}, ErrForbidden
	}
	if err != nil {
		return Outcome{}, err
	}
	return s.beginAdminTx(ctx, tx, operatorID, false)
}

// newAtProviderTx is a first sign-in through a provider, with an address that the provider or the admin vouches for: the account with this address when both sides confirm it and the
// admin trusts the provider, that account after its password (taken), or a new account.
func (s *Service) newAtProviderTx(ctx context.Context, tx *db.Tx, p provider, who person) (out Outcome, taken bool, err error) {
	if who.email == "" {
		return Outcome{}, false, fmt.Errorf("%w: it gives no e-mail address", ErrProviderRefused)
	}
	// Before anything is looked up, so that the answer does not tell whether the address has an account.
	if !who.confirmed {
		return Outcome{}, false, ErrEmailUnconfirmed
	}
	var userID, address string
	var confirmed, connected bool
	err = tx.QueryRow(ctx, `SELECT u.id,lower(u.primary_email),u.email_verified,EXISTS(SELECT 1 FROM user_identities i WHERE i.user_id=u.id AND i.provider=$2)
 FROM users u WHERE paperboat.canonical_email_address(u.primary_email)=paperboat.canonical_email_address($1)`, who.email, who.identity.name()).Scan(&userID, &address, &confirmed, &connected)
	if err == nil {
		if p.trustsEmail && confirmed && address == who.email && !connected {
			if err = s.connectTx(ctx, tx, userID, who.identity); err != nil {
				return Outcome{}, false, err
			}
			out, err = s.beginTx(ctx, tx, userID, p.id, nil)
			return out, false, err
		}
		if err = s.Auth.MaySignInTx(ctx, tx, userID); err != nil {
			return Outcome{}, false, err
		}
		out, err = s.pendingTx(ctx, tx, userID, stepPassword, p.id, &who.identity)
		return out, true, err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Outcome{}, false, err
	}
	var invited bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_invitations i JOIN teams t USING(team_id) WHERE paperboat.canonical_email_address(i.recipient_email)=paperboat.canonical_email_address($1)
  AND i.accepted_at IS NULL AND i.cancelled_at IS NULL AND i.expires_at>now() AND t.deleted_at IS NULL AND NOT t.suspended)
 OR EXISTS(SELECT 1 FROM sign_in_links WHERE kind='invitation' AND invitation_id IS NULL AND email=$1 AND expires_at>now())`, who.email).Scan(&invited); err != nil {
		return Outcome{}, false, err
	}
	if !invited && !p.registrations {
		return Outcome{}, false, auth.ErrRegistrationsOff
	}
	if err = signinrules.CheckAddress(ctx, tx); err != nil {
		return Outcome{}, false, err
	}
	if who.name == "" {
		who.name, _, _ = strings.Cut(who.email, "@")
	}
	userID, joined, err := auth.CreateAccountTx(ctx, tx, auth.NewAccount{Email: who.email, Name: who.name, Proven: true, Invited: invited, Method: p.id})
	if err != nil {
		return Outcome{}, false, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM sign_in_links WHERE kind='invitation' AND invitation_id IS NULL AND email=$1`, who.email); err != nil {
		return Outcome{}, false, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO user_identities(user_id,provider,provider_subject,email) VALUES($1,$2,$3,$4)`, userID, who.identity.name(), who.subject, who.email); err != nil {
		return Outcome{}, false, err
	}
	out, err = s.beginTx(ctx, tx, userID, p.id, nil)
	out.JoinedTeam = joined
	return out, false, err
}

// connectTx lets the person sign in with this provider account from now on. One account at a provider belongs to one
// person; connecting another one of the same provider replaces the first.
func (s *Service) connectTx(ctx context.Context, tx *db.Tx, userID string, i identity) error {
	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM sign_in_providers WHERE id=$1 AND enabled`, i.provider).Scan(&name); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM user_identities WHERE user_id=$1 AND provider=$2`, userID, i.name()); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO user_identities(user_id,provider,provider_subject,email) VALUES($1,$2,$3,$4) ON CONFLICT (provider,provider_subject) DO NOTHING`, userID, i.name(), i.subject, i.email)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrProviderInUse
	}
	if err = s.eventTx(ctx, tx, userID, "user.provider_connected", map[string]any{"provider": name}); err != nil {
		return err
	}
	return s.NoticeTx(ctx, tx, userID, "A new way to sign in was connected")
}
