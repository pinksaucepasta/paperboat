// Package mcpauthtest is a stand-in AuthKit for tests: an RSA signing key served as a JWKS over HTTP, and access
// tokens signed with it.
package mcpauthtest

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const KeyID = "test-key"

// Issuer serves its JWKS at URL + "/oauth2/jwks", as AuthKit does.
type Issuer struct {
	URL     string
	Key     *rsa.PrivateKey
	Fetches atomic.Int32
	// Down makes the JWKS answer 503.
	Down atomic.Bool
}

func New(t testing.TB) *Issuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer := &Issuer{Key: key}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth2/jwks" {
			http.NotFound(w, r)
			return
		}
		issuer.Fetches.Add(1)
		if issuer.Down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": KeyID, "use": "sig", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(server.Close)
	issuer.URL = server.URL
	return issuer
}

// Claims are a valid access token's claims for subject and resource; tests change them to make bad tokens.
func (i *Issuer) Claims(subject, resource string) jwt.MapClaims {
	now := time.Now()
	return jwt.MapClaims{"iss": i.URL, "sub": subject, "aud": resource, "exp": now.Add(5 * time.Minute).Unix(), "iat": now.Unix(),
		"jti": "jti-" + subject, "sid": "app_consent_" + subject, "client_id": "https://client.example.test/metadata.json", "scope": "openid profile email offline_access"}
}

// Token signs claims with the issuer's key (RS256, kid KeyID).
func (i *Issuer) Token(t testing.TB, claims jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = KeyID
	signed, err := token.SignedString(i.Key)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}
