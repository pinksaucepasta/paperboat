// Package oidclogin is one trip to an OIDC provider and back: the authorization code flow with PKCE, a state used once by the
// browser that began, and a nonce in the signed ID token. Who may sign in with the answer is the caller's decision: package
// signin for a server with its own accounts, server/ee/teamidentity for a team's company sign-in.
package oidclogin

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
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/oauth2"

	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
)

var (
	// ErrUnreachable: the issuer address did not answer as an OIDC provider with HTTPS addresses.
	ErrUnreachable = errors.New("the provider did not answer at its issuer address")
	// ErrRefused: the provider did not confirm who somebody is, or its answer was not valid.
	ErrRefused = errors.New("the provider did not confirm the sign-in")
	// ErrExpired: the trip took too long, was used already, or another browser began it.
	// ErrClientRefused is an ErrRefused that nobody gets past: the provider does not take our client ID or secret.
	ErrClientRefused = errors.New("the provider refused the client ID or the client secret")
	ErrExpired       = errors.New("the sign-in expired or began in another browser")
	// ErrInvalid: the issuer or client is not one that could work.
	ErrInvalid = errors.New("the provider's settings are not valid")
)

const (
	tripLifetime   = 10 * time.Minute
	issuerLifetime = time.Hour
	maxReply       = 1 << 20
)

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

// HTTPClient reaches providers through transport: ten seconds, no redirects, bounded answers.
func HTTPClient(transport http.RoundTripper) *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: boundedReply{transport},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// Provider is this server's registration at an OIDC provider.
type Provider struct {
	Issuer, ClientID string
	Secret           []byte // encrypted; empty for a client without one
	RedirectURL      string
	Groups           bool // ask for the person's groups
}

// Validate refuses an issuer that is not a plain HTTPS address and a client id nobody has.
func (p Provider) Validate() error {
	u, err := url.Parse(p.Issuer)
	if err != nil || len(p.Issuer) > 512 || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		p.ClientID == "" || len(p.ClientID) > 256 {
		return ErrInvalid
	}
	return nil
}

// Client asks providers. The zero value with HTTP and Key set is ready.
type Client struct {
	HTTP *http.Client
	Key  string // decrypts Provider.Secret

	mu    sync.Mutex
	known map[string]knownIssuer
	// logouts asks on behalf of logout tokens (forLogouts).
	logouts *Client
}

type knownIssuer struct {
	provider   *oidc.Provider
	keys       *oidc.RemoteKeySet // for logout tokens (VerifyLogout)
	algorithms []string           // what it signs with
	until      time.Time
}

// Check reads what the issuer publishes about itself (ErrUnreachable).
func (c *Client) Check(ctx context.Context, issuer string) error {
	_, err := c.issuer(ctx, issuer)
	return err
}

// issuer reads what the provider publishes about itself, at most once an hour. Its signing keys are read when needed.
func (c *Client) issuer(ctx context.Context, address string) (*oidc.Provider, error) {
	known, err := c.find(ctx, address)
	return known.provider, err
}

func (c *Client) find(ctx context.Context, address string) (knownIssuer, error) {
	c.mu.Lock()
	known, ok := c.known[address]
	c.mu.Unlock()
	if ok && time.Now().Before(known.until) {
		return known, nil
	}
	found, err := oidc.NewProvider(oidc.ClientContext(ctx, c.HTTP), address)
	if err != nil {
		return knownIssuer{}, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	var claims struct {
		Keys       string   `json:"jwks_uri"`
		UserInfo   string   `json:"userinfo_endpoint"`
		Algorithms []string `json:"id_token_signing_alg_values_supported"`
	}
	if err = found.Claims(&claims); err != nil {
		return knownIssuer{}, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	endpoints := []string{found.Endpoint().AuthURL, found.Endpoint().TokenURL, claims.Keys}
	if claims.UserInfo != "" {
		endpoints = append(endpoints, claims.UserInfo)
	}
	for _, endpoint := range endpoints {
		if u, err := url.Parse(endpoint); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return knownIssuer{}, fmt.Errorf("%w: it names an address without HTTPS, or with a user name", ErrUnreachable)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.known == nil || len(c.known) > 100 {
		c.known = map[string]knownIssuer{}
	}
	known = knownIssuer{found, oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), c.HTTP), claims.Keys), claims.Algorithms, time.Now().Add(issuerLifetime)}
	c.known[address] = known
	return known, nil
}

