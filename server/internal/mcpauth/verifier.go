// Package mcpauth is the resource-server side of the hosted MCP endpoint's OAuth (MCP authorization spec
// 2026-07-28): WorkOS AuthKit is the authorization server and issues RS256 JWT access tokens for the endpoint;
// this package checks them (signature against AuthKit's JWKS, issuer, exact audience, expiry), maps the WorkOS
// subject to a Paperboat account and keeps each authorization's age and revocation in the database.
//
// Prior art: WorkOS "AuthKit for MCP" token verification (https://workos.com/docs/authkit/mcp, jose jwtVerify against
// <authkit domain>/oauth2/jwks, issuer + audience, reject sub_profile=ai_agent); the go-sdk's auth.RequireBearerToken
// (github.com/modelcontextprotocol/go-sdk/auth/auth.go) for the 401 challenge; NetBird's MCP-only tokens accepted on
// /api/mcp alone (netbird management/internals/modules/mcpapi/README.md).
package mcpauth

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

// ErrInvalidToken is a token this endpoint does not accept: malformed, badly signed, for another audience or issuer,
// expired, or not an access token for a person. The client gets 401 and signs in again.
var ErrInvalidToken = errors.New("the access token is not valid for this MCP server")

// ErrKeysUnavailable means AuthKit's signing keys could not be read, so no token can be checked now.
var ErrKeysUnavailable = errors.New("the MCP authorization server's signing keys are unavailable")

const (
	maxTokenBytes    = 8 << 10
	maxJWKSBytes     = 256 << 10
	keyRefetchPeriod = time.Minute
	clockLeeway      = 30 * time.Second
	minRSABits       = 2048
)

// Claims are the checked parts of an AuthKit access token.
type Claims struct {
	// Subject is the WorkOS user ID.
	Subject string
	// ConsentID (sid) names the user's authorization of this client; it stays the same across refreshes.
	ConsentID string
	ClientID  string
	Scopes    []string
	Expiry    time.Time
}

type tokenClaims struct {
	jwt.RegisteredClaims
	SID        string `json:"sid"`
	ClientID   string `json:"client_id"`
	Scope      string `json:"scope"`
	SubProfile string `json:"sub_profile"`
}

// Verifier checks AuthKit access tokens for one MCP resource.
type Verifier struct {
	issuer   string
	resource string
	jwksURL  string
	client   *http.Client
	now      func() time.Time

	// fetchMu serializes JWKS fetches; mu guards the fields below and is never held across a fetch, so tokens
	// signed with a known key never wait for one.
	fetchMu   sync.Mutex
	mu        sync.Mutex
	keys      map[string]*rsa.PublicKey
	fetchedAt time.Time
	failing   bool
}

// NewVerifier returns a verifier for tokens AuthKit (issuer, https://<authkit domain>) issued for resource, the
// endpoint's canonical URL. client nil uses the instrumented provider client.
func NewVerifier(issuer, resource string, client *http.Client) *Verifier {
	issuer = strings.TrimRight(strings.TrimSpace(issuer), "/")
	if client == nil {
		client = serverdiagnostics.DefaultProviderClient("workos")
	}
	return &Verifier{issuer: issuer, resource: resource, jwksURL: issuer + "/oauth2/jwks", client: client, now: time.Now}
}

// Verify checks token and returns its claims, ErrInvalidToken, or ErrKeysUnavailable.
func (v *Verifier) Verify(ctx context.Context, token string) (Claims, error) {
	return v.VerifyFor(ctx, token, v.resource)
}

// VerifyFor is Verify for another resource of the same issuer: a published MCP server's own HTTPS address
// (the MCP gateway, browseraccess). The token's audience must be exactly resource.
func (v *Verifier) VerifyFor(ctx context.Context, token, resource string) (Claims, error) {
	if resource == "" || len(token) > maxTokenBytes {
		return Claims{}, ErrInvalidToken
	}
	var parsed tokenClaims
	_, err := jwt.ParseWithClaims(token, &parsed, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		return v.key(ctx, kid)
	},
		jwt.WithValidMethods([]string{"RS256"}),
		jwt.WithIssuer(v.issuer),
		jwt.WithAudience(resource),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithLeeway(clockLeeway),
		jwt.WithTimeFunc(v.now),
	)
	if errors.Is(err, ErrKeysUnavailable) {
		return Claims{}, ErrKeysUnavailable
	}
	if err != nil {
		return Claims{}, ErrInvalidToken
	}
	// The token must be for this endpoint alone: a token that names several audiences could be replayed here by
	// any of them (MCP spec: the server MUST NOT accept tokens issued for other resources).
	if len(parsed.Audience) != 1 || parsed.Audience[0] != resource {
		return Claims{}, ErrInvalidToken
	}
	// Agent-registration tokens share the issuer; only a person's tokens act for an account (WorkOS AuthKit for MCP).
	if parsed.SubProfile == "ai_agent" || parsed.Subject == "" || parsed.SID == "" || parsed.ClientID == "" {
		return Claims{}, ErrInvalidToken
	}
	return Claims{Subject: parsed.Subject, ConsentID: parsed.SID, ClientID: parsed.ClientID, Scopes: strings.Fields(parsed.Scope), Expiry: parsed.ExpiresAt.Time}, nil
}

