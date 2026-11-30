package clientauthority

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

type resolutionFailure struct{ err error }

func (*resolutionFailure) Error() string { return "peer authority resolution failed" }
func (e *resolutionFailure) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}
func (*resolutionFailure) DiagnosticStage() string { return "peer_authority" }
func (*resolutionFailure) DiagnosticCode() string  { return "peer_authority_failed" }

// DiagnosticCause names which check failed, in the finite vocabulary of errorreport.ValidCause, so a report and
// the daemon log say why resolution failed while the user text stays the same. It carries no server text.
func (e *resolutionFailure) DiagnosticCause() string {
	if e == nil {
		return "internal"
	}
	return ResolutionCause(e.err)
}

func (*resolutionFailure) DiagnosticErrno() int { return 0 }

// DiagnosticStatus is the HTTP status of the refused Paperboat call, or 0.
func (e *resolutionFailure) DiagnosticStatus() int {
	var apiErr *api.APIError
	if e != nil && errors.As(e.err, &apiErr) {
		return apiErr.Status
	}
	return 0
}

// ResolutionCause classifies a resolution error without its text.
func ResolutionCause(err error) string {
	var apiErr *api.APIError
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	case errors.Is(err, context.Canceled):
		return "context_canceled"
	case errors.As(err, &apiErr):
		switch {
		case apiErr.Status == 401 || apiErr.Status == 403:
			return "permission_denied"
		case apiErr.Status == 404 || apiErr.Status == 410:
			return "not_found"
		case apiErr.Status == 409:
			return "conflict"
		case apiErr.Status == 429:
			return "rate_limited"
		case apiErr.Status == 502 || apiErr.Status == 503:
			return "service_unavailable"
		case apiErr.Status >= 500:
			return "upstream_failure"
		}
		return "invalid_request"
	case api.Unreachable(err):
		return "network_unreachable"
	case errors.Is(err, ErrInvalid):
		return "invalid_argument"
	}
	return "internal"
}