func (c *Client) exchange(p Provider, found *oidc.Provider) (oauth2.Config, error) {
	config := oauth2.Config{ClientID: p.ClientID, Endpoint: found.Endpoint(), RedirectURL: p.RedirectURL, Scopes: []string{oidc.ScopeOpenID, "profile", "email"}}
	if p.Groups && groupsScope(found) {
		config.Scopes = append(config.Scopes, "groups")
	}
	if len(p.Secret) == 0 {
		return config, nil
	}
	secret, err := secrets.Decrypt(c.Key, p.Secret)
	config.ClientSecret = secret
	return config, err
}

// Trip is a sign-in on its way to a provider and back: to the server's own provider ProviderID, or to that of team TeamID.
type Trip struct {
	ProviderID, TeamID string
	Purpose            string
	UserID             string // who began it signed in, where that counts

	nonce, verifier string
}

type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Begin starts a trip: the provider's page to open, and the cookie that binds the way back to this browser.
func (c *Client) Begin(ctx context.Context, q querier, p Provider, t Trip) (address, browser string, err error) {
	found, err := c.issuer(ctx, p.Issuer)
	if err != nil {
		return "", "", err
	}
	config, err := c.exchange(p, found)
	if err != nil {
		return "", "", err
	}
	state, nonce, verifier := credentials.Token(), credentials.Token(), oauth2.GenerateVerifier()
	browser = credentials.Token()
	if _, err = q.Exec(ctx, `DELETE FROM paperboat.sign_in_provider_trips WHERE expires_at<now()`); err != nil {
		return "", "", err
	}
	if _, err = q.Exec(ctx, `INSERT INTO paperboat.sign_in_provider_trips(state_hash,browser_hash,provider_id,team_id,purpose,user_id,nonce,code_verifier,expires_at) VALUES($1,$2,nullif($3,''),nullif($4,''),$5,nullif($6,''),$7,$8,$9)`,
		credentials.Hash(state), credentials.Hash(browser), t.ProviderID, t.TeamID, t.Purpose, t.UserID, nonce, verifier, time.Now().Add(tripLifetime)); err != nil {
		return "", "", err
	}
	return config.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), browser, nil
}

// Take uses the state up, whatever comes after it (ErrExpired). to names where the trip has to have gone.
func Take(ctx context.Context, q querier, to Trip, state, browser string) (Trip, error) {
	var t Trip
	var bound []byte
	err := q.QueryRow(ctx, `DELETE FROM paperboat.sign_in_provider_trips WHERE state_hash=$1 AND expires_at>now() RETURNING coalesce(provider_id,''),coalesce(team_id,''),purpose,coalesce(user_id,''),nonce,code_verifier,browser_hash`, credentials.Hash(state)).
		Scan(&t.ProviderID, &t.TeamID, &t.Purpose, &t.UserID, &t.nonce, &t.verifier, &bound)
	if errors.Is(err, pgx.ErrNoRows) {
		return Trip{}, ErrExpired
	}
	if err != nil {
		return Trip{}, err
	}
	if t.ProviderID != to.ProviderID || t.TeamID != to.TeamID || browser == "" || subtle.ConstantTimeCompare(credentials.Hash(browser), bound) != 1 {
		return Trip{}, ErrExpired
	}
	return t, nil
}

