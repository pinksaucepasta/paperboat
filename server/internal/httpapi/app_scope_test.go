package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/diagnosticuploads"
	"github.com/pinksaucepasta/paperboat/server/internal/recipes"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/clientreport"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

// The app's sign-in only reads the account: every change to API tokens, recipes and ENV vaults refuses
// it, and pb's own sign-in gets past the scope check.
func TestTheAppMakesNoAPITokenRecipeOrVault(t *testing.T) {
	refused := scopeRefusals(Options{APITokens: &apitokens.Service{}, Recipes: &recipes.Service{}})
	checked := 0
	for _, route := range registeredRoutes(routerSource(t)) {
		_, path, _ := strings.Cut(route, " /v1/workspaces/{ws}/")
		if !strings.HasPrefix(path, "api-tokens") && !strings.HasPrefix(path, "recipes") && !strings.HasPrefix(path, "env-vaults") {
			continue
		}
		write := !strings.HasPrefix(route, "GET ")
		if got := refused(route, testAppScopes); got != write {
			t.Errorf("%s: the app is refused = %v, want %v", route, got, write)
		}
		if refused(route, config.Default().CLIAuth.AllowedScopes) {
			t.Errorf("%s: pb is refused", route)
		}
		checked++
	}
	if checked != 16 {
		t.Fatalf("%d routes were checked, want 16", checked)
	}
}

// "Report a problem" in the app, and the errors it reports by itself to a self-hosted server.
func TestTheAppSendsItsReports(t *testing.T) {
	refused := scopeRefusals(Options{DiagnosticUploads: &diagnosticuploads.Service{}, SupportReports: &supportreport.Service{},
		Features: []string{serverfeature.ClientReports}})
	for _, route := range []string{"POST /v1/diagnostic-upload-intents", "POST /v1/diagnostic-upload-intents/{intent_id}/complete", "POST " + clientreport.Path} {
		if refused(route, testAppScopes) {
			t.Errorf("%s: the app is refused", route)
		}
		if !refused(route, []string{"account:read"}) {
			t.Errorf("%s: a sign-in without diagnostics:upload is accepted", route)
		}
	}
}

// scopeRefusals says whether the real router refuses a route for the scopes of a sign-in.
func scopeRefusals(options Options) func(route string, scopes []string) bool {
	options.Config, options.Logger = config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil))
	options.Auth, options.DeviceAuth = &auth.Service{}, &auth.DeviceService{}
	router := NewRouter(options)
	return func(route string, scopes []string) (out bool) {
		defer func() { _ = recover() }() // a handler that ran on the empty services
		method, path, _ := strings.Cut(route, " ")
		// The test's principal takes the API token branch, which needs no database; its scopes are the session's.
		app := principal{User: auth.User{ID: "user_1", Role: auth.Role("user")}, APIToken: &apitokens.Principal{TokenID: "token_1"},
			Client: &auth.ClientPrincipal{SessionID: "app_1", Scopes: scopes}}
		r := httptest.NewRequest(method, regexp.MustCompile(`\{[^}]+\}`).ReplaceAllString(path, "x_1"), strings.NewReader("{}"))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), authContextKey{}, app)))
		return w.Code == http.StatusForbidden && strings.Contains(w.Body.String(), "insufficient_scope")
	}
}
