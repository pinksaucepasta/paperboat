package datacarrier

import (
	"context"
	"io"
	"net"
	"syscall"

	yamux "github.com/libp2p/go-yamux/v5"
	"github.com/quic-go/quic-go"
)

// PeerLabel is an edge error that only says where a failure happened or that the machine is not there. Joined with what did
// happen it says nothing about whose fault that was.
type PeerLabel string

func (l PeerLabel) Error() string { return string(l) }

// PeerDoing marks an error of the other side (PeerEnded).
func (PeerLabel) PeerDoing() {}

// PeerEnded reports whether err is only the doing of a visitor, a machine or the app behind it: a connection closed or a stream
// reset by either side. The tunnel's journal has such a failure; it is no fault of the edge, so no error event.
func PeerEnded(err error) bool {
	return allCarrierLeaves(err, func(leaf error) bool {
		switch leaf.(type) {
		case interface{ PeerDoing() }, *yamux.StreamError, *yamux.GoAwayError, *quic.StreamError, *quic.ApplicationError, *quic.IdleTimeoutError:
			return true
		}
		switch leaf {
		case io.EOF, io.ErrUnexpectedEOF, io.ErrClosedPipe, net.ErrClosed, context.Canceled, syscall.ECONNRESET, syscall.EPIPE,
			yamux.ErrStreamReset, yamux.ErrStreamClosed, ErrCarrierClosed:
			return true
		}
		return false
	})
}
