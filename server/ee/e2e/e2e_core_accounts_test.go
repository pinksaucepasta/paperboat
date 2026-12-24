package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/app"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/signin"
)

// e2eAccounts are the people of the run on the core: the server's admin, who also makes the team, and the person they
// invite. The server writes them to PAPERBOAT_E2E_DIR/accounts.json for the test that drives it.
type e2eAccounts struct{ Owner, Member, Operator e2eLogin }

type e2eLogin struct{ ID, Session, CSRF string }

// e2eAdminOrigin is where the admin panel of the core run would be: the Origin its requests carry.
const e2eAdminOrigin = "https://admin.example.test"

// e2eBrowser keeps the cookies of one page's sign-in, as a browser does.
type e2eBrowser struct {
	t            *testing.T
	api, origin  string
	cookies      map[string]string
	operatorCSRF string
}

func (b *e2eBrowser) call(method, path string, body map[string]any) map[string]any {
	b.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		b.t.Fatal(err)
	}
	var response *http.Response
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(time.Second) {
		request, err := http.NewRequest(method, b.api+path, bytes.NewReader(raw))
		if err != nil {
			b.t.Fatal(err)
		}
		for name, value := range b.cookies {
			request.AddCookie(&http.Cookie{Name: name, Value: value})
		}
		csrf := b.operatorCSRF
		if csrf == "" {
			csrf = b.cookies[auth.CSRFCookieName]
		}
		request.Header.Set(auth.CSRFHeaderName, csrf)
		request.Header.Set("Origin", b.origin)
		request.Header.Set("Content-Type", "application/json")
		if operation, ok := body["operation_id"].(string); ok {
			request.Header.Set("Idempotency-Key", operation)
		}
		if response, err = http.DefaultClient.Do(request); err == nil {
			break
		} else if time.Now().After(deadline) {
			b.t.Fatalf("server did not answer: %v", err)
		}
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if response.StatusCode >= 300 {
		b.t.Fatalf("%s %s: status %d: %.300s", method, path, response.StatusCode, answer)
	}
	for _, c := range response.Cookies() {
		b.cookies[c.Name] = c.Value
	}
	var out struct{ Data map[string]any }
	if len(answer) > 0 {
		if err := json.Unmarshal(answer, &out); err != nil {
			b.t.Fatalf("%s %s: %v", method, path, err)
		}
	}
	return out.Data
}

// want stops the run when a step of signing in did not get as far as it should.
func (b *e2eBrowser) want(data map[string]any, state string) {
	b.t.Helper()
	if got, _ := data["state"].(string); got != state {
		b.t.Fatalf("sign-in state = %q, want %q", got, state)
	}
}

// signUpAsPeopleDo starts a new server the way its owner does, over the routes the two web apps call: the one-time link of
// `paperboat-server admin link`, a password and a second factor for the admin, their sign-in to the console, a team, an
// invitation handed over as a link (this server sends no mail), and the second person joining with it.
func signUpAsPeopleDo(t *testing.T, ctx context.Context, application *app.App, api, console string) e2eAccounts {
	t.Helper()
	const password = "e2e correct horse battery"
	browser := func(origin string) *e2eBrowser {
		return &e2eBrowser{t: t, api: api, origin: origin, cookies: map[string]string{}}
	}
	linkToken := func(link string) string {
		t.Helper()
		_, token, ok := strings.Cut(link, "#token=")
		if !ok {
			t.Fatal("the answer holds no one-time link")
		}
		return token
	}
	var link string
	if err := application.Store().InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		link, _, err = signin.AdminLinkTx(ctx, tx, e2eAdminOrigin, "e2e@example.test", false) // what the command runs
		return err
	}); err != nil {
		t.Fatal(err)
	}

	admin := browser(e2eAdminOrigin)
	opened := admin.call(http.MethodPost, "/v1/auth/links/use", map[string]any{"token": linkToken(link), "name": "Owner", "password": password})
	admin.want(opened, "second_factor_setup")
	admin.operatorCSRF, _ = opened["csrf_token"].(string)
	secret, _ := admin.call(http.MethodPost, "/v1/operator/mfa/enroll", nil)["secret"].(string)
	code, err := credentials.TOTPCode(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	recovery, _ := admin.call(http.MethodPost, "/v1/operator/mfa/enroll/confirm", map[string]any{"code": code})["recovery_codes"].([]any)
	if len(recovery) == 0 {
		t.Fatal("no recovery codes after setting up the second factor")
	}

	// The same account on the console: the password, then the second factor (the code above is spent, so a recovery code).
	owner := browser(console)
	owner.want(owner.call(http.MethodPost, "/v1/auth/password/sign-in", map[string]any{"email": "e2e@example.test", "password": password}), "second_factor")
	owner.call(http.MethodPost, "/v1/auth/second-factor/verify", map[string]any{"code": recovery[0]})

	owner.call(http.MethodPost, "/v1/teams", map[string]any{"name": "E2E", "team_id": e2eTeam, "operation_id": "e2e-create-team"})
	generation := owner.call(http.MethodGet, "/v1/teams/"+e2eTeam, nil)["generation"]
	invited, _ := owner.call(http.MethodPost, "/v1/teams/"+e2eTeam+"/invitations", map[string]any{"email": "e2e2@example.test", "role": "member",
		"operation_id": "e2e-invite", "expected_generation": generation})["url"].(string)
	member := browser(console)
	member.call(http.MethodPost, "/v1/auth/links/use", map[string]any{"token": linkToken(invited), "name": "Member", "password": password})

	login := func(b *e2eBrowser, email string) (out e2eLogin) {
		t.Helper()
		out = e2eLogin{Session: b.cookies[auth.SessionCookieName], CSRF: b.cookies[auth.CSRFCookieName]}
		if out.Session == "" || out.CSRF == "" {
			t.Fatalf("%s is not signed in", email)
		}
		if err := application.Store().SQL().QueryRowContext(ctx, `SELECT id FROM paperboat.users WHERE primary_email=$1`, email).Scan(&out.ID); err != nil {
			t.Fatal(err)
		}
		return out
	}
	return e2eAccounts{Owner: login(owner, "e2e@example.test"), Member: login(member, "e2e2@example.test"),
		Operator: e2eLogin{Session: admin.cookies["pb-operator-session"], CSRF: admin.operatorCSRF}}
}
