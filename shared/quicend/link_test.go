package quicend

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/quic-go/quic-go"
)

func TestLinkKeepsTheCauseSeenBeforeItsTeardown(t *testing.T) {
	connection, end := context.WithCancelCause(t.Context())
	link := NewLink(connection, nil)
	link.Observe(io.ErrClosedPipe) // this side's own close says nothing
	if cause := link.Cause(); cause != "" {
		t.Fatalf("an open link has cause %q", cause)
	}
	link.Observe(&quic.IdleTimeoutError{})
	link.Seal(false)
	end(&quic.ApplicationError{}) // the teardown closes the connection itself
	if cause := link.Cause(); cause != "idle_timeout" {
		t.Fatalf("cause after teardown = %q", cause)
	}
}

func TestLinkNamesWhatEndedIt(t *testing.T) {
	for _, test := range []struct {
		name, want   string
		connection   error
		stream       error
		requestEnded bool
	}{
		{name: "this side closed it", want: ""},
		{name: "the connection's cause wins", connection: &quic.StatelessResetError{}, stream: io.EOF, want: "stateless_reset"},
		{name: "peer finished the stream", stream: io.EOF, want: "closed_by_peer"},
		{name: "peer reset the stream", stream: &quic.StreamError{Remote: true}, want: "closed_by_peer"},
		{name: "layer above QUIC", stream: errPeer, want: "closed_by_peer"},
		{name: "request over, connection alive", requestEnded: true, want: "closed_by_peer"},
		{name: "unknown error", stream: errors.New("private text"), want: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			connection, end := context.WithCancelCause(t.Context())
			defer end(nil)
			if test.connection != nil {
				end(test.connection)
			}
			link := NewLink(connection, func(err error) (bool, bool) { return true, err == errPeer })
			link.Observe(test.stream)
			link.Seal(test.requestEnded)
			if cause := link.Cause(); cause != test.want {
				t.Fatalf("cause = %q, want %q", cause, test.want)
			}
		})
	}
}

var errPeer = errors.New("layer error")
