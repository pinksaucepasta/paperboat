package auth

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

func TestRecipeAccessEndedOnlyOnFinalAnswers(t *testing.T) {
	bare401 := &api.APIError{Status: http.StatusUnauthorized, Code: "unauthenticated"}
	grant := &CredentialFailure{Cause: fmt.Errorf("refresh Paperboat session: %w", &api.APIError{Status: http.StatusBadRequest, Code: "invalid_grant"})}
	for _, tc := range []struct {
		name  string
		err   error
		ended bool
	}{
		{"signed-out", &SignedOutError{Cause: &CredentialFailure{Cause: bare401}}, true},
		{"refused-fetch-then-invalid-grant", errors.Join(bare401, grant), true},
		{"invalid-grant", grant, true},
		{"revoked-recipe", fmt.Errorf("read the recipe's vaults: %w", &api.APIError{Status: http.StatusNotFound, Code: "not_found"}), true},
		{"bare-401", bare401, false},
		{"unconfirmed-refresh-401", &CredentialFailure{Cause: fmt.Errorf("refresh: %w", bare401)}, false},
		{"proxy-404", &api.APIError{Status: http.StatusNotFound}, false},
		{"outage", &api.APIError{Status: http.StatusServiceUnavailable}, false},
		{"nil", nil, false},
	} {
		if got := RecipeAccessEnded(tc.err); got != tc.ended {
			t.Errorf("%s: RecipeAccessEnded = %v", tc.name, got)
		}
	}
}

// A typed nil *api.APIError in the tree is not a refusal and does not panic.
func TestRecipeAccessEndedIgnoresATypedNilAPIError(t *testing.T) {
	var refusal *api.APIError
	if RecipeAccessEnded(errors.Join(refusal, errors.New("offline"))) {
		t.Fatal("a typed nil API error read as a final answer")
	}
}
