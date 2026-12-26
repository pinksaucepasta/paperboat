package httpapi

import (
	"context"
	"net/http"
	"strings"
)

// A phone is a machine with an id like any other, but most of what a machine route offers it does not have. The routes
// look for a computer and say "not found"; writeErrorDetails then says what is true instead, on every such route, so no
// route needs a rule of its own and none gives a phone more than it had.

type phoneNamesKey struct{}

// phoneNames is the name of the account's own signed-in phone with that machine id (usermachines.Service.PhoneName).
type phoneNames func(ctx context.Context, account, machineID string) (string, error)

func withPhoneNames(names phoneNames, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), phoneNamesKey{}, names)))
	})
}

// phoneRefusal is what to answer instead of a refusal with status and code when the machine the route names is one of
// the caller's own phones, else "". Nobody else's phone is ever named.
func phoneRefusal(r *http.Request, status int, code string) string {
	id := r.PathValue("machine_id")
	if id == "" || status != http.StatusNotFound && status != http.StatusForbidden || code == "insufficient_scope" || strings.HasPrefix(code, "outside_") {
		return ""
	}
	names, _ := r.Context().Value(phoneNamesKey{}).(phoneNames)
	principal, ok := principalFromContext(r.Context())
	if names == nil || !ok {
		return ""
	}
	name, err := names(r.Context(), principal.User.ID, id)
	if err != nil {
		return ""
	}
	return name + " runs the Paperboat app: " + phoneLacks(r.Pattern) + "."
}

// phoneLacks says what a machine route is about that a phone does not have.
func phoneLacks(pattern string) string {
	for _, lack := range []struct{ route, says string }{
		{"/terminal-sessions", "it has no terminal"},
		{"/connection-", "it has no terminal"},
		{"/exec-", "it runs no commands"},
		{"/ssh-", "it has no SSH"},
		{"/inbox", "its Inbox is only on the app itself"},
		{"/file-transfer-descriptor", "send files to it with the app's Share, pb send or the console"},
		{"/config-", "it has no config to sync"},
		{"/environment/", "it has no environment variables"},
		{"/update-status", "it updates the app itself"},
		{"/maintenance-", "it updates the app itself"},
		{"/availability-policy", "it has no sleep setting"},
	} {
		if strings.Contains(pattern, lack.route) {
			return lack.says
		}
	}
	return "it can only receive files"
}
