package auth

import (
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// RecipeAccessEnded reports that the server said, finally, that this recipe machine may no longer
// read its recipe: the session is signed out, the refresh answered invalid_grant, or the recipe API
// answered 404 not_found. A bare 401, an outage, or a 404 without the server's code is not. Every
// error in a joined tree counts.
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
