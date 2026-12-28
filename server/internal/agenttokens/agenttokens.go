// Package agenttokens gives AI agents (MCP clients) their tokens on a server with its own accounts: OAuth 2.1 with dynamic
// registration, PKCE, and a person who says yes in the console. What an agent may then do, and for how long, is decided by
// package mcpauth as everywhere.
//
// Prior art: coder/coderd/oauth2provider (registration, S256 only, a code used twice ends its tokens, rotated refresh
// tokens). Ours keeps no client secrets: an agent runs on somebody's machine and cannot hold one.
package agenttokens

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
)

// Error is an OAuth error; Code is one of RFC 6749 and RFC 7591.
type Error struct{ Code, Description string }

func (e *Error) Error() string { return e.Code + ": " + e.Description }

var (
	// ErrUnknownClient and ErrRedirect are shown to the person and never sent to the address in the request.
	ErrUnknownClient = errors.New("this agent is not registered here")
	ErrRedirect      = errors.New("this address was not registered by the agent")
	// ErrRequest: the request for consent is unknown, decided or too old.
	ErrRequest = errors.New("this request is not open any more")
)

const (
	requestLifetime = 10 * time.Minute
	codeLifetime    = time.Minute
	AccessLifetime  = time.Hour
	refreshLifetime = 30 * 24 * time.Hour
	maxRedirects    = 10
	maxAddress      = 2048
)

type Service struct {
	DB *db.DB
	// Issuer is this server's public address, ConsoleOrigin where the person decides, Resource what the tokens are for.
	Issuer, ConsoleOrigin, Resource string
}

// Register stores an agent that introduced itself. Nobody has said yes to it, so it can do nothing yet; one that nobody
// connects within a day is deleted.
func (s *Service) Register(ctx context.Context, name string, redirects []string) (clientID string, err error) {
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > 128 || strings.ContainsFunc(name, unicode.IsControl) {
		return "", &Error{"invalid_client_metadata", "client_name is up to 128 characters"}
	}
	if len(redirects) == 0 || len(redirects) > maxRedirects {
		return "", &Error{"invalid_redirect_uri", "give 1 to 10 redirect_uris"}
	}
	for _, address := range redirects {
		if !validRedirect(address) {
			return "", &Error{"invalid_redirect_uri", "use HTTPS, HTTP on this computer, or the agent's own scheme, without a fragment"}
		}
	}
	name = cmp.Or(mcpauth.CleanClientName(name), "Unnamed agent") // the person reads it when they decide
	clientID = "agent_" + uuid.NewString()
	return clientID, s.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM agent_clients WHERE connected_at IS NULL AND created_at<now()-interval '1 day'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO agent_clients(client_id,name,redirect_uris) VALUES($1,$2,$3)`, clientID, name, redirects)
		return err
	})
}

func validRedirect(address string) bool {
	u, err := url.Parse(address)
	if err != nil || len(address) > maxAddress || u.Scheme == "" || u.Fragment != "" || u.User != nil || strings.ContainsFunc(address, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return false
	}
	switch u.Scheme {
	case "https":
		return u.Host != ""
	case "http":
		return loopback(u)
	}
	// An app's own scheme is a domain name turned around (RFC 8252, 7.1): nothing a browser or a system runs has a dot.
	return u.Opaque == "" && strings.Contains(u.Scheme, ".")
}

func loopback(u *url.URL) bool {
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
}

// sameRedirect compares exactly, but for the port on this computer: an agent opens a free one each time (RFC 8252, 7.3).
func sameRedirect(registered, asked string) bool {
	if registered == asked {
		return true
	}
	a, errA := url.Parse(registered)
	b, errB := url.Parse(asked)
	if errA != nil || errB != nil || a.Scheme != "http" || b.Scheme != "http" || !loopback(a) || !loopback(b) || a.Hostname() != b.Hostname() {
		return false
	}
	a.Host, b.Host = a.Hostname(), b.Hostname()
	return a.String() == b.String()
}

// Ask is an agent's request for consent, as its browser link has it.
type Ask struct{ ClientID, RedirectURI, ResponseType, State, Challenge, ChallengeMethod, Resource string }

// Authorize stores the request and returns the console page where the person decides. ErrUnknownClient and ErrRedirect must
// not redirect; any other refusal goes back to the agent (the returned address).
func (s *Service) Authorize(ctx context.Context, in Ask) (address string, err error) {
	var registered []string
	err = s.DB.Pool().QueryRow(ctx, `SELECT redirect_uris FROM paperboat.agent_clients WHERE client_id=$1`, in.ClientID).Scan(&registered)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrUnknownClient
	}
	if err != nil {
		return "", err
	}
	if !validRedirect(in.RedirectURI) || !slices.ContainsFunc(registered, func(r string) bool { return sameRedirect(r, in.RedirectURI) }) {
		return "", ErrRedirect
	}
	if len(in.State) > 1024 {
		return s.back(in.RedirectURI, "", url.Values{"error": {"invalid_request"}}), nil
	}
	if in.ResponseType != "code" {
		return s.back(in.RedirectURI, in.State, url.Values{"error": {"unsupported_response_type"}}), nil
	}
	if in.ChallengeMethod != "S256" || len(in.Challenge) != 43 {
		return s.back(in.RedirectURI, in.State, url.Values{"error": {"invalid_request"}, "error_description": {"PKCE with S256 is required"}}), nil
	}
	if in.Resource != "" && strings.TrimRight(in.Resource, "/") != strings.TrimRight(s.Resource, "/") {
		return s.back(in.RedirectURI, in.State, url.Values{"error": {"invalid_target"}}), nil
	}
	id := credentials.Token()
	err = s.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM agent_consents r WHERE expires_at<now()-interval '1 day' AND NOT EXISTS(SELECT 1 FROM agent_tokens t WHERE t.consent_id=r.id)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO agent_consents(id,client_id,redirect_uri,state,code_challenge,expires_at) VALUES($1,$2,$3,$4,$5,$6)`, id, in.ClientID, in.RedirectURI, in.State, in.Challenge, time.Now().Add(requestLifetime))
		return err
	})
	return strings.TrimRight(s.ConsoleOrigin, "/") + "/agents/authorize?request=" + url.QueryEscape(id), err
}

