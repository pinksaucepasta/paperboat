package reporting

import "time"

// StreamFailedMessage is the message of the one journal line a failed stream gets.
const StreamFailedMessage = "stream_failed"

// Stream failure line limits. A route writes streamBurst lines at once, then one every ten seconds; all routes
// together write at most streamBudget at once, then ten a second. A line carries the number of failures of its route
// held back since the previous one, so a flooding route stays countable without filling the journal.
const (
	streamBurst         = 5
	streamPerHour       = 360
	streamBudget        = 100
	streamBudgetPerHour = 36000
	streamKeys          = 1024
)

// StreamFailure describes the failed end of one stream. Every field is an opaque identifier, a fixed code or a count:
// never error text, an address, a URL, a header or anything of the payload.
type StreamFailure struct {
	// Stream is the fixed stream type, for example visitor_http or relay_peer.
	Stream string
	// Route identifies what the rate limit is per: the route, or the nearest stable owner when there is no route. An
	// unknown one is left off the line and shares one limit per stream type.
	Route      string
	RouteKey   string // the attribute name of Route; "" means route_id
	Reason     string
	SupportRef string
	// BytesIn travels from the visitor towards the origin, BytesOut back to the visitor.
	BytesIn, BytesOut uint64
	Duration          time.Duration
}

// StreamFailureLog bounds the failed-stream lines of one process, per route.
type StreamFailureLog struct{ guard *FloodGuard }

func NewStreamFailureLog() *StreamFailureLog {
	guard := NewFloodGuard("")
	guard.limits = floodLimits{streamBurst, streamPerHour, streamBudget, streamBudgetPerHour, streamKeys}
	return &StreamFailureLog{guard: guard}
}

// Attrs returns the key and value pairs of the line for failure, followed by extra, and false while the route (or the
// process) is over its rate, in which case the failure is counted on the route's next line. The caller writes the
// line with its component's logger, outside any lock.
func (l *StreamFailureLog) Attrs(failure StreamFailure, extra ...any) ([]any, bool) {
	var suppressed uint32
	if l != nil {
		admitted, held := l.guard.Admit(failure.Stream + "/" + failure.Route)
		if !admitted {
			return nil, false
		}
		suppressed = held
	}
	routeKey := failure.RouteKey
	if routeKey == "" {
		routeKey = "route_id"
	}
	attrs := []any{"stream", failure.Stream}
	if failure.Route != "" {
		attrs = append(attrs, routeKey, failure.Route)
	}
	attrs = append(attrs, "reason", failure.Reason,
		"bytes_in", failure.BytesIn, "bytes_out", failure.BytesOut, "duration_ms", max(failure.Duration, 0).Milliseconds())
	if failure.SupportRef != "" {
		attrs = append(attrs, "support_ref", failure.SupportRef)
	}
	if suppressed > 0 {
		attrs = append(attrs, "suppressed", uint64(suppressed))
	}
	return append(attrs, extra...), true
}
