package httpapi

import (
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

// ssoNamed is whom and what a create is about, when the route names no machine and a machine's proof brings no person.
type ssoNamed struct{ account, machine string }

func withSSONamed(r *http.Request, account, machine string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), ssoNamedKey{}, ssoNamed{account, machine}))
}

// ssoRefusal is whether an answer with status and code only means that the caller's SSO sign-in in the team is due: its
// cause says so (teams.SSOGuardTx), or what the route or a create (withSSONamed) names is a team's that waits for it.
func ssoRefusal(r *http.Request, status int, code string, causes ...error) bool {
	if slices.ContainsFunc(causes, func(cause error) bool { return errors.Is(cause, teams.ErrSSORequired) }) {
		return true
	}
	if status != http.StatusNotFound && status != http.StatusForbidden && code != "machine_offline" && code != "machine_installation_invalid" ||
		code == "insufficient_scope" || code == "team_sso_required" || strings.HasPrefix(code, "outside_") {
		return false
	}
	subject := usermachines.SSOSubject{Machine: r.PathValue("machine_id"), Tunnel: r.PathValue("tunnel_id") + r.PathValue("tunnelID"), Service: r.PathValue("service_id")}
	account := ""
	if principal, ok := principalFromContext(r.Context()); ok {
		account = principal.User.ID
	}
	if named, ok := r.Context().Value(ssoNamedKey{}).(ssoNamed); ok {
		account, subject.Machine = named.account, named.machine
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
