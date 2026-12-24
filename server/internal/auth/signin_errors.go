package auth

import (
	"errors"
	"net/http"
)

// SignInError is a sign-in the provider refused or could not finish. It contains only fixed categories, a bounded
// HTTP status, and the original transport cause. Its public text never includes provider response data or wrapped
// error messages.
type SignInError struct {
	Reason     string
	HTTPStatus int
	Cause      error
}

func (e *SignInError) Error() string { return "sign-in verification failed" }
func (e *SignInError) Unwrap() error { return e.Cause }
func (e *SignInError) DiagnosticStatus() int {
	if e.HTTPStatus == http.StatusBadRequest {
		return http.StatusBadRequest
	}
	if e.Reason != "" || e.Cause != nil || e.HTTPStatus >= 400 {
		return http.StatusBadGateway
	}
	return 0
}

var (
	// ErrNoSignInProvider means this server was built or started without one: nobody can sign in.
	ErrNoSignInProvider = errors.New("this server has no sign-in provider")
	ErrImpersonation    = errors.New("provider impersonation cannot create a paperboat session")
	// ErrProviderSessionEnded means the provider refused the refresh credential for good.
	ErrProviderSessionEnded = errors.New("provider session is no longer valid")
)
