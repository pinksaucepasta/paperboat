package signin

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/signinlinks"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
)

// fakeIssuer is an OIDC provider: it answers any code with an ID token about claims, for the PKCE challenge and nonce of the
// last trip.
type fakeIssuer struct {
	*httptest.Server
	key              *rsa.PrivateKey
	claims           map[string]any
	nonce, challenge string
}

func newIssuer(t *testing.T) *fakeIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIssuer{key: key}
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"issuer": f.URL, "authorization_endpoint": f.URL + "/authorize", "token_endpoint": f.URL + "/token", "jwks_uri": f.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: key.Public(), KeyID: "k", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge {
			w.WriteHeader(http.StatusBadRequest)
			reply(w, map[string]string{"error": "invalid_grant"})
			return
		}
		claims := map[string]any{"iss": f.URL, "aud": "client", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": f.nonce}
		for k, v := range f.claims {
			claims[k] = v
		}
		payload, _ := json.Marshal(claims)
		signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key, KeyID: "k"}}, nil)
		signed, _ := signer.Sign(payload)
		raw, _ := signed.CompactSerialize()
		reply(w, map[string]any{"access_token": "a", "token_type": "Bearer", "id_token": raw})
	})
	f.Server = httptest.NewTLSServer(mux)
	t.Cleanup(f.Close)
	return f
}

func (s *Service) provider(t *testing.T, ctx context.Context, f *fakeIssuer, trusts, registrations bool) Provider {
	t.Helper()
	s.HTTP = f.Client()
	secret := "client secret"
	p, err := s.AddProvider(ctx, "operator_test", ProviderInput{Name: "Company", Issuer: f.URL, ClientID: "client", ClientSecret: &secret, On: true, Registrations: registrations, TrustsEmail: trusts})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.RemoveProvider(context.Background(), "operator_test", p.ID) })
	if p.CallbackURL != console+"/login/provider/"+p.ID || p.AdminCallbackURL != panel+"/login/provider/"+p.ID {
		t.Fatalf("callback addresses: %+v", p)
	}
	return p
}

// trip goes to the provider and returns what comes back: the state, and the cookie of this browser.
func (s *Service) trip(t *testing.T, ctx context.Context, f *fakeIssuer, id, purpose, userID string) (state, browser string) {
	t.Helper()
	address, browser, err := s.StartProvider(ctx, id, purpose, userID)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(address)
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("state") == "" || q.Get("nonce") == "" {
		t.Fatalf("PKCE, state and nonce: %q", address)
	}
	f.challenge, f.nonce = q.Get("code_challenge"), q.Get("nonce")
	return q.Get("state"), browser
}

func TestAProviderAccountIsKnownByItsSubject(t *testing.T) {
	s, ctx := testService(t)
	f := newIssuer(t)
	p := s.provider(t, ctx, f, false, true)
	s.set(t, func(r *signinrules.Rules) { r.Registrations = signinrules.RegistrationsEveryone })

	email := address("oidc")
	f.claims = map[string]any{"sub": "subject-" + email, "email": email, "email_verified": true, "name": "Lisa"}
	state, browser := s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	if _, err := s.FinishProvider(ctx, p.ID, "code", state, "another browser", ""); err != ErrExpired {
		t.Fatalf("another browser: %v", err)
	}
	if _, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); err != ErrExpired {
		t.Fatalf("a state works once, also after a refusal: %v", err)
	}
	state, browser = s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	f.nonce = "another nonce"
	if _, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); !errors.Is(err, ErrProviderRefused) {
		t.Fatalf("another nonce: %v", err)
	}
	state, browser = s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	first, err := s.FinishProvider(ctx, p.ID, "code", state, browser, "")
	if err != nil || first.State != StateSignedIn {
		t.Fatalf("a new person: %+v %v", first, err)
	}
	// The address at the provider changed: still the same person here.
	f.claims["email"] = address("renamed")
	state, browser = s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	second, err := s.FinishProvider(ctx, p.ID, "code", state, browser, "")
	if err != nil || second.Session.UserID != first.Session.UserID {
		t.Fatalf("the same subject: %+v %v", second, err)
	}
	if err = s.Disconnect(ctx, first.Session.UserID, p.ID); err != ErrLastMethod {
		t.Fatalf("the only way in: %v", err)
	}
}

