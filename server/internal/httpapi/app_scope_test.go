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
	"github.com/pinksaucepasta/paperboat/server/internal/recipes"
)

// The app's sign-in only reads the account: every change to API tokens, recipes and ENV vaults refuses
// it, and pb's own sign-in gets past the scope check.
func TestTheAppMakesNoAPITokenRecipeOrVault(t *testing.T) {
	router := NewRouter(Options{Config: config.Default(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: &auth.Service{},
		DeviceAuth: &auth.DeviceService{}, APITokens: &apitokens.Service{}, Recipes: &recipes.Service{}})
	refused := func(route string, scopes []string) (out bool) {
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
	if checked != 15 {
		t.Fatalf("%d routes were checked, want 15", checked)
	}
}
