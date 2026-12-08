package nativesession

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/quic-go/quic-go"
)

func TestServiceTreatsPeerHangUpAsNormalAndKeepsStreamFailures(t *testing.T) {
	var observed []error
	var result error
	service, err := New(Config{
		Authorize:      func(context.Context, streamauth.Header) (string, error) { return "", nil },
		ServeStream:    func(context.Context, streamauth.Header, net.Conn) error { return result },
		ServeTransfer:  func(context.Context, net.Conn) error { return result },
		ObserveFailure: func(_ context.Context, _ FailureKind, err error) { observed = append(observed, err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	originClosed := &net.OpError{Op: "read", Net: "tcp", Err: net.ErrClosed}
	stoppedReading := fmt.Errorf("the peer stopped reading the stream: %w", net.ErrClosed)
	for name, normal := range map[string]error{
		// GO-13 as reported: both bridge directions after the peer abandoned its stream.
		"peer abandoned": errors.Join(errors.Join(&quic.StreamError{Remote: true, ErrorCode: native.StreamAborted}, originClosed), stoppedReading),
		"peer closed":    &quic.StreamError{Remote: true},
		"we closed":      errors.Join(&quic.StreamError{}, net.ErrClosed),
		"peer left":      errors.Join(&quic.ApplicationError{Remote: true}, net.ErrClosed),
	} {
		result = normal
		if serveOneForTest(t, service, "private_tcp"); len(observed) != 0 {
			t.Fatalf("%s was reported: %v", name, observed)
		}
	}
	for name, broken := range map[string]error{
		"refused":          &quic.StreamError{Remote: true, ErrorCode: native.AdmissionDenied},
		"unknown code":     errors.Join(&quic.StreamError{Remote: true, ErrorCode: 7}, net.ErrClosed),
		"origin failed":    errors.Join(&quic.StreamError{Remote: true}, syscall.EIO),
		"connection lost":  errors.Join(&quic.IdleTimeoutError{}, net.ErrClosed),
		"idle alone":       &quic.IdleTimeoutError{},
		"peer reset us":    &quic.StatelessResetError{},
		"closed in error":  &quic.ApplicationError{Remote: true, ErrorCode: 7},
		"truncated stream": errors.Join(&quic.StreamError{Remote: true}, io.ErrUnexpectedEOF),
	} {
		observed, result = nil, broken
		if serveOneForTest(t, service, "private_tcp"); len(observed) != 1 {
			t.Fatalf("%s was not reported", name)
		}
	}
}