// Issuer is the authorization server agents sign in with (protected resource metadata names it).
func (v *Verifier) Issuer() string { return v.issuer }

// key returns the signing key kid names, reading AuthKit's JWKS when the key is unknown (a rotation), at most once
// per keyRefetchPeriod so a flood of tokens with made-up key IDs cannot make this server hammer AuthKit.
func (v *Verifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	if key, ok, err := v.cachedKey(kid); ok || err != nil {
		return key, err
	}
	v.fetchMu.Lock()
	defer v.fetchMu.Unlock()
	if key, ok, err := v.cachedKey(kid); ok || err != nil { // another request fetched while this one waited
		return key, err
	}
	keys, err := v.fetchKeys(ctx)
	if err != nil && ctx.Err() != nil {
		return nil, ErrKeysUnavailable // the caller went away; neither a fetch nor an AuthKit failure to count
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.fetchedAt = v.now()
	if err != nil {
		// One report per run of failures (route_health.go's rule): the next report needs a successful fetch first.
		if !v.failing {
			v.failing = true
			supportreport.CaptureFromContext(ctx, "paperboat-server", "mcp_auth", "jwks_fetch", "mcp_jwks_unavailable", err)
		}
		if v.keys == nil {
			return nil, ErrKeysUnavailable
		}
		return nil, ErrInvalidToken
	}
	v.failing = false
	v.keys = keys
	if key, ok := keys[kid]; ok {
		return key, nil
	}
	return nil, ErrInvalidToken
}

// cachedKey answers from the cached keys: the key, or a refusal when the keys were read too recently to read again,
// or neither when a fetch is due.
func (v *Verifier) cachedKey(kid string) (*rsa.PublicKey, bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if key, ok := v.keys[kid]; ok {
		return key, true, nil
	}
	if !v.fetchedAt.IsZero() && v.now().Sub(v.fetchedAt) < keyRefetchPeriod {
		if v.keys == nil {
			return nil, false, ErrKeysUnavailable
		}
		return nil, false, ErrInvalidToken
	}
	return nil, false, nil
}

func (v *Verifier) fetchKeys(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.jwksURL, nil)
	if err != nil {
		return nil, err
	}
	client := *v.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("read the MCP authorization server's JWKS: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the MCP authorization server's JWKS answered HTTP %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxJWKSBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read the MCP authorization server's JWKS: %w", err)
	}
	if len(body) > maxJWKSBytes {
		return nil, errors.New("the MCP authorization server's JWKS is too large")
	}
	return parseJWKS(body)
}

// parseJWKS keeps the RS256 signing keys of a JWKS document. Keys of other types or uses are skipped; a document
// with no usable key is an error.
func parseJWKS(body []byte) (map[string]*rsa.PublicKey, error) {
	var doc struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			Use string `json:"use"`
			Alg string `json:"alg"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("the MCP authorization server's JWKS is not JSON: %w", err)
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range doc.Keys {
		if k.Kty != "RSA" || k.Use != "" && k.Use != "sig" || k.Alg != "" && k.Alg != "RS256" {
			continue
		}
		n, errN := base64.RawURLEncoding.DecodeString(k.N)
		e, errE := base64.RawURLEncoding.DecodeString(k.E)
		if errN != nil || errE != nil || len(e) == 0 || len(e) > 4 {
			continue
		}
		key := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
		if key.N.BitLen() < minRSABits || key.E < 3 || key.E%2 == 0 {
			continue
		}
		keys[k.Kid] = key
	}
	if len(keys) == 0 {
		return nil, errors.New("the MCP authorization server's JWKS has no RS256 signing key")
	}
	return keys, nil
}
