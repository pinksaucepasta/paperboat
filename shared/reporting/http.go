package reporting

import (
	"context"
	"strconv"

	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
)

// HTTPFailure records, under the answer's support reference, a 5xx that an HTTP wrapper found unreported: every one
// locally, and one exception per streak of the same server, status and code (FailStreak). A wrapper sees no success
// to end the streak, so a quiet spell does (streakQuiet). A nil reporter still writes the local fault.
func (r *Reporter) HTTPFailure(ctx context.Context, failure httpaccess.Failure) {
	key := "http_5xx/" + failure.Server + "/" + strconv.Itoa(failure.Status) + "/" + failure.Code
	r.observeFailure(WithSupportReference(ctx, failure.SupportReference), "http_5xx", failure, true, key)
}
