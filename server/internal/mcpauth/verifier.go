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
	maxTokenBytes = 8 << 10
	maxJWKSBytes  = 256 << 10
	// fetchCooldown is the least time between two JWKS reads, whoever asks: a token with an unknown key ID waits at
	// most this long for a rotated key, and made-up key IDs cost AuthKit at most 12 reads a minute.
	fetchCooldown = 5 * time.Second
	// keyRefreshAge is when held keys are read again (in the background), so a key AuthKit removed stops being trusted.
	keyRefreshAge = 5 * time.Minute
	// keyHoldLimit is how long held keys stay trusted after their last successful read while AuthKit is unreachable.
	keyHoldLimit = time.Hour
	clockLeeway  = 30 * time.Second
	minRSABits   = 2048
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

	// fetchMu serializes JWKS reads; mu guards the fields below and is never held across a read, so tokens signed
	// with a held key never wait for one.
	fetchMu     sync.Mutex
	mu          sync.Mutex
	keys        map[string]*rsa.PublicKey
	fetchedAt   time.Time // last successful read
	attemptedAt time.Time // last read started, whatever its outcome
	failing     bool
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
	if len(token) > maxTokenBytes {
		return Claims{}, ErrInvalidToken
	}
	var parsed tokenClaims
	_, err := jwt.ParseWithClaims(token, &parsed, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		return v.key(ctx, kid)
	},
		jwt.WithValidMethods([]string{"RS256"}),
		jwt.WithIssuer(v.issuer),
		jwt.WithAudience(v.resource),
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
	if len(parsed.Audience) != 1 || parsed.Audience[0] != v.resource {
		return Claims{}, ErrInvalidToken
	}
	// Agent-registration tokens share the issuer; only a person's tokens act for an account (WorkOS AuthKit for MCP).
	if parsed.SubProfile == "ai_agent" || parsed.Subject == "" || parsed.SID == "" || parsed.ClientID == "" {
		return Claims{}, ErrInvalidToken
	}
	return Claims{Subject: parsed.Subject, ConsentID: parsed.SID, ClientID: parsed.ClientID, Scopes: strings.Fields(parsed.Scope), Expiry: parsed.ExpiresAt.Time}, nil
}

// key returns the signing key kid names. Held keys answer at once and are refreshed in the background once stale;
// an unknown key ID (a rotation) reads AuthKit's JWKS again, one read at a time and at most once per fetchCooldown,
// so a flood of made-up key IDs cannot make this server hammer AuthKit.
func (v *Verifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	if key, _, refreshDue := v.heldKey(kid); key != nil {
		if refreshDue && v.fetchMu.TryLock() {
			go func() {
				defer v.fetchMu.Unlock()
				v.refresh(context.WithoutCancel(ctx))
			}()
		}
		return key, nil
	}
	v.fetchMu.Lock()
	if key, _, _ := v.heldKey(kid); key == nil { // another request may have read the keys while this one waited
		v.refresh(ctx)
	}
	v.fetchMu.Unlock()
	key, held, _ := v.heldKey(kid)
	switch {
	case key != nil:
		return key, nil
	case held:
		return nil, ErrInvalidToken
	default:
		return nil, ErrKeysUnavailable
	}
}

// heldKey returns kid's key from keys read less than keyHoldLimit ago, whether any such keys are held, and whether a
// background refresh is due.
func (v *Verifier) heldKey(kid string) (key *rsa.PublicKey, held, refreshDue bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	age := now.Sub(v.fetchedAt)
	if v.keys == nil || age >= keyHoldLimit {
		return nil, false, false
	}
	return v.keys[kid], true, age >= keyRefreshAge && now.Sub(v.attemptedAt) >= fetchCooldown
}

// refresh reads the JWKS unless a read started less than fetchCooldown ago. The caller holds fetchMu.
func (v *Verifier) refresh(ctx context.Context) {
	v.mu.Lock()
	if v.now().Sub(v.attemptedAt) < fetchCooldown {
		v.mu.Unlock()
		return
	}
	// Counted before the read, so callers that hang up mid-read cannot skip the cooldown.
	v.attemptedAt = v.now()
	v.mu.Unlock()
	keys, err := v.fetchKeys(ctx)
	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil {
		// One report per run of failures (route_health.go's rule): the next report needs a successful read first. A
		// caller that went away is not an AuthKit failure.
		if ctx.Err() == nil && !v.failing {
			v.failing = true
			supportreport.CaptureFromContext(ctx, "paperboat-server", "mcp_auth", "jwks_fetch", "mcp_jwks_unavailable", err)
		}
		return
	}
	v.failing = false
	v.keys, v.fetchedAt = keys, v.now()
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
		if k.Kid == "" || k.Kty != "RSA" || k.Use != "" && k.Use != "sig" || k.Alg != "" && k.Alg != "RS256" {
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
