package reporting

import (
	"context"

	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
)

// HTTPFailure records, under the answer's support reference, a 5xx that an HTTP wrapper found unreported. It is a
// local fault and a structured log, not an exception: the status alone names no fault to group by. A nil reporter
// still writes the local fault.
func (r *Reporter) HTTPFailure(ctx context.Context, failure httpaccess.Failure) {
	r.ObserveFailure(WithSupportReference(ctx, failure.SupportReference), "http_5xx", failure)
}