// Person is what a provider says about who signed in.
type Person struct {
	Subject string
	// Session is the provider's name for the person's session there (sid), "" when it gives none.
	Session string
	Email   string // lower case; "" when it gives none
	Name    string
	// EmailVerified is the provider's word on the address; EmailVerifiedSaid is false when it says nothing about it.
	EmailVerified, EmailVerifiedSaid bool
	// HostedDomain is Google's: the Workspace the account belongs to, "" for a private Google account.
	HostedDomain string
	Username     string
	Groups       Groups // only when Provider.Groups
}

type claims struct {
	Email         string          `json:"email"`
	EmailVerified json.RawMessage `json:"email_verified"`
	Name          string          `json:"name"`
	Username      string          `json:"preferred_username"`
	HostedDomain  string          `json:"hd"`
	Session       any             `json:"sid"`
	groupClaims
}

// verified reads true, false, and the same as text, which some providers send. said: the claim is there.
func (c claims) verified() (yes, said bool) {
	switch strings.Trim(string(c.EmailVerified), `"`) {
	case "true":
		return true, true
	case "", "null":
		return false, false
	}
	return false, true
}

// Finish exchanges the code and checks the signed answer: issuer, audience, expiry, signature, nonce (ErrRefused).
func (c *Client) Finish(ctx context.Context, p Provider, t Trip, code string) (Person, error) {
	refuse := func(err error) (Person, error) { return Person{}, fmt.Errorf("%w: %w", ErrRefused, err) }
	found, err := c.issuer(ctx, p.Issuer)
	if err != nil {
		return refuse(err)
	}
	config, err := c.exchange(p, found)
	if err != nil {
		return Person{}, err
	}
	ctx = oidc.ClientContext(ctx, c.HTTP)
	token, err := config.Exchange(ctx, code, oauth2.VerifierOption(t.verifier))
	if err != nil {
		var answer *oauth2.RetrieveError
		if errors.As(err, &answer) { // its text holds the provider's whole answer
			code := answer.ErrorCode
			err = fmt.Errorf("the token endpoint answered %q", code)
			if code == "invalid_client" || code == "unauthorized_client" {
				err = fmt.Errorf("%w: %w", ErrClientRefused, err)
			}
		}
		return refuse(err)
	}
	raw, _ := token.Extra("id_token").(string)
	signed, err := found.Verifier(&oidc.Config{ClientID: p.ClientID}).Verify(ctx, raw)
	if err != nil {
		return refuse(err)
	}
	if subtle.ConstantTimeCompare([]byte(signed.Nonce), []byte(t.nonce)) != 1 {
		return refuse(errors.New("the ID token is for another sign-in"))
	}
	if signed.Subject == "" || len(signed.Subject) > 255 {
		return refuse(errors.New("the ID token names nobody"))
	}
	var said claims
	if err = signed.Claims(&said); err != nil {
		return refuse(err)
	}
	groups, session := said.groupClaims, sessionName(said.Session)
	if said.Email == "" {
		info, err := found.UserInfo(ctx, oauth2.StaticTokenSource(token))
		if err != nil {
			return refuse(err)
		}
		if info.Subject != signed.Subject {
			return refuse(errors.New("the provider answered about somebody else"))
		}
		// The address and whether it is confirmed count only together, from the same answer.
		var more claims
		if err = info.Claims(&more); err != nil {
			return refuse(err)
		}
		if more.Name == "" {
			more.Name = said.Name
		}
		if more.Username == "" {
			more.Username = said.Username
		}
		more.HostedDomain = said.HostedDomain
		said = more
	}
	out := Person{Subject: signed.Subject, Session: session, Email: strings.ToLower(strings.TrimSpace(said.Email)), Name: said.Name, Username: said.Username, HostedDomain: strings.ToLower(said.HostedDomain)}
	out.EmailVerified, out.EmailVerifiedSaid = said.verified()
	if p.Groups {
		out.Groups = readGroups(ctx, found, token, signed.Subject, groups)
	}
	return out, nil
}
