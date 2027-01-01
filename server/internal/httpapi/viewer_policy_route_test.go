package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
)

// A pb sign-in may change who opens a tunnel. A session made from a scoped API token, or by a machine
// paired from a recipe, may not.
func TestScopedAndRecipeSessionsCannotChangeViewerPolicies(t *testing.T) {
	const path = "/v1/browser-access/policies/tunnel/tun_1"
	put := httptest.NewRequest(http.MethodPut, path, nil)
	if scopedTokenRoute(put) || recipeRoute(put, "") || recipeRoute(put, "mch_own") {
		t.Fatalf("PUT %s is open to a scoped or recipe session", path)
	}
}

// A recipe's machine reports a tunnel it made; whom it lets in is not its to say.
func TestRecipeMachineNamesATunnelAndNobody(t *testing.T) {
	put := httptest.NewRequest(http.MethodPut, "/v1/recipe-machine/tunnels/tun_1", strings.NewReader(`{"entry":"x","allowed_emails":["a@example.test"]}`))
	if !recipeRoute(put, "mch_own") {
		t.Fatal("a recipe machine cannot report its tunnel")
	}
	for name, tc := range map[string]struct {
		client *auth.ClientPrincipal
		status int
	}{
		"a list of its own": {&auth.ClientPrincipal{RecipeID: "recipe_1", MachineID: "mch_own"}, http.StatusBadRequest},
		"a person":          {&auth.ClientPrincipal{}, http.StatusForbidden},
	} {
		w := httptest.NewRecorder()
		recipeMachineTunnel(nil)(w, put.WithContext(context.WithValue(t.Context(), authContextKey{}, principal{User: auth.User{ID: "usr_1"}, Client: tc.client})))
		if w.Code != tc.status {
			t.Errorf("%s = %d %s", name, w.Code, w.Body)
		}
	}
}

// Only a person reads or changes the people who can open a tunnel, also on their own machine: the refusal comes before the
// service is asked (there is none here).
func TestOnlyAPersonReachesTheViewerPolicy(t *testing.T) {
	user := auth.User{ID: "usr_1"}
	person := principal{User: user, Client: &auth.ClientPrincipal{SessionID: "ses_1", User: user}}
	for name, ctx := range map[string]context.Context{
		"an API token":                    context.WithValue(t.Context(), authContextKey{}, principal{User: user, APIToken: &apitokens.Principal{}}),
		"a pb session of an API token":    context.WithValue(t.Context(), authContextKey{}, principal{User: user, Client: &auth.ClientPrincipal{APITokenID: "tok_1", User: user}}),
		"a request marked with the token": context.WithValue(auth.WithAPIToken(t.Context(), "tok_1"), authContextKey{}, person),
		"a recipe's session":              context.WithValue(t.Context(), authContextKey{}, principal{User: user, Client: &auth.ClientPrincipal{RecipeID: "recipe_1", User: user}}),
	} {
		handlers := &BrowserAccessHandlers{}
		for method, serve := range map[string]http.HandlerFunc{http.MethodGet: handlers.ViewerPolicyGet, http.MethodPut: handlers.ViewerPolicyPut} {
			w := httptest.NewRecorder()
			serve(w, httptest.NewRequest(method, "/v1/browser-access/policies/tunnel/tun_1", strings.NewReader("{}")).WithContext(ctx))
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"viewer_policy_needs_person"`) {
				t.Errorf("%s, %s = %d %s", name, method, w.Code, w.Body)
			}
		}
	}
	w, r := httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil)
	if actor, ok := viewerPolicyActor(w, r.WithContext(context.WithValue(t.Context(), authContextKey{}, person))); !ok || actor != user.ID {
		t.Errorf("a person = %q, %v", actor, ok)
	}
}