// back is the agent's address with the answer. iss says who answers (RFC 9207).
func (s *Service) back(redirect, state string, answer url.Values) string {
	u, err := url.Parse(redirect)
	if err != nil {
		return ""
	}
	q := u.Query()
	for name, values := range answer {
		q[name] = values
	}
	if state != "" {
		q.Set("state", state)
	}
	q.Set("iss", s.Issuer)
	u.RawQuery = q.Encode()
	return u.String()
}

// Request is what the consent page shows. The name is the agent's own word; the address is where the answer goes.
type Request struct {
	Name      string    `json:"client_name"`
	Address   string    `json:"redirect_address"`
	ExpiresAt time.Time `json:"expires_at"`
}

const openRequest = `SELECT c.name,r.redirect_uri,r.state,r.expires_at,r.client_id FROM paperboat.agent_consents r JOIN paperboat.agent_clients c USING(client_id) WHERE r.id=$1 AND r.user_id IS NULL AND r.used_at IS NULL AND r.expires_at>now()`

func (s *Service) Request(ctx context.Context, id string) (Request, error) {
	var out Request
	var redirect, state, client string
	err := s.DB.Pool().QueryRow(ctx, openRequest, id).Scan(&out.Name, &redirect, &state, &out.ExpiresAt, &client)
	if errors.Is(err, pgx.ErrNoRows) {
		return Request{}, ErrRequest
	}
	// An app's own scheme may have no host to name: then the person sees all of it.
	if u, parseErr := url.Parse(redirect); parseErr == nil && u.Host != "" {
		out.Address = u.Scheme + "://" + u.Host
	} else {
		out.Address = redirect
	}
	return out, err
}

