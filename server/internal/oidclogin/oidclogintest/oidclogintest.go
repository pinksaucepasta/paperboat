// Package oidclogintest is an OIDC provider for tests.
package oidclogintest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

// Issuer is an OIDC provider: it answers any code with an ID token about claims, for the PKCE challenge and nonce of the
// last trip.
type Issuer struct {
	*httptest.Server
	key              *rsa.PrivateKey
	Claims           map[string]any
	Nonce, Challenge string
	UserInfo         string
	Info             map[string]any // what the userinfo address answers, when it is this issuer's
	Asked            func()         // runs while the provider is asked for the ID token
	KeyReads         atomic.Int64   // how often its keys were read
}

func (f *Issuer) sign(claims map[string]any) string {
	payload, _ := json.Marshal(claims)
	signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: f.key, KeyID: "k"}}, nil)
	signed, _ := signer.Sign(payload)
	raw, _ := signed.CompactSerialize()
	return raw
}

// LogoutToken says that somebody's session ended; claims are added to a right token, and a nil one is left out.
func (f *Issuer) LogoutToken(claims map[string]any) string {
	all := map[string]any{"iss": f.URL, "aud": "client", "iat": time.Now().Unix(), "exp": time.Now().Add(2 * time.Minute).Unix(), "jti": rand.Text(),
		"events": map[string]any{"http://schemas.openid.net/event/backchannel-logout": map[string]any{}}}
	for name, value := range claims {
		if all[name] = value; value == nil {
			delete(all, name)
		}
	}
	return f.sign(all)
}

// BadLogoutTokens are tokens about claims that end nothing, by what is wrong with them.
func (f *Issuer) BadLogoutTokens(t *testing.T, claims map[string]any) map[string]string {
	with := func(name string, value any) string {
		all := maps.Clone(claims)
		all[name] = value
		return f.LogoutToken(all)
	}
	stranger := New(t)
	forged := maps.Clone(claims)
	forged["iss"] = f.URL
	return map[string]string{
		"no token": "", "not a token": "a.b.c", "another key": stranger.LogoutToken(forged), "another issuer": with("iss", stranger.URL),
		"another client": with("aud", "another"), "old": with("iat", time.Now().Add(-10*time.Minute).Unix()), "from the future": with("iat", time.Now().Add(10*time.Minute).Unix()),
		"no time": with("iat", nil), "expired": with("exp", time.Now().Add(-time.Minute).Unix()), "a nonce": with("nonce", "n"), "no event": with("events", nil),
		"another event": with("events", map[string]any{"other": map[string]any{}}), "nobody": f.LogoutToken(nil),
	}
}

// New starts one on a TLS address of this machine.
func New(t *testing.T) *Issuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &Issuer{key: key}
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"userinfo_endpoint": f.UserInfo, "issuer": f.URL, "authorization_endpoint": f.URL + "/authorize", "token_endpoint": f.URL + "/token", "jwks_uri": f.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		f.KeyReads.Add(1)
		reply(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: key.Public(), KeyID: "k", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, _ *http.Request) { reply(w, f.Info) })
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if f.Asked != nil {
			f.Asked()
		}
		_ = r.ParseForm()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if base64.RawURLEncoding.EncodeToString(sum[:]) != f.Challenge {
			w.WriteHeader(http.StatusBadRequest)
			reply(w, map[string]string{"error": "invalid_grant"})
			return
		}
		claims := map[string]any{"iss": f.URL, "aud": "client", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": f.Nonce}
		for k, v := range f.Claims {
			claims[k] = v
		}
		reply(w, map[string]any{"access_token": "a", "token_type": "Bearer", "id_token": f.sign(claims)})
	})
	f.Server = httptest.NewTLSServer(mux)
	t.Cleanup(f.Close)
	return f
}
