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
	message := "Too many requests with this API token. Wait a moment, then try again."
	switch limit.Kind {
	case "sessions":
		message = "Too many sign-ins with this API token in a short time. Wait a moment, then try again."
	case "operations":
		message = "Too many operations at once with this API token. Wait for one to finish, or end one."
	}
	writeErrorDetails(w, r, http.StatusTooManyRequests, "sdk_limit_reached", message, map[string]any{"kind": limit.Kind, "outcome": "not_started", "retry_after_seconds": seconds})
	return true
}