// Decide answers the agent for the signed-in person, once: with a code, or that they said no. toolsets are what they
// allowed it to change; its first call takes them over (mcpauth.Authorizer.Grant).
func (s *Service) Decide(ctx context.Context, id, userID string, yes bool, toolsets []string) (address string, err error) {
	code := credentials.Token()
	toolsets = append([]string{}, slices.Compact(slices.Sorted(slices.Values(toolsets)))...) // none is an empty list, never NULL
	err = s.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var name, redirect, state, client string
		var expires time.Time
		err := tx.QueryRow(ctx, openRequest+` FOR UPDATE OF r`, id).Scan(&name, &redirect, &state, &expires, &client)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRequest
		}
		if err != nil {
			return err
		}
		if !yes {
			address = s.back(redirect, state, url.Values{"error": {"access_denied"}})
			if _, err = tx.Exec(ctx, `UPDATE agent_consents SET used_at=now() WHERE id=$1`, id); err != nil {
				return err
			}
			return record(ctx, tx, "agent.refused", audit.ActorUser, userID, id, client)
		}
		if err = signinrules.CheckAddress(ctx, tx); err != nil {
			return err // a new token, like an API token
		}
		if _, err = tx.Exec(ctx, `UPDATE agent_consents SET user_id=$2,code_hash=$3,expires_at=$4,write_toolsets=$5 WHERE id=$1`, id, userID, credentials.Hash(code), time.Now().Add(codeLifetime), toolsets); err != nil {
			return err
		}
		address = s.back(redirect, state, url.Values{"code": {code}})
		_, err = tx.Exec(ctx, `UPDATE agent_clients SET connected_at=coalesce(connected_at,now()) WHERE client_id=$1`, client)
		return err
	})
	return address, err
}

// Tokens is the answer of the token endpoint.
type Tokens struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
}

var errGrant = &Error{"invalid_grant", "the code or token is not valid any more; connect again"}

// Exchange turns a code into tokens, once. A code that comes a second time was seen by somebody else: its tokens end.
func (s *Service) Exchange(ctx context.Context, clientID, code, redirect, verifier string) (out Tokens, err error) {
	var stolen bool
	err = s.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out, stolen = Tokens{}, false
		var id, client, userID, asked, challenge string
		var used, live bool
		err := tx.QueryRow(ctx, `SELECT r.id,r.client_id,r.user_id,r.redirect_uri,r.code_challenge,r.used_at IS NOT NULL,r.expires_at>now() AND u.status='active' FROM agent_consents r JOIN users u ON u.id=r.user_id WHERE r.code_hash=$1 FOR UPDATE OF r`, credentials.Hash(code)).
			Scan(&id, &client, &userID, &asked, &challenge, &used, &live)
		if errors.Is(err, pgx.ErrNoRows) {
			return errGrant
		}
		if err != nil {
			return err
		}
		if used {
			stolen = true
			return endStolen(ctx, tx, userID, id, client)
		}
		sum := sha256.Sum256([]byte(verifier))
		if !live || client != clientID || asked != redirect || len(verifier) < 43 || len(verifier) > 128 ||
			subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(challenge)) != 1 {
			return errGrant
		}
		if err = signinrules.CheckAddress(ctx, tx); errors.Is(err, signinrules.ErrAddress) {
			return &Error{Code: "invalid_grant", Description: "this server does not allow signing in from this network"}
		} else if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE agent_consents SET used_at=now() WHERE id=$1`, id); err != nil {
			return err
		}
		out, err = issueTx(ctx, tx, id, userID, client)
		return err
	})
	if err == nil && stolen {
		err = errGrant
	}
	return out, err
}

// Refresh exchanges a refresh token for a new pair, once. One that comes a second time ends the agent's connection.
func (s *Service) Refresh(ctx context.Context, clientID, token string) (out Tokens, err error) {
	var stolen bool
	err = s.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out, stolen = Tokens{}, false
		var consent, userID, client string
		var used, live bool
		err := tx.QueryRow(ctx, `SELECT t.consent_id,t.user_id,t.client_id,t.used_at IS NOT NULL,t.expires_at>now() AND u.status='active' FROM agent_tokens t JOIN users u ON u.id=t.user_id WHERE t.token_hash=$1 AND t.kind='refresh' FOR UPDATE OF t`, credentials.Hash(token)).
			Scan(&consent, &userID, &client, &used, &live)
		if errors.Is(err, pgx.ErrNoRows) {
			return errGrant
		}
		if err != nil {
			return err
		}
		if used {
			stolen = true
			return endStolen(ctx, tx, userID, consent, client)
		}
		if !live || client != clientID {
			return errGrant
		}
		if _, err = tx.Exec(ctx, `UPDATE agent_tokens SET used_at=now() WHERE token_hash=$1`, credentials.Hash(token)); err != nil {
			return err
		}
		out, err = issueTx(ctx, tx, consent, userID, client)
		return err
	})
	if err == nil && stolen {
		err = errGrant
	}
	return out, err
}

func issueTx(ctx context.Context, tx *db.Tx, consent, userID, client string) (Tokens, error) {
	if _, err := tx.Exec(ctx, `DELETE FROM agent_tokens WHERE expires_at<now()`); err != nil {
		return Tokens{}, err
	}
	out := Tokens{AccessToken: credentials.Token(), TokenType: "Bearer", ExpiresIn: int(AccessLifetime / time.Second), RefreshToken: credentials.Token()}
	_, err := tx.Exec(ctx, `INSERT INTO agent_tokens(token_hash,kind,consent_id,user_id,client_id,expires_at) VALUES($1,'access',$3,$4,$5,$6),($2,'refresh',$3,$4,$5,$7)`,
		credentials.Hash(out.AccessToken), credentials.Hash(out.RefreshToken), consent, userID, client, time.Now().Add(AccessLifetime), time.Now().Add(refreshLifetime))
	return out, err
}

// endStolen ends the tokens of a sign-in whose used code or token came back: somebody else has a copy. One line, when
// there was something to end.
func endStolen(ctx context.Context, tx *db.Tx, userID, consent, client string) error {
	ended, err := tx.Exec(ctx, `DELETE FROM agent_tokens WHERE consent_id=$1`, consent)
	if err != nil || ended.RowsAffected() == 0 {
		return err
	}
	return record(ctx, tx, "agent.token_reused", audit.ActorSystem, userID, consent, client)
}

// record writes what happened to an agent's sign-in, in the change's transaction.
func record(ctx context.Context, tx *db.Tx, event string, actor audit.ActorType, userID, consent, client string) error {
	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM agent_clients WHERE client_id=$1`, client).Scan(&name); err != nil {
		return err
	}
	return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: actor, EventType: event, ResourceType: "user", ResourceID: userID,
		Metadata: map[string]any{"authorization_id": consent, "client_id": client, "client_name": name}})
}

