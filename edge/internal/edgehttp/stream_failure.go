package edgehttp

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	yamux "github.com/libp2p/go-yamux/v5"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"
)

// Every failed visitor stream gets one line in the edge journal. A visitor HTTP request (a WebSocket included) is
// one stream although two producers watch it, the inbound handler and the carrier round trip: the first of them to
// end in failure writes the line. A visitor TCP connection ends in ForwardPublicTCP. Private access streams have
// their own line, private_access_stream_failed.
var streamFailures = reporting.NewStreamFailureLog()

// errResponseAborted is a response cut after it started, which the proxy ends by panicking with
// http.ErrAbortHandler.
var errResponseAborted = errors.New("edge response aborted")

type visitorStreamKey struct{}

// visitorStream is what the producers watching one visitor request share.
type visitorStream struct {
	route  atomic.Pointer[visitorRoute]
	logged atomic.Bool
}

type visitorRoute struct{ id, kind string }

// withVisitorStream returns the request's shared record, adding one when ctx has none.
func withVisitorStream(ctx context.Context) (context.Context, *visitorStream) {
	if stream, ok := ctx.Value(visitorStreamKey{}).(*visitorStream); ok {
		return ctx, stream
	}
	stream := &visitorStream{}
	return context.WithValue(ctx, visitorStreamKey{}, stream), stream
}

// setVisitorRoute names the route a visitor request matched, for its failure line.
func setVisitorRoute(ctx context.Context, id, kind string) {
	if stream, ok := ctx.Value(visitorStreamKey{}).(*visitorStream); ok {
		stream.route.Store(&visitorRoute{id: safeRequestID(id), kind: kind})
	}
}

// logFailure writes the request's one failure line. It is called outside every lock.
func (l *requestLifecycle) logFailure(cause error) {
	if l == nil || l.producer == nil {
		return
	}
	// This edge closing its own connection is the other side of an end that is reported where it happened; after
	// an upgraded connection ended cleanly the pending read reports exactly that.
	if cause != nil && requestErrorLeaves(cause, func(err error) bool { return err == net.ErrClosed }, true) {
		return
	}
	if l.visit != nil && !l.visit.logged.CompareAndSwap(false, true) {
		return
	}
	route, kind := l.info.IDs.RouteID, l.info.RouteKind
	if l.visit != nil {
		if matched := l.visit.route.Load(); matched != nil {
			route, kind = matched.id, matched.kind
		}
	}
	status := int(l.status.Load())
	extra := []any{"route_kind", kind, "protocol", normalizeEdgeProtocol(l.protocol), "request_id", l.info.IDs.RequestID}
	if status > 0 {
		extra = append(extra, "status", status)
	}
	if code := l.edgeError.Load(); code != nil {
		extra = append(extra, "edge_error", *code)
	}
	writeStreamFailure(l.ctx, reporting.StreamFailure{
		Stream: "visitor_http", Route: route, Reason: visitorFailureReason(l.ctx, cause, status),
		BytesIn: l.bytesIn.Load(), BytesOut: l.bytesOut.Load(), Duration: time.Duration(l.durationSeconds() * float64(time.Second)),
	}, cause, extra...)
}

func writeStreamFailure(ctx context.Context, failure reporting.StreamFailure, cause error, extra ...any) {
	if ctx == nil {
		ctx = context.Background()
	}
	failure.SupportRef = reporting.SupportReference(ctx)
	if failure.SupportRef == "" {
		failure.SupportRef = supportref.FromContext(ctx)
	}
	if cause != nil {
		_, errorType := reporting.SafeErrorMetadata(cause)
		extra = append(extra, "error_type", errorType)
	}
	attrs, ok := streamFailures.Attrs(failure, extra...)
	if !ok {
		return
	}
	edgetelemetry.Log(ctx, sharedtelemetry.SeverityWarn, reporting.StreamFailedMessage, sharedtelemetry.OutcomeFailed, attrs...)
}

// edgeErrorCode reports whether a header value has the shape of the edge's fixed error codes.
func edgeErrorCode(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for _, r := range value {
		if r != '_' && (r < 'a' || r > 'z') {
			return false
		}
	}
	return true
}

// visitorFailureReason names a failure with a fixed code; error text never reaches the line.
func visitorFailureReason(ctx context.Context, cause error, status int) string {
	is := func(targets ...error) bool {
		return requestCauseMatches(cause, func(leaf error) bool {
			for _, target := range targets {
				if leaf == target {
					return true
				}
			}
			return false
		})
	}
	switch {
	case ctxErr(ctx) == context.DeadlineExceeded || is(context.DeadlineExceeded):
		return "timeout"
	case cause == errRequestHandlerPanic:
		return "handler_panic"
	case cause == errResponseAborted:
		return "response_aborted"
	case errors.Is(cause, connectorprotocol.ErrIngressDenied):
		return "ingress_denied"
	case errors.Is(cause, ErrDataCarrierRouteUnavailable):
		return "route_unavailable"
	case errors.Is(cause, datacarrier.ErrCarrierClosed):
		return "carrier_closed"
	case is(yamux.ErrStreamReset, yamux.ErrStreamClosed, yamux.ErrSessionShutdown):
		return "stream_reset"
	case is(io.ErrUnexpectedEOF):
		return "unexpected_eof"
	case is(syscall.EPIPE):
		return "broken_pipe"
	case is(syscall.ECONNRESET):
		return "connection_reset"
	case cause != nil && !requestErrorLeaves(cause, func(err error) bool { return err == io.EOF }, true):
		return originFailureReason(cause)
	case status >= 500:
		return "status_" + strconv.Itoa(status)
	default:
		return "unknown"
	}
}

// publicTCPFailed reports whether a visitor TCP connection's end is a failure. A refused address is policy, a
// side that closed or a stopping edge is a normal end, and so is the half-close that finds its peer already gone.
func publicTCPFailed(ctx context.Context, err error) bool {
	if err == nil || errors.Is(err, ErrAddressRestricted) {
		return false
	}
	stopping := ctxErr(ctx) == context.Canceled
	return !requestErrorLeaves(err, func(leaf error) bool {
		return leaf == io.EOF || leaf == context.Canceled || leaf == net.ErrClosed || leaf == syscall.ENOTCONN ||
			stopping && (leaf == io.ErrClosedPipe || leaf == datacarrier.ErrCarrierClosed || leaf == yamux.ErrStreamClosed || leaf == yamux.ErrSessionShutdown)
	}, true)
}
