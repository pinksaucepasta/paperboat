package tunnelmanager

import (
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"syscall"
	"time"

	yamux "github.com/libp2p/go-yamux/v5"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// streamFailures bounds this daemon's failed-stream lines, per route.
var streamFailures = reporting.NewStreamFailureLog()

// originStreamEnd collects one visitor stream's end on the machine. The stages that fail record themselves in it
// (the first one is the cause) and finish writes the stream's one line.
type originStreamEnd struct {
	routeID, kind, requestID string
	started                  time.Time
	failure                  atomic.Pointer[originStageFailure]
	bytesIn, bytesOut        atomic.Uint64
}

type originStageFailure struct {
	stage string
	cause error
}

type originStreamEndKey struct{}

func beginOriginStream(ctx context.Context, routeID, kind, requestID string) (context.Context, *originStreamEnd) {
	end := &originStreamEnd{routeID: routeID, kind: kind, requestID: requestID, started: time.Now()}
	return context.WithValue(ctx, originStreamEndKey{}, end), end
}

func (e *originStreamEnd) record(stage string, cause error) {
	e.failure.CompareAndSwap(nil, &originStageFailure{stage: stage, cause: cause})
}

// finish writes the stream's line if it failed. parent is the context the stream was served under: once its owner
// canceled it, every error is that shutdown. err is what serving returned, for a failure no stage recorded;
// fallback names its stage.
func (e *originStreamEnd) finish(parent context.Context, fallback string, err error) {
	if errors.Is(parent.Err(), context.Canceled) {
		return
	}
	failure := e.failure.Load()
	if failure == nil {
		if err == nil || errors.Is(err, context.Canceled) || originStreamNormalEnd(err) {
			return
		}
		failure = &originStageFailure{stage: fallback, cause: err}
	} else if failure.stage == "http_write" && originStreamNormalEnd(failure.cause) {
		// Both directions of an upgraded connection end with the other side's close of it.
		return
	}
	extra := []any{"stage", failure.stage, "kind", e.kind, "request_id", e.requestID}
	_, errorType := reporting.SafeErrorMetadata(failure.cause)
	extra = append(extra, "error_type", errorType)
	if attrs, ok := streamFailures.Attrs(reporting.StreamFailure{
		Stream: "device_origin", Route: e.routeID, Reason: originFailureCode(failure.cause), SupportRef: supportref.FromContext(parent),
		BytesIn: e.bytesIn.Load(), BytesOut: e.bytesOut.Load(), Duration: time.Since(e.started),
	}, extra...); ok {
		cause := reporting.Project(failure.cause, reporting.Options{}).Cause
		originDiagnosticLogger.WarnContext(parent, reporting.StreamFailedMessage, append(attrs, "cause", cause)...)
	}
}

// originStreamNormalEnd reports whether every cause in err is a side that closed.
func originStreamNormalEnd(err error) bool {
	if err == nil {
		return true
	}
	pending := []error{err}
	for visited := 0; len(pending) > 0; visited++ {
		if visited == 16 {
			return false
		}
		next := pending[0]
		pending = pending[1:]
		switch wrapped := next.(type) {
		case interface{ Unwrap() []error }:
			pending = append(pending, wrapped.Unwrap()...)
			continue
		case interface{ Unwrap() error }:
			if inner := wrapped.Unwrap(); inner != nil {
				pending = append(pending, inner)
				continue
			}
		}
		if next != io.EOF && next != net.ErrClosed && next != io.ErrClosedPipe && next != syscall.ENOTCONN && next != yamux.ErrStreamClosed {
			return false
		}
	}
	return true
}

// originFailureCode names a failure with a fixed code.
func originFailureCode(err error) string {
	var networkError net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected_eof"
	case errors.Is(err, io.EOF):
		return "eof"
	case errors.Is(err, connector.ErrDataCarrierAdmission):
		return "admission"
	case errors.Is(err, connector.ErrDataCarrierClosed):
		return "carrier_closed"
	case errors.Is(err, connectorprotocol.ErrIngressDenied):
		return "ingress_denied"
	case errors.Is(err, ErrInvalidConfig):
		return "configuration"
	case errors.Is(err, errRoutePermit):
		return "route_full"
	case errors.Is(err, ErrOriginUnavailable):
		return "origin_unavailable"
	case errors.As(err, &networkError) && networkError.Timeout():
		return "timeout"
	default:
		return "transport"
	}
}

var errRoutePermit = errors.New("route has no free stream permit")

// countedOriginStream counts what one stream carries, for its failure line. It forwards the stream's half close and
// deadlines.
type countedOriginStream struct {
	io.ReadWriteCloser
	end *originStreamEnd
}

func (s countedOriginStream) Read(p []byte) (int, error) {
	n, err := s.ReadWriteCloser.Read(p)
	if n > 0 {
		s.end.bytesIn.Add(uint64(n))
	}
	return n, err
}

func (s countedOriginStream) Write(p []byte) (int, error) {
	n, err := s.ReadWriteCloser.Write(p)
	if n > 0 {
		s.end.bytesOut.Add(uint64(n))
	}
	return n, err
}

func (s countedOriginStream) CloseWrite() error {
	if half, ok := s.ReadWriteCloser.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return ErrInvalidConfig
}

func (s countedOriginStream) SetDeadline(deadline time.Time) error {
	if setter, ok := s.ReadWriteCloser.(interface{ SetDeadline(time.Time) error }); ok {
		return setter.SetDeadline(deadline)
	}
	return nil
}

func (s countedOriginStream) SetReadDeadline(deadline time.Time) error {
	if setter, ok := s.ReadWriteCloser.(interface{ SetReadDeadline(time.Time) error }); ok {
		return setter.SetReadDeadline(deadline)
	}
	return nil
}

func (s countedOriginStream) SetWriteDeadline(deadline time.Time) error {
	if setter, ok := s.ReadWriteCloser.(interface{ SetWriteDeadline(time.Time) error }); ok {
		return setter.SetWriteDeadline(deadline)
	}
	return nil
}