// Revoke ends the connection a token belongs to; the token itself is the permission. An unknown one is no error (RFC 7009).
func (s *Service) Revoke(ctx context.Context, token string) error {
	return s.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var consent, userID, client string
		err := tx.QueryRow(ctx, `SELECT consent_id,user_id,client_id FROM agent_tokens WHERE token_hash=$1 FOR UPDATE`, credentials.Hash(token)).Scan(&consent, &userID, &client)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM agent_tokens WHERE consent_id=$1`, consent); err != nil {
			return err
		}
		return record(ctx, tx, "agent.signed_out", audit.ActorSystem, userID, consent, client)
	})
}

// Verify checks an access token (httpapi.MCPTokenVerifier). The account's subject on this server is its own id.
func (s *Service) Verify(ctx context.Context, token string) (mcpauth.Claims, error) {
	var c mcpauth.Claims
	err := s.DB.Pool().QueryRow(ctx, `SELECT user_id,consent_id,client_id,expires_at FROM paperboat.agent_tokens WHERE token_hash=$1 AND kind='access' AND expires_at>now()`, credentials.Hash(token)).Scan(&c.Subject, &c.ConsentID, &c.ClientID, &c.Expiry)
	if errors.Is(err, pgx.ErrNoRows) {
		return mcpauth.Claims{}, mcpauth.ErrInvalidToken
	}
	return c, err
}

// RevokeAuthorizedApplication ends every token of an agent for a person (mcpauth.Revoker).
func (s *Service) RevokeAuthorizedApplication(ctx context.Context, subject, clientID string) error {
	return s.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		for _, query := range []string{`DELETE FROM agent_tokens WHERE user_id=$1 AND client_id=$2`, `DELETE FROM agent_consents WHERE user_id=$1 AND client_id=$2`} {
			if _, err := tx.Exec(ctx, query, subject, clientID); err != nil {
				return err
			}
		}
		return nil
	})
}
