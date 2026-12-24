package httpapi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// A team that requires SSO gives a member nothing before the sign-in, so its machines and tunnels answer as if they were
// not there. The person must hear why instead: the error writers ask after the refusal, on every route that names one,
// so no route needs a rule of its own.

type ssoDueKey struct{}

// ssoDue is usermachines.Service.SSODue.
type ssoDue func(ctx context.Context, account, machine, tunnel, service string) (bool, error)

func withSSODue(due ssoDue, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ssoDueKey{}, due)))
	})
}

const ssoRequiredMessage = "This team requires signing in through your company's SSO. Sign in again (pb login, or sign out and in on the console) with your work email."

// ssoRefusal is whether an answer with status and code only means that the caller's SSO sign-in in the team is due: its
// cause says so (teams.SSOGuardTx), or the machine, tunnel or service of the route is one of a team that waits for it.
func ssoRefusal(r *http.Request, status int, code string, causes ...error) bool {
	if slices.ContainsFunc(causes, func(cause error) bool { return errors.Is(cause, teams.ErrSSORequired) }) {
		return true
	}
	machine, tunnel, service := r.PathValue("machine_id"), r.PathValue("tunnel_id"), r.PathValue("service_id")
	if machine == "" && tunnel == "" && service == "" || status != http.StatusNotFound && status != http.StatusForbidden && code != "machine_offline" && code != "machine_installation_invalid" ||
		code == "insufficient_scope" || code == "team_sso_required" || strings.HasPrefix(code, "outside_") {
		return false
	}
	due, _ := r.Context().Value(ssoDueKey{}).(ssoDue)
	principal, ok := principalFromContext(r.Context())
	if due == nil || !ok {
		return false
	}
	yes, err := due(r.Context(), principal.User.ID, machine, tunnel, service)
	return err == nil && yes
}
