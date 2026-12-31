package signin

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin/oidclogintest"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
)

func (s *Service) signedIn(t *testing.T, out Outcome) bool {
	t.Helper()
	return s.count(t, `SELECT count(*) FROM paperboat.sessions WHERE id=$1 AND revoked_at IS NULL`, out.Session.ID) == 1
}

func TestAProviderEndsTheSessionsItBegan(t *testing.T) {
	s, ctx := testService(t)
	f := oidclogintest.New(t)
	p := s.provider(t, ctx, f, false, true)
	s.set(t, func(r *signinrules.Rules) {
		r.Registrations, r.AutomaticApproval = signinrules.RegistrationsEveryone, true
	})

	come := func(claims map[string]any, purpose string) Outcome {
		t.Helper()
		f.Claims = claims
		state, browser := s.trip(t, ctx, f, p.ID, purpose, "")
		out, err := s.FinishProvider(ctx, p.ID, "code", state, browser, "")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	who := func(email, sid string) map[string]any {
		claims := map[string]any{"sub": "subject-" + email, "email": email, "email_verified": true, "name": "Lisa"}
		if sid != "" {
			claims["sid"] = sid
		}
		return claims
	}
	// Lisa has a password too, and signed in with it once.
	lisa, email := s.account(t, ctx)
	if _, err := s.Store.Pool().Exec(ctx, `INSERT INTO paperboat.user_identities(user_id,provider,provider_subject,email) VALUES($1,$2,$3,$4)`, lisa, "oidc:"+p.ID, "subject-"+email, email); err != nil {
		t.Fatal(err)
	}
	password, err := s.PasswordSignIn(ctx, email, testPassword)
	if err != nil || password.State != StateSignedIn {
		t.Fatalf("%+v %v", password, err)
	}
	other := address("other")
	laptop, phone, unnamed, somebody := come(who(email, "laptop"), PurposeSignIn), come(who(email, "phone"), PurposeSignIn), come(who(email, ""), PurposeSignIn), come(who(other, "else"), PurposeSignIn)
	s.agent(t, ctx, lisa)

	for what, token := range f.BadLogoutTokens(t, map[string]any{"sub": "subject-" + email}) {
		if err := s.ProviderSignOut(ctx, p.ID, token); !errors.Is(err, oidclogin.ErrLogoutToken) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if err := s.ProviderSignOut(ctx, "0000000000000000", f.LogoutToken(map[string]any{"sub": "subject-" + email})); !errors.Is(err, oidclogin.ErrLogoutToken) {
		t.Errorf("a provider nobody has: %v", err)
	}
	is := func(what string, claims map[string]any, want ...bool) {
		t.Helper()
		if claims != nil {
			if err := s.ProviderSignOut(ctx, p.ID, f.LogoutToken(claims)); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
		}
		for i, out := range []Outcome{laptop, phone, unnamed, somebody, password} {
			if got := s.signedIn(t, out); got != want[i] {
				t.Errorf("%s: session %d (laptop, phone, unnamed, somebody, password) open: %v, want %v", what, i, got, want[i])
			}
		}
	}
	is("bad tokens", nil, true, true, true, true, true)
	is("somebody unknown", map[string]any{"sub": "nobody", "sid": "nothing"}, true, true, true, true, true)
	is("a session alone", map[string]any{"sid": "laptop"}, false, true, true, true, true)
	// Lisa disconnects the provider: what it began is still its to end.
	if err := s.Disconnect(ctx, lisa, p.ID); err != nil {
		t.Fatal(err)
	}
	is("a session of the person", map[string]any{"sub": "subject-" + email, "sid": "laptop"}, false, true, false, true, true) // unnamed may be it
	is("the person", map[string]any{"sub": "subject-" + email}, false, false, false, true, true)
	if n := s.count(t, `SELECT count(*) FROM paperboat.audit_events WHERE event_type='user.signed_out_by_provider' AND resource_id=$1`, lisa); n != 3 {
		t.Errorf("%d audit lines, want one for each token that ended something", n)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.agent_tokens WHERE user_id=$1`, lisa); n == 0 {
		t.Error("an AI agent's connection ended")
	}
}

func TestAProviderEndsTheAdminPanelAndAnUnfinishedSignIn(t *testing.T) {
	s, ctx := testService(t)
	f := oidclogintest.New(t)
	p := s.provider(t, ctx, f, false, true)
	id, _ := s.admin(t, ctx)
	if _, err := s.Store.Pool().Exec(ctx, `INSERT INTO paperboat.user_identities(user_id,provider,provider_subject,email) VALUES($1,$2,$3,'a@example.test')`, id, "oidc:"+p.ID, "admin-"+id); err != nil {
		t.Fatal(err)
	}
	f.Claims = map[string]any{"sub": "admin-" + id, "sid": "one", "email": "a@example.test", "email_verified": true}
	for _, purpose := range []string{PurposeAdminPanel, PurposeSignIn} { // an admin needs a second factor in the console too
		state, browser := s.trip(t, ctx, f, p.ID, purpose, "")
		if _, err := s.FinishProvider(ctx, p.ID, "code", state, browser, ""); err != nil {
			t.Fatal(err)
		}
	}
	open := func() int {
		return s.count(t, `SELECT (SELECT count(*) FROM paperboat.operator_sessions o JOIN paperboat.operator_accounts a ON a.id=o.operator_id WHERE a.user_id=$1 AND o.revoked_at IS NULL)
 +(SELECT count(*) FROM paperboat.pending_sign_ins WHERE user_id=$1)`, id)
	}
	if open() != 2 {
		t.Fatalf("%d open, want the panel and the unfinished sign-in", open())
	}
	if err := s.ProviderSignOut(ctx, p.ID, f.LogoutToken(map[string]any{"sid": "two"})); err != nil || open() != 2 {
		t.Fatalf("another session: %d open, %v", open(), err)
	}
	if err := s.ProviderSignOut(ctx, p.ID, f.LogoutToken(map[string]any{"sid": "one"})); err != nil || open() != 0 {
		t.Fatalf("%d open, %v", open(), err)
	}
}

func TestBadLogoutTokensReadTheKeysOnlySoOften(t *testing.T) {
	f := oidclogintest.New(t)
	c := &oidclogin.Client{HTTP: f.Client()}
	at := oidclogin.Provider{Issuer: f.URL, ClientID: "client"}
	right := func() error {
		_, err := c.VerifyLogout(context.Background(), at, f.LogoutToken(map[string]any{"sub": "a"}))
		return err
	}
	if err := right(); err != nil {
		t.Fatal(err)
	}
	forged := oidclogintest.New(t).LogoutToken(map[string]any{"iss": f.URL, "sub": "a"})
	for range 100 {
		if _, err := c.VerifyLogout(context.Background(), at, forged); !errors.Is(err, oidclogin.ErrLogoutToken) && !errors.Is(err, oidclogin.ErrUnreachable) {
			t.Fatal(err)
		}
	}
	if n := f.KeyReads.Load(); n > 12 {
		t.Fatalf("a stranger made us read the keys %d times", n)
	}
	if err := right(); err != nil {
		t.Fatalf("a right token in between: %v", err)
	}
}

func TestAProviderThatDoesNotAnswerIsNoBadToken(t *testing.T) {
	f := oidclogintest.New(t)
	at := oidclogin.Provider{Issuer: f.URL, ClientID: "client"}
	token := f.LogoutToken(map[string]any{"sub": "a"})
	for _, down := range []string{"/.well-known/openid-configuration", "/keys"} {
		client := *f.Client()
		client.Transport = without{client.Transport, down}
		_, err := (&oidclogin.Client{HTTP: &client}).VerifyLogout(context.Background(), at, token)
		if !errors.Is(err, oidclogin.ErrUnreachable) || errors.Is(err, oidclogin.ErrLogoutToken) {
			t.Errorf("without %s: %v", down, err)
		}
	}
}

// without does not reach path.
type without struct {
	http.RoundTripper
	path string
}

func (w without) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == w.path {
		return nil, errors.New("no route to host")
	}
	return w.RoundTripper.RoundTrip(r)
}

func TestASignOutFindsItsSessionsByIndex(t *testing.T) {
	s, ctx := testService(t)
	err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan=off`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `EXPLAIN SELECT 1 FROM sessions WHERE revoked_at IS NULL AND `+startedBySQL, "a:b:", "", true)
		if err != nil {
			return err
		}
		plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if text := strings.Join(plan, "\n"); err == nil && (!strings.Contains(text, "sessions_method") || !strings.Contains(text, "Index Cond")) {
			t.Errorf("not by the index:\n%s", text)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
