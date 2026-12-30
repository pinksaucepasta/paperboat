package httpapi

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// A team that requires SSO gives a member nothing before the sign-in, so its machines and tunnels answer as if they were
// not there. The person must hear why instead: the error writers ask after the refusal, on every route that names one,
// so no route needs a rule of its own.

type ssoDueKey struct{}

// ssoDue is usermachines.Service.SSODue: the team that waits for the account's sign-in, empty for none.
type ssoDue func(ctx context.Context, account string, subject usermachines.SSOSubject) (string, error)

type ssoAsk struct {
	due ssoDue
	// asking is the team whose check refused the request (teams.WithSSOTeam).
	asking atomic.Pointer[string]
}

func withSSODue(due ssoDue, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ask := &ssoAsk{due: due}
		next.ServeHTTP(w, r.WithContext(teams.WithSSOTeam(context.WithValue(r.Context(), ssoDueKey{}, ask), &ask.asking)))
	})
}

const (
	ssoRequiredMessage      = "This team needs your company sign-in. Open the team in the console and sign in."
	approvalRequiredMessage = "This team needs its company sign-in, and this API token or AI agent was not approved after one. Sign in at the company, then approve it in the console. An agent that an admin removed has to be connected again."
)

// ssoAnswer is what such a refusal says, to the person or to the API token or agent that waits for the person's approval.
func ssoAnswer(r *http.Request, team string) (code, message string, details map[string]any) {
	if team != "" {
		details = map[string]any{"team_id": team}
	}
	if db.Credential(r.Context()) != "" {
		return "team_approval_required", approvalRequiredMessage, details
	}
	return "team_sso_required", ssoRequiredMessage, details
}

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

// ssoRefusal is whether an answer with status and code only means that the caller's company sign-in in a team is due: its
// cause says so (teams.SSOGuardTx), or what the route or its body (withSSONamed) names is a team's that waits for it. team is
// that team, empty when the caller is no member of it.
func ssoRefusal(r *http.Request, status int, code string, causes ...error) (yes bool, team string) {
	yes = code == "team_sso_required" || slices.ContainsFunc(causes, func(cause error) bool { return errors.Is(cause, teams.ErrSSORequired) })
	if !yes && (status != http.StatusNotFound && status != http.StatusForbidden && !slices.Contains(ssoRefusedAs, code) ||
		code == "insufficient_scope" || code == "team_approval_required" || strings.HasPrefix(code, "outside_")) {
		return false, ""
	}
	subject := usermachines.SSOSubject{Machine: r.PathValue("machine_id"), Tunnel: r.PathValue("tunnel_id") + r.PathValue("tunnelID"), Service: r.PathValue("service_id"), Session: r.PathValue("session_id"), Environment: r.PathValue("environment_id")}
	if r.PathValue("resource_kind") == "tunnel" {
		subject.Tunnel = r.PathValue("resource_id")
	}
	account := ""
	if principal, ok := principalFromContext(r.Context()); ok {
		account = principal.User.ID
	}
	ws, _ := workspace.FromContext(r.Context())
	if named, ok := r.Context().Value(ssoNamedKey{}).(ssoNamed); ok {
		account = named.account
		subject.Machine = cmp.Or(named.subject.Machine, subject.Machine)
		subject.Session = cmp.Or(named.subject.Session, subject.Session)
		subject.Team = ws.TeamID
	}
	ask, _ := r.Context().Value(ssoDueKey{}).(*ssoAsk)
	if yes && ask != nil {
		asking := ""
		if noted := ask.asking.Load(); noted != nil {
			asking = *noted
		}
		subject.Team = cmp.Or(asking, ws.TeamID, r.PathValue("team_id"))
	}
	if ask == nil || ask.due == nil || account == "" || subject == (usermachines.SSOSubject{}) {
		return yes, ""
	}
	team, err := ask.due(r.Context(), account, subject)
	if err != nil {
		return yes, ""
	}
	return yes || team != "", team
}
