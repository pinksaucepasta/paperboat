package derpquic

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/pinksaucepasta/paperboat/shared/quicend"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// Every client carrier ends in servePeer, which writes one line for a carrier that failed. A refusal has its own
// line ("relay admission refused", from reject), and a close this relay decides on is a normal end.
var streamFailures = reporting.NewStreamFailureLog()

// peerEnd is what a carrier's failure line needs, beside its grant.
type peerEnd struct {
	// deliberate is set before this relay closes a carrier on purpose: an error that follows is its doing.
	deliberate        atomic.Bool
	failure           atomic.Pointer[quicend.Failure]
	bytesIn, bytesOut atomic.Uint64
}

// end closes a carrier on this relay's own decision.
func (p *peerConn) end(code uint64, reason string) {
	p.ended.deliberate.Store(true)
	p.close(code, reason)
}

// fail records the error that broke a carrier. The first one counts; it is logged when servePeer returns.
func (p *peerConn) fail(err error) {
	if p.ended.deliberate.Load() {
		return
	}
	if failure, failed := peerEndFailure(err); failed {
		p.ended.failure.CompareAndSwap(nil, &failure)
	}
}

// failContext records what ended the carrier's context, if anything did, before this relay's close hides it.
func (p *peerConn) failContext() {
	if cause := context.Cause(p.context()); cause != nil {
		p.fail(cause)
	}
}

// peerEndFailure classifies the error that ended a carrier over either transport: a WebSocket's normal closure is
// as clean as a QUIC close with code zero.
func peerEndFailure(err error) (quicend.Failure, bool) {
	switch status := websocket.CloseStatus(err); status {
	case -1:
		return quicend.Classify(err)
	case websocket.StatusNormalClosure, websocket.StatusGoingAway:
		return quicend.Failure{}, false
	default:
		return quicend.Failure{Reason: "peer_closed_with_error", Code: uint64(status)}, true
	}
}

// logPeerEnd writes the carrier's failure line, if it failed. It is called outside every lock, with the grant the
// carrier held when it ended.
func (s *Server) logPeerEnd(p *peerConn, grant Grant, started time.Time) {
	failure := p.ended.failure.Load()
	if failure == nil {
		return
	}
	extra := []any{"account_id", grant.AccountID, "transport", "quic"}
	if p.conn == nil {
		extra[len(extra)-1] = "wss"
	}
	if failure.Code != 0 {
		extra = append(extra, "close_code", failure.Code)
	}
	if attrs, ok := streamFailures.Attrs(reporting.StreamFailure{
		Stream: "relay_peer", Route: grant.EndpointID, RouteKey: "endpoint_id", Reason: failure.Reason,
		BytesIn: p.ended.bytesIn.Load(), BytesOut: p.ended.bytesOut.Load(), Duration: time.Since(started),
	}, extra...); ok {
		slog.Warn(reporting.StreamFailedMessage, attrs...)
	}
}
