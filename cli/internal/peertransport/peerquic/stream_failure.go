package peerquic

import (
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/quicend"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// routerFailedMessage is retained with its fields by the process diagnostic recorder (cmd/pb reconnect metadata).
const routerFailedMessage = "peer QUIC router failed"

var routerFailures = reporting.NewStreamFailureLog()

// logFailure records the one end of a router that failed: every stream of its session ends with it. Application
// streams that end on their own belong to their consumers. It never blocks.
func (r *StreamRouter) logFailure(err error) {
	failure, failed := quicend.Classify(err)
	if errors.Is(err, ErrStreamRouterProtocol) {
		// The health exchange broke, however the error underneath reads.
		failure, failed = quicend.Failure{Reason: "health_protocol"}, true
	}
	if !failed {
		return
	}
	traceID := ""
	if r.session != nil && r.session.pto != nil {
		traceID = r.session.pto.id
	}
	attrs, ok := routerFailures.Attrs(reporting.StreamFailure{Stream: "peer_quic", Route: failure.Reason, RouteKey: "class", Reason: failure.Reason, Duration: time.Since(r.started)}, "trace_id", traceID)
	if !ok {
		return
	}
	_, errorType := reporting.SafeErrorMetadata(err)
	diagnosticlog.TryWarn(routerFailedMessage, append(attrs, "error_type", errorType)...)
}
