package auth

import (
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// RecipeAccessEnded reports that the server said, finally, that this recipe machine may no longer read
// its recipe (P-21): the session is signed out (SignedOutError: the refresh kept answering 401 past the
// confirmation window), the refresh answered invalid_grant (a revoked recipe session or removed machine),
// or the recipe API answered 404 not_found (the recipe was revoked). A bare 401 (a server swap answers it
// for a while), an outage, or a 404 without the server's code (a proxy) is not. Every error in a joined
// tree counts, so a refused fetch joined with its confirming refresh is seen.
func RecipeAccessEnded(err error) bool {
	var signedOut *SignedOutError
	if errors.As(err, &signedOut) {
		return true
	}
	return anyAPIError(err, func(e *api.APIError) bool {
		return e.Status == http.StatusBadRequest && e.Code == "invalid_grant" ||
			e.Status == http.StatusNotFound && e.Code == "not_found"
	})
}

func anyAPIError(err error, match func(*api.APIError) bool) bool {
	if err == nil {
		return false
	}
	if e, ok := err.(*api.APIError); ok && e != nil && match(e) {
		return true
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		for _, inner := range wrapped.Unwrap() {
			if anyAPIError(inner, match) {
				return true
			}
		}
	case interface{ Unwrap() error }:
		return anyAPIError(wrapped.Unwrap(), match)
	}
	return false
}