func TestTheSameAddressIsJoinedOnlyAfterThePassword(t *testing.T) {
	s, ctx := testService(t)
	f := newIssuer(t)
	p := s.provider(t, ctx, f, false, true)
	id, email := s.account(t, ctx)
	f.claims = map[string]any{"sub": "subject-" + email, "email": email, "email_verified": true}
	state, browser := s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	waiting, err := s.FinishProvider(ctx, p.ID, "code", state, browser, "")
	if err != ErrEmailTaken || waiting.Session == nil {
		t.Fatalf("%+v %v", waiting, err)
	}
	if out, err := s.PasswordSignIn(ctx, email, testPassword, waiting.Session.Token); err != nil || out.State != StateSignedIn {
		t.Fatalf("%+v %v", out, err)
	}
	state, browser = s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	if out, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); err != nil || out.Session.UserID != id {
		t.Fatalf("connected now: %+v %v", out, err)
	}
	// A trusted provider connects at once, but never an account whose own address nobody confirmed: somebody could have made
	// that account to wait for its owner.
	if _, err = s.UpdateProvider(ctx, "operator_test", p.ID, ProviderInput{Name: "Company", Issuer: f.URL, ClientID: "client", On: true, Registrations: true, TrustsEmail: true}); err != nil {
		t.Fatal(err)
	}
	_, other := s.account(t, ctx)
	f.claims = map[string]any{"sub": "subject-" + other, "email": other}
	state, browser = s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	if _, err = s.FinishProvider(ctx, p.ID, "code", state, browser, ""); err != ErrEmailTaken {
		t.Fatalf("an unconfirmed account: %v", err)
	}
	if _, err = s.Store.Pool().Exec(ctx, `UPDATE paperboat.users SET email_verified=true WHERE primary_email=$1`, other); err != nil {
		t.Fatal(err)
	}
	state, browser = s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	if out, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); err != nil || out.State != StateSignedIn {
		t.Fatalf("a confirmed account at a trusted provider: %+v %v", out, err)
	}
}

func TestAProviderMakesNoAccountsUnlessItMay(t *testing.T) {
	s, ctx := testService(t)
	f := newIssuer(t)
	p := s.provider(t, ctx, f, false, false)
	s.set(t, func(r *signinrules.Rules) { r.Registrations = signinrules.RegistrationsEveryone })
	email := address("new")
	f.claims = map[string]any{"sub": "subject-" + email, "email": email, "email_verified": "true"}
	state, browser := s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	if _, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); !errors.Is(err, auth.ErrRegistrationsOff) {
		t.Fatalf("not allowed: %v", err)
	}
	// An invitation always counts.
	if _, err := s.Invite(ctx, "operator_test", email, "", ""); err != nil {
		t.Fatal(err)
	}
	s.set(t, func(*signinrules.Rules) {})
	state, browser = s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
	if out, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); err != nil || out.State != StateSignedIn {
		t.Fatalf("invited: %+v %v", out, err)
	}
}

func TestTheAdminLinkOpensThePanelFromAnywhere(t *testing.T) {
	s, ctx := testService(t)
	id, email := s.account(t, ctx)
	link := func(reset bool) string {
		t.Helper()
		var address string
		if err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
			address, _, err = AdminLinkTx(ctx, tx, panel, email, reset)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return token(t, address)
	}
	if err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		_, err := operatorauth.GrantTx(ctx, tx, id, "admin")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.Store.Pool().Exec(context.Background(), `UPDATE paperboat.operator_accounts SET status='disabled' WHERE user_id=$1`, id)
	})
	s.set(t, func(r *signinrules.Rules) { r.AdminRanges = []string{"198.51.100.0/24"} })
	if _, err := s.Operators.Login(ctx, email, testPassword); !errors.Is(err, operatorauth.ErrAddress) {
		t.Fatalf("the password from outside: %v", err)
	}
	out, err := s.UseLink(ctx, LinkUse{Token: link(false)})
	if err != nil || out.Operator == nil || out.Session != nil || out.State != stepFactorSetup {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err = s.Operators.Authenticate(ctx, out.Operator.Token, "", false); !errors.Is(err, operatorauth.ErrInvalid) {
		t.Fatalf("not signed in before the second factor: %v", err)
	}
	enrollment, err := s.Operators.EnrollStart(ctx, out.Operator.Token, out.Operator.CSRF)
	if err != nil {
		t.Fatal(err)
	}
	code, _ := credentials.TOTPCode(enrollment.Secret, time.Now())
	if _, _, err = s.Operators.EnrollConfirm(ctx, out.Operator.Token, out.Operator.CSRF, code); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Operators.Authenticate(ctx, out.Operator.Token, "", false); err != nil {
		t.Fatalf("this session works from anywhere: %v", err)
	}
	// One account, one second factor: the console asks for it now too, and the admin cannot turn it off.
	if again, err := s.PasswordSignIn(ctx, email, testPassword, ""); err != nil || again.State != stepFactor {
		t.Fatalf("%+v %v", again, err)
	}
	if again, err := s.UseLink(ctx, LinkUse{Token: link(true)}); err != nil || again.State != stepFactorSetup {
		t.Fatalf("a lost second factor: %+v %v", again, err)
	}
	if _, err = s.UseLink(ctx, LinkUse{Token: "nothing"}); !errors.Is(err, signinlinks.ErrInvalid) {
		t.Fatal(err)
	}
}
