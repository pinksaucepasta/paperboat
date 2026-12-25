package runtime

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// refusals remembers what a worker left out of the server's lists, by event.
type refusals map[string][]string

// report logs what an event leaves out and sends one failure for it, when it is not what was reported last.
// The edge itself stays ready: it takes everything else.
func (r *refusals) report(ctx context.Context, reporter *reporting.Reporter, definition, event string, ids []string, cause error) {
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if slices.Equal(ids, (*r)[event]) {
		return
	}
	if *r == nil {
		*r = make(refusals)
	}
	(*r)[event] = ids
	if len(ids) == 0 {
		slog.Info(event, "count", 0)
		return
	}
	reference := reporter.CaptureFailure(ctx, definition, cause).SupportReference
	slog.Warn(event, "count", len(ids), "ids", strings.Join(ids[:min(len(ids), 8)], ", "), "reference", reference)
}
