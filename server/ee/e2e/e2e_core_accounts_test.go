package e2e

import (
	"context"
	"net/http"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/app"
	"github.com/pinksaucepasta/paperboat/server/internal/devstack"
)

// e2eAccounts are the people of the run on the core: the server's admin, who also makes the team, and the person they
// invite. The server writes them to PAPERBOAT_E2E_DIR/accounts.json for the test that drives it.
type e2eAccounts struct{ Owner, Member, Operator e2eLogin }

type e2eLogin struct{ ID, Session, CSRF string }

// signUpAsPeopleDo starts a new server the way its owner does (devstack.SignUp). The run's server has one address for both web apps.
func signUpAsPeopleDo(t *testing.T, ctx context.Context, application *app.App, api, console string) e2eAccounts {
	t.Helper()
	const password = "e2e correct horse battery"
	people := devstack.People{AdminEmail: "e2e@example.test", AdminPassword: password, MemberEmail: "e2e2@example.test", MemberPassword: password,
		TeamID: e2eTeam, TeamName: "E2E"}
	up, err := devstack.SignUp(ctx, application.Store(), http.DefaultClient, api, console, console, people)
	if err != nil {
		t.Fatal(err)
	}
	login := func(b *devstack.Browser, email string) (out e2eLogin) {
		t.Helper()
		if out.Session, out.CSRF, err = b.Session(); err != nil {
			t.Fatalf("%s: %v", email, err)
		}
		if err := application.Store().SQL().QueryRowContext(ctx, `SELECT id FROM paperboat.users WHERE primary_email=$1`, email).Scan(&out.ID); err != nil {
			t.Fatal(err)
		}
		return out
	}
	return e2eAccounts{Owner: login(up.Owner, people.AdminEmail), Member: login(up.Member, people.MemberEmail),
		Operator: e2eLogin{Session: up.Admin.Cookies[devstack.OperatorCookieName], CSRF: up.Admin.OperatorCSRF}}
}
