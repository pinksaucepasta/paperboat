package mcpauth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth/mcpauthtest"
)

const resource = "https://api.example.test/v1/mcp"

func TestVerifierAcceptsOnlyTokensForThisResource(t *testing.T) {
	issuer := mcpauthtest.New(t)
	verifier := NewVerifier(issuer.URL+"/", resource, nil)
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
		if _, err := verifier.Verify(ctx, issuer.Token(t, c)); !errors.Is(err, ErrInvalidToken) {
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
		if _, err := verifier.Verify(ctx, token); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("%s: Verify = %v, want ErrInvalidToken", name, err)
		}
	}
}

// fakeClock is the verifier's clock; background refreshes read it too, so it is atomic.
type fakeClock struct{ at atomic.Int64 }

func newFakeClock(v *Verifier) *fakeClock {
	c := &fakeClock{}
	c.at.Store(time.Now().UnixNano())
	v.now = c.now
	return c
}

func (c *fakeClock) now() time.Time          { return time.Unix(0, c.at.Load()) }
func (c *fakeClock) advance(d time.Duration) { c.at.Add(int64(d)) }
func (c *fakeClock) token(t *testing.T, issuer *mcpauthtest.Issuer) string {
	t.Helper()
	claims := issuer.Claims("user_a", resource)
	claims["iat"], claims["exp"] = c.now().Unix(), c.now().Add(5*time.Minute).Unix()
	return issuer.Token(t, claims)
}

func TestVerifierAcceptsRotatedKeyWithinCooldown(t *testing.T) {
	issuer := mcpauthtest.New(t)
	verifier := NewVerifier(issuer.URL, resource, nil)
	clock := newFakeClock(verifier)
	ctx := context.Background()
	if _, err := verifier.Verify(ctx, clock.token(t, issuer)); err != nil {
		t.Fatal(err)
	}
	issuer.Rotate(t, "rotated")
	rotated := clock.token(t, issuer)
	// Right after a read the new key is refused without another read...
	if _, err := verifier.Verify(ctx, rotated); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("rotated key within cooldown: %v, want ErrInvalidToken", err)
	}
	if got := issuer.Fetches.Load(); got != 1 {
		t.Fatalf("JWKS read %d times within the cooldown, want 1", got)
	}
	// ...and accepted once the cooldown has passed.
	clock.advance(fetchCooldown)
	if _, err := verifier.Verify(ctx, rotated); err != nil {
		t.Fatalf("rotated key after %v: %v", fetchCooldown, err)
	}
}

func TestVerifierBoundsReadsForMadeUpKeyIDs(t *testing.T) {
	issuer := mcpauthtest.New(t)
	verifier := NewVerifier(issuer.URL, resource, nil)
	clock := newFakeClock(verifier)
	ctx := context.Background()
	if _, err := verifier.Verify(ctx, clock.token(t, issuer)); err != nil {
		t.Fatal(err)
	}
	// 600 tokens with made-up key IDs spread over one minute.
	for i := range 600 {
		forged := jwt.NewWithClaims(jwt.SigningMethodRS256, issuer.Claims("user_a", resource))
		forged.Header["kid"] = fmt.Sprintf("made-up-%d", i)
		token, _ := forged.SignedString(issuer.Key)
		if _, err := verifier.Verify(ctx, token); !errors.Is(err, ErrInvalidToken) {
			t.Fatalf("made-up key ID: %v, want ErrInvalidToken", err)
		}
		clock.advance(100 * time.Millisecond)
	}
	if got, limit := issuer.Fetches.Load(), int32(1+time.Minute/fetchCooldown); got > limit {
		t.Fatalf("JWKS read %d times in a minute of made-up key IDs, want at most %d", got, limit)
	}
}

func TestVerifierStopsTrustingRemovedKey(t *testing.T) {
	issuer := mcpauthtest.New(t)
	verifier := NewVerifier(issuer.URL, resource, nil)
	clock := newFakeClock(verifier)
	ctx := context.Background()
	if _, err := verifier.Verify(ctx, clock.token(t, issuer)); err != nil {
		t.Fatal(err)
	}
	clock.advance(keyRefreshAge)
	removed := clock.token(t, issuer) // signed with the old key, still valid by its own claims
	issuer.Rotate(t, "rotated")
	// The removed key answers once more while a background read replaces it, then is refused.
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err := verifier.Verify(ctx, removed)
		if errors.Is(err, ErrInvalidToken) {
			break
		}
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("removed key %v after its last read: %v, want ErrInvalidToken", keyRefreshAge, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := issuer.Fetches.Load(); got != 2 {
		t.Fatalf("JWKS read %d times, want 2", got)
	}
}

func TestVerifierKeepsHeldKeysWhileAuthKitIsDown(t *testing.T) {
	issuer := mcpauthtest.New(t)
	verifier := NewVerifier(issuer.URL, resource, nil)
	clock := newFakeClock(verifier)
	ctx := context.Background()
	if _, err := verifier.Verify(ctx, clock.token(t, issuer)); err != nil {
		t.Fatal(err)
	}
	issuer.Down.Store(true)
	for _, step := range []time.Duration{keyRefreshAge, 10 * time.Minute, 30 * time.Minute, keyHoldLimit - time.Second - keyRefreshAge - 40*time.Minute} {
		clock.advance(step)
		if _, err := verifier.Verify(ctx, clock.token(t, issuer)); err != nil {
			t.Fatalf("held key with AuthKit down: %v", err)
		}
	}
	clock.advance(time.Second)
	if _, err := verifier.Verify(ctx, clock.token(t, issuer)); !errors.Is(err, ErrKeysUnavailable) {
		t.Fatalf("held key past %v with AuthKit down: %v, want ErrKeysUnavailable", keyHoldLimit, err)
	}
	issuer.Down.Store(false)
	clock.advance(fetchCooldown)
	if _, err := verifier.Verify(ctx, clock.token(t, issuer)); err != nil {
		t.Fatalf("after AuthKit is back: %v", err)
	}
}

func TestVerifierReportsUnavailableKeys(t *testing.T) {
	issuer := mcpauthtest.New(t)
	issuer.Down.Store(true)
	verifier := NewVerifier(issuer.URL, resource, nil)
	for range 3 {
		if _, err := verifier.Verify(context.Background(), issuer.Token(t, issuer.Claims("user_a", resource))); !errors.Is(err, ErrKeysUnavailable) {
			t.Fatalf("Verify with AuthKit down = %v, want ErrKeysUnavailable", err)
		}
	}
	if got := issuer.Fetches.Load(); got != 1 {
		t.Fatalf("JWKS read %d times while down, want 1 per cooldown", got)
	}
}
