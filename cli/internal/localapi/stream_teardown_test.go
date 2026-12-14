package localapi

import (
	"context"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/quic-go/quic-go"
)

// endsWith reports reset once its pipe stops delivering, as a QUIC stream does after a cancel.
type endsWith struct {
	net.Conn
	reset error
}

func (c endsWith) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil {
		err = c.reset
	}
	return n, err
}

func TestPeerStreamCancelWithOwnStreamResetIsNotAFailure(t *testing.T) {
	for name, test := range map[string]struct {
		reset  error
		faults int
	}{
		"our own close":  {reset: &quic.StreamError{}},
		"our own abort":  {reset: &quic.StreamError{ErrorCode: native.StreamAborted}},
		"peer closed":    {reset: &quic.StreamError{Remote: true}},
		"no stdin EOF":   {reset: native.ErrInputEOFUnsupported},
		"access refused": {reset: &quic.StreamError{Remote: true, ErrorCode: native.AdmissionDenied}, faults: 1},
		"read failed":    {reset: syscall.EIO, faults: 1},
	} {
		t.Run(name, func(t *testing.T) {
			var faults []errorreport.Fault
			restore := errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) { faults = append(faults, f) })
			defer restore()
			local, localPeer := net.Pipe()
			remote, remotePeer := net.Pipe()
			defer localPeer.Close()
			defer remotePeer.Close()
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); bridgePeerStream(ctx, local, endsWith{Conn: remote, reset: test.reset}) }()
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("canceled stream did not finish")
			}
			if len(faults) != test.faults {
				t.Fatalf("faults=%d want %d: %+v", len(faults), test.faults, faults)
			}
		})
	}
}
