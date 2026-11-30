package datacarrier

import (
	"time"

	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"
)

var streamFailures = reporting.NewStreamFailureLog()

// logCarrierStreamFailure writes the one journal line of a carrier stream that ended in failure. finishStream calls
// it once per stream, outside every lock.
func logCarrierStreamFailure(stream *TelemetryStream, reason string, closeErr error) {
	// An unexplained failure is the carrier stream's own close error.
	if reason == "" {
		reason = "close_error"
	}
	route, routeKey := safeCarrierID(stream.info.IDs.RouteID), "route_id"
	if route == "" {
		route, routeKey = safeCarrierID(stream.info.IDs.ConnectorID), "connector_id"
	}
	failure := reporting.StreamFailure{
		Stream: "carrier", Route: route, RouteKey: routeKey, Reason: reason,
		SupportRef: reporting.SupportReference(stream.ctx),
		BytesIn:    stream.bytesIn.Load(), BytesOut: stream.bytesOut.Load(),
		Duration: time.Duration(stream.durationSeconds() * float64(time.Second)),
	}
	if failure.SupportRef == "" {
		failure.SupportRef = supportref.FromContext(stream.ctx)
	}
	extra := []any{"route_kind", stream.info.RouteKind, "kind", stream.info.Kind, "session_id", safeCarrierID(stream.info.IDs.SessionID)}
	if closeErr != nil {
		_, errorType := reporting.SafeErrorMetadata(closeErr)
		extra = append(extra, "error_type", errorType)
	}
	if attrs, ok := streamFailures.Attrs(failure, extra...); ok {
		edgetelemetry.Log(stream.ctx, sharedtelemetry.SeverityWarn, reporting.StreamFailedMessage, sharedtelemetry.OutcomeFailed, attrs...)
	}
}
