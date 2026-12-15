package mcpauth_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth/mcpauthtest"
)

const resource = "https://api.example.test/v1/mcp"

func TestVerifierAcceptsOnlyTokensForThisResource(t *testing.T) {
	issuer := mcpauthtest.New(t)
	verifier := mcpauth.NewVerifier(issuer.URL+"/", resource, nil)
	ctx := context.Background()

	claims, err := verifier.Verify(ctx, issuer.Token(t, issuer.Claims("user_a", resource)))
	if err != nil || claims.Subject != "user_a" || claims.ConsentID != "app_consent_user_a" || claims.ClientID == "" || len(claims.Scopes) != 4 {
		t.Fatalf("valid token = %+v, %v", claims, err)
	}

	bad := map[string]func(jwt.MapClaims){
		"wrong audience":     func(c jwt.MapClaims) { c["aud"] = "https://api.example.test/v1/other" },
		"several audiences":  func(c jwt.MapClaims) { c["aud"] = []string{resource, "https://other.example.test/mcp"} },
		"environment client": func(c jwt.MapClaims) { c["aud"] = "client_123" },
		"no audience":        func(c jwt.MapClaims) { delete(c, "aud") },
		"wrong issuer":       func(c jwt.MapClaims) { c["iss"] = "https://other.authkit.example.test" },
		"expired":            func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Hour).Unix() },
		"no expiry":          func(c jwt.MapClaims) { delete(c, "exp") },
		"issued in future":   func(c jwt.MapClaims) { c["iat"] = time.Now().Add(time.Hour).Unix() },
		"agent token":        func(c jwt.MapClaims) { c["sub_profile"] = "ai_agent" },
		"no consent":         func(c jwt.MapClaims) { delete(c, "sid") },
		"no client":          func(c jwt.MapClaims) { delete(c, "client_id") },
		"no subject":         func(c jwt.MapClaims) { delete(c, "sub") },
	}
	for name, change := range bad {
		c := issuer.Claims("user_a", resource)
		change(c)
		if _, err := verifier.Verify(ctx, issuer.Token(t, c)); !errors.Is(err, mcpauth.ErrInvalidToken) {
			t.Errorf("%s: Verify = %v, want ErrInvalidToken", name, err)
		}
	}

	// A token signed with a shared secret (alg confusion) or with no signature is refused.
	hs := jwt.NewWithClaims(jwt.SigningMethodHS256, issuer.Claims("user_a", resource))
	hs.Header["kid"] = mcpauthtest.KeyID
	hsToken, _ := hs.SignedString([]byte("not-a-key"))
	none := jwt.NewWithClaims(jwt.SigningMethodNone, issuer.Claims("user_a", resource))
	noneToken, _ := none.SignedString(jwt.UnsafeAllowNoneSignatureType)
	for name, token := range map[string]string{"hs256": hsToken, "none": noneToken, "garbage": "not.a.jwt", "oversized": strings.Repeat("a", 9000)} {
		if _, err := verifier.Verify(ctx, token); !errors.Is(err, mcpauth.ErrInvalidToken) {
			t.Errorf("%s: Verify = %v, want ErrInvalidToken", name, err)
		}
	}
}

func TestVerifierRefetchesKeysAtMostOncePerMinute(t *testing.T) {
	issuer := mcpauthtest.New(t)
	verifier := mcpauth.NewVerifier(issuer.URL, resource, nil)
	ctx := context.Background()
	if _, err := verifier.Verify(ctx, issuer.Token(t, issuer.Claims("user_a", resource))); err != nil {
		t.Fatal(err)
	}
	unknown := jwt.NewWithClaims(jwt.SigningMethodRS256, issuer.Claims("user_a", resource))
	unknown.Header["kid"] = "rotated-away"
	token, _ := unknown.SignedString(issuer.Key)
	for range 5 {
		if _, err := verifier.Verify(ctx, token); !errors.Is(err, mcpauth.ErrInvalidToken) {
			t.Fatalf("unknown key: %v", err)
		}
	}
	if got := issuer.Fetches.Load(); got != 1 {
		t.Fatalf("JWKS fetched %d times, want 1 (unknown key IDs must not refetch within a minute)", got)
	}
}

func TestVerifierReportsUnavailableKeys(t *testing.T) {
	issuer := mcpauthtest.New(t)
	issuer.Down.Store(true)
	verifier := mcpauth.NewVerifier(issuer.URL, resource, nil)
	for range 3 {
		if _, err := verifier.Verify(context.Background(), issuer.Token(t, issuer.Claims("user_a", resource))); !errors.Is(err, mcpauth.ErrKeysUnavailable) {
			t.Fatalf("Verify with AuthKit down = %v, want ErrKeysUnavailable", err)
		}
	}
	if got := issuer.Fetches.Load(); got != 1 {
		t.Fatalf("JWKS fetched %d times while down, want 1 per minute", got)
	}
}

// A published MCP server's token (the MCP gateway) is checked against that server's address, never the hosted
// endpoint's, and a token for the hosted endpoint or another server is refused there.
func TestVerifyForChecksTheGivenResource(t *testing.T) {
	issuer := mcpauthtest.New(t)
	verifier := mcpauth.NewVerifier(issuer.URL, resource, nil)
	ctx := context.Background()
	gateway := "https://mcp-1.example.test/mcp"
	if claims, err := verifier.VerifyFor(ctx, issuer.Token(t, issuer.Claims("user_a", gateway)), gateway); err != nil || claims.Subject != "user_a" {
		t.Fatalf("gateway token = %+v, %v", claims, err)
	}
	for name, audience := range map[string]string{"hosted endpoint": resource, "other server": "https://mcp-2.example.test/mcp"} {
		if _, err := verifier.VerifyFor(ctx, issuer.Token(t, issuer.Claims("user_a", audience)), gateway); !errors.Is(err, mcpauth.ErrInvalidToken) {
			t.Errorf("%s token at the gateway: %v, want ErrInvalidToken", name, err)
		}
	}
	if _, err := verifier.VerifyFor(ctx, issuer.Token(t, issuer.Claims("user_a", gateway)), ""); !errors.Is(err, mcpauth.ErrInvalidToken) {
		t.Errorf("empty resource accepted: %v", err)
	}
	if verifier.Issuer() != issuer.URL {
		t.Errorf("Issuer() = %q, want %q", verifier.Issuer(), issuer.URL)
	}
}
