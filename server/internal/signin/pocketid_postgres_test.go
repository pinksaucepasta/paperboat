package signin

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
)

// pocketID is a real Pocket ID (tools/ci/job.sh starts it), driven through its API as its admin and through its pages as a person.
type pocketID struct {
	t         *testing.T
	url, key  string
	transport http.RoundTripper
}

func (p pocketID) call(client *http.Client, method, path string, in, out any) {
	p.t.Helper()
	body, _ := json.Marshal(in)
	r, err := http.NewRequestWithContext(p.t.Context(), method, p.url+path, bytes.NewReader(body))
	if err != nil {
		p.t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	if client == nil { // the admin
		client = &http.Client{Transport: p.transport, Timeout: 10 * time.Second}
		r.Header.Set("X-API-Key", p.key)
	}
	response, err := client.Do(r)
	if err != nil {
		p.t.Fatal(err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	if response.StatusCode >= 300 {
		p.t.Fatalf("%s %s: %d %s", method, path, response.StatusCode, answer)
	}
	if out != nil {
		if err = json.Unmarshal(answer, out); err != nil {
			p.t.Fatalf("%s %s: %v", method, path, err)
		}
	}
}

// person makes somebody at Pocket ID and the browser they are signed in with: with a one-time access link, as after a lost passkey.
func (p pocketID) person(email string, verified bool) *http.Client {
	p.t.Helper()
	var user struct{ ID string }
	p.call(nil, "POST", "/api/admin/users", map[string]any{"username": strings.Split(email, "@")[0], "email": email, "emailVerified": verified, "firstName": "Lisa", "lastName": "Miller", "displayName": "Lisa Miller"}, &user)
	return p.signedIn(user.ID)
}

// signedIn is a new browser with the person signed in.
func (p pocketID) signedIn(userID string) *http.Client {
	p.t.Helper()
	var link struct{ Token string }
	p.call(nil, "POST", "/api/admin/users/"+userID+"/one-time-access-token", map[string]any{"ttl": "10m"}, &link)
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Transport: p.transport, Timeout: 10 * time.Second, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	p.call(browser, "POST", "/api/one-time-access-token", map[string]any{"token": link.Token}, nil)
	return browser
}

// again is another browser of whoever is signed in in browser.
func (p pocketID) again(browser *http.Client) *http.Client {
	p.t.Helper()
	var me struct{ ID string }
	p.call(browser, "GET", "/api/users/me", nil, &me)
	return p.signedIn(me.ID)
}

// trip opens the address of a sign-in in the person's browser and brings back what Pocket ID sends to callback.
func (p pocketID) trip(s *Service, ctx context.Context, browser *http.Client, id, purpose, callback, userID string) (Outcome, error) {
	p.t.Helper()
	address, cookie, err := s.startTrip(ctx, id, purpose, userID)
	if err != nil {
		p.t.Fatal(err)
	}
	response, err := browser.Get(address)
	if err != nil {
		p.t.Fatal(err)
	}
	response.Body.Close()
	back, err := url.Parse(response.Header.Get("Location"))
	if err != nil || !strings.HasPrefix(back.String(), callback+"?") || back.Query().Get("code") == "" {
		p.t.Fatalf("Pocket ID answered %d and sends the person to %q", response.StatusCode, back)
	}
	return s.FinishProvider(ctx, id, back.Query().Get("code"), back.Query().Get("state"), cookie, userID)
}

func TestPocketID(t *testing.T) {
	issuer := os.Getenv("PAPERBOAT_TEST_POCKET_ID_URL")
	if issuer == "" {
		t.Skip("requires the Pocket ID container of tools/ci/job.sh")
	}
	s, ctx := testService(t)
	pem, err := os.ReadFile(os.Getenv("PAPERBOAT_TEST_POCKET_ID_CA"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(pem)
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}
	s.OIDC.HTTP = oidclogin.HTTPClient(transport)
	pocket := pocketID{t: t, url: issuer, key: os.Getenv("PAPERBOAT_TEST_POCKET_ID_KEY"), transport: transport}

	// Our admin names the client first: the callback addresses to enter at Pocket ID hold the provider's id.
	client := "paperboat-" + uuid.NewString()[:8]
	in := ProviderInput{Name: "Pocket ID", Issuer: issuer, ClientID: client, On: true, Registrations: true}
	secret := "the secret of this test's client"
	in.ClientSecret = &secret
	p, err := s.AddProvider(ctx, "operator_test", in)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.RemoveProvider(context.Background(), "operator_test", p.ID) })
	// Pocket ID runs in a container: it reaches this test at the machine's address there.
	signOuts := make(chan error, 20)
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	receiver := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		signOuts <- s.ProviderSignOut(ctx, p.ID, r.PostFormValue("logout_token"))
	})}
	go func() { _ = receiver.Serve(listener) }()
	t.Cleanup(func() { _ = receiver.Close() })
	signOut := fmt.Sprintf("http://host.docker.internal:%d/", listener.Addr().(*net.TCPAddr).Port)
	pocket.call(nil, "POST", "/api/admin/clients", map[string]any{"id": client, "backchannelLogoutURL": signOut, "name": "Paperboat", "callbackURLs": []string{p.CallbackURL, p.AdminCallbackURL}, "pkceEnabled": true, "skipConsent": true, "credentials": map[string]any{}}, nil)
	pocket.call(nil, "POST", "/api/admin/clients/"+client+"/secrets", map[string]any{"secret": secret}, nil)
	s.set(t, func(r *signinrules.Rules) {
		r.Registrations, r.AutomaticApproval = signinrules.RegistrationsEveryone, true
	})
	console := func(browser *http.Client) (Outcome, error) {
		t.Helper()
		return pocket.trip(s, ctx, browser, p.ID, PurposeSignIn, p.CallbackURL, "")
	}

	email := address("pocket")
	lisa := pocket.person(email, true)
	first, err := console(lisa)
	if err != nil || first.State != StateSignedIn {
		t.Fatalf("a new account: %+v %v", first, err)
	}
	var stored, name string
	var verified bool
	if err = s.Store.Pool().QueryRow(ctx, `SELECT primary_email,display_name,email_verified FROM paperboat.users WHERE id=$1`, first.Session.UserID).Scan(&stored, &name, &verified); err != nil || stored != email || name != "Lisa Miller" || !verified {
		t.Fatalf("what Pocket ID says about the person: %q %q %v %v", stored, name, verified, err)
	}
	if again, err := console(lisa); err != nil || again.Session.UserID != first.Session.UserID {
		t.Fatalf("the same person again: %+v %v", again, err)
	}

	panel := func(browser *http.Client) (Outcome, error) {
		t.Helper()
		return pocket.trip(s, ctx, browser, p.ID, PurposeAdminPanel, p.AdminCallbackURL, "")
	}
	if _, err = panel(lisa); err != ErrForbidden {
		t.Fatalf("the admin panel for somebody who is no admin: %v", err)
	}
	s.grant(t, ctx, first.Session.UserID)
	if out, err := panel(lisa); err != nil || out.Operator == nil {
		t.Fatalf("the admin panel: %+v %v", out, err)
	}

	id, taken := s.account(t, ctx)
	same := pocket.person(taken, true)
	if out, err := console(same); err != ErrEmailTaken || out.Session != nil {
		t.Fatalf("the address of an account there is: %+v %v", out, err)
	}
	if _, err = pocket.trip(s, ctx, same, p.ID, PurposeConnect, p.CallbackURL, id); err != nil {
		t.Fatal(err)
	}
	if out, err := console(same); err != nil || out.Session.UserID != id {
		t.Fatalf("connected under Account: %+v %v", out, err)
	}

	if _, err = console(pocket.person(address("unconfirmed"), false)); err != ErrEmailUnconfirmed {
		t.Fatalf("an address nobody confirmed: %v", err)
	}

	in.ClientSecret, in.Registrations = nil, false
	if _, err = s.UpdateProvider(ctx, "operator_test", p.ID, in); err != nil {
		t.Fatal(err)
	}
	if _, err = console(pocket.person(address("stranger"), true)); !errors.Is(err, auth.ErrRegistrationsOff) {
		t.Fatalf("no new accounts: %v", err)
	}
	if out, err := console(lisa); err != nil || out.Session.UserID != first.Session.UserID {
		t.Fatalf("who has an account still comes in: %+v %v", out, err)
	}

	// Lisa signs out of one browser at Pocket ID; the other one stays, and so does everybody else.
	open := func(userID string) int { // she is an admin by now, so her last sign-ins still wait for the second factor
		return s.count(t, `SELECT (SELECT count(*) FROM paperboat.sessions WHERE user_id=$1 AND revoked_at IS NULL)+(SELECT count(*) FROM paperboat.pending_sign_ins WHERE user_id=$1)`, userID)
	}
	laptop := pocket.again(lisa)
	if _, err = console(laptop); err != nil {
		t.Fatal(err)
	}
	before, others := open(first.Session.UserID), open(id)
	var sessions []struct {
		ID      string
		Current bool
	}
	pocket.call(laptop, "GET", "/api/sessions", nil, &sessions)
	ended := func(what string) {
		t.Helper()
		select {
		case err := <-signOuts:
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("%s: Pocket ID sent nothing", what)
		}
	}
	for _, session := range sessions {
		if session.Current {
			pocket.call(laptop, "DELETE", "/api/sessions/"+session.ID, nil, nil)
		}
	}
	ended("one browser")
	if now := open(first.Session.UserID); now != before-1 {
		t.Fatalf("one browser signed out at Pocket ID: %d sessions, before %d; %+v", now, before, sessions)
	}
	var me struct{ ID string }
	pocket.call(lisa, "GET", "/api/users/me", nil, &me)
	pocket.call(nil, "DELETE", "/api/admin/users/"+me.ID+"/sessions", nil, nil)
	for deadline := time.Now().Add(30 * time.Second); open(first.Session.UserID) > 0; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("signed out everywhere at Pocket ID: %d sessions left", open(first.Session.UserID))
		}
	}
	if s.count(t, `SELECT count(*) FROM paperboat.operator_sessions o JOIN paperboat.operator_accounts a ON a.id=o.operator_id WHERE a.user_id=$1 AND o.revoked_at IS NULL`, first.Session.UserID) != 0 {
		t.Fatal("the admin panel stayed open")
	}
	if open(id) != others {
		t.Fatal("somebody else was signed out")
	}
}
