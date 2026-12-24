package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
)

func writeSDKLimitError(w http.ResponseWriter, r *http.Request, err error) bool {
	var limit *planlimits.SDKLimitError
	if !errors.As(err, &limit) {
		return false
	}
	seconds := max(1, int((limit.RetryAfter+time.Second-1)/time.Second))
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	message := "Too many operations at once with this token. Wait for one to finish, or end one."
	switch {
	case !limit.Full:
		message = "Too many requests with this token. Wait a moment, then try again."
	case limit.Kind == "sessions":
		message = "This API token has too many active sign-ins. Sign out on computers that no longer need it."
	}
	writeErrorDetails(w, r, http.StatusTooManyRequests, "sdk_limit_reached", message, map[string]any{"kind": limit.Kind, "outcome": "not_started", "retry_after_seconds": seconds})
	return true
}
