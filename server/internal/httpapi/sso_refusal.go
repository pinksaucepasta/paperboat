package httpapi

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// A team that requires SSO gives a member nothing before the sign-in, so its machines and tunnels answer as if they were
// not there. The person must hear why instead: the error writers ask after the refusal, on every route that names one,
// so no route needs a rule of its own.

type ssoDueKey struct{}

// ssoDue is usermachines.Service.SSODue.
type ssoDue func(ctx context.Context, account string, subject usermachines.SSOSubject) (bool, error)

func withSSODue(due ssoDue, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ssoDueKey{}, due)))
	})
}

const ssoRequiredMessage = "This team requires signing in through your company's SSO. Sign in again (pb login, or sign out and in on the console) with your work email."

type ssoNamedKey struct{}

// ssoNamed is whom and what a request is about, when its body names that or a machine's proof brings no person.
type ssoNamed struct {
	account string
	subject usermachines.SSOSubject
}

func withSSONamed(r *http.Request, account string, subject usermachines.SSOSubject) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), ssoNamedKey{}, ssoNamed{account, subject}))
}

// ssoRefusedAs are the codes besides 404 and 403 by which a route refuses what is a team's whose sign-in is due. Each is
// one the route would not get past without the sign-in; a conflict, which has its own cause, is not one.
var ssoRefusedAs = []string{"machine_offline", "machine_installation_invalid"}

// ssoRefusal is whether an answer with status and code only means that the caller's SSO sign-in in the team is due: its
// cause says so (teams.SSOGuardTx), or what the route or its body (withSSONamed) names is a team's that waits for it.
func ssoRefusal(r *http.Request, status int, code string, causes ...error) bool {
	if slices.ContainsFunc(causes, func(cause error) bool { return errors.Is(cause, teams.ErrSSORequired) }) {
		return true
	}
	if status != http.StatusNotFound && status != http.StatusForbidden && !slices.Contains(ssoRefusedAs, code) ||
		code == "insufficient_scope" || code == "team_sso_required" || strings.HasPrefix(code, "outside_") {
		return false
	}
	subject := usermachines.SSOSubject{Machine: r.PathValue("machine_id"), Tunnel: r.PathValue("tunnel_id") + r.PathValue("tunnelID"), Service: r.PathValue("service_id"), Session: r.PathValue("session_id"), Environment: r.PathValue("environment_id")}
	if r.PathValue("resource_kind") == "tunnel" {
		subject.Tunnel = r.PathValue("resource_id")
	}
	account := ""
	if principal, ok := principalFromContext(r.Context()); ok {
		account = principal.User.ID
	}
	if named, ok := r.Context().Value(ssoNamedKey{}).(ssoNamed); ok {
		account = named.account
		subject.Machine = cmp.Or(named.subject.Machine, subject.Machine)
		subject.Session = cmp.Or(named.subject.Session, subject.Session)
		if ws, selected := workspace.FromContext(r.Context()); selected {
			subject.Team = ws.TeamID
		}
	}
	due, _ := r.Context().Value(ssoDueKey{}).(ssoDue)
	if due == nil || account == "" || subject == (usermachines.SSOSubject{}) {
		return false
	}
	yes, err := due(r.Context(), account, subject)
	return err == nil && yes
}
