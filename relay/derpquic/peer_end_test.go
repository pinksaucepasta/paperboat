package derpquic

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/quic-go/quic-go"
	"tailscale.com/types/key"
)

func TestPeerEndFailureCoversBothTransports(t *testing.T) {
	for _, c := range []struct {
		err    error
		reason string
	}{
		{io.EOF, ""},
		{websocket.CloseError{Code: websocket.StatusNormalClosure}, ""},
		{websocket.CloseError{Code: websocket.StatusGoingAway}, ""},
		{websocket.CloseError{Code: 4002}, "peer_closed_with_error"},
		{&quic.ApplicationError{Remote: true, ErrorCode: 2}, "peer_closed_with_error"},
		{&quic.IdleTimeoutError{}, "idle_timeout"},
	} {
		failure, failed := peerEndFailure(c.err)
		if failed != (c.reason != "") || failure.Reason != c.reason {
			t.Errorf("peerEndFailure(%v) = %q, %v; want %q", c.err, failure.Reason, failed, c.reason)
		}
	}
}

// The lease closes a carrier whose connection has just broken, often before the read loop sees the error: that
// close must not pass the break off as this relay's own doing. A revocation closes a live carrier, and is.
func TestLeaseCloseKeepsTheBreakThatEndedTheCarrier(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(&quic.ApplicationError{Remote: true, ErrorCode: 7})
	broken := &peerConn{ctx: ctx, closeFn: func(uint64, string) {}}
	_ = broken.Close()
	if failure := broken.ended.failure.Load(); failure == nil || failure.Reason != "peer_closed_with_error" || failure.Code != 7 {
		t.Errorf("a broken carrier's failure = %v", failure)
	}
	revoked := &peerConn{ctx: context.Background(), closeFn: func(uint64, string) {}}
	_ = revoked.Close()
	revoked.fail(&quic.IdleTimeoutError{})
	if failure := revoked.ended.failure.Load(); failure != nil {
		t.Errorf("a revoked carrier's failure = %v", failure)
	}
}

// captureFailureLines collects the failure lines written during the test, with a fresh rate limit.
func captureFailureLines(t *testing.T) func() []string {
	t.Helper()
	logs, err := os.CreateTemp(t.TempDir(), "ends")
	if err != nil {
		t.Fatal(err)
	}
	previousLimit, previous := streamFailures, slog.Default()
	streamFailures = reporting.NewStreamFailureLog()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previous)
		streamFailures = previousLimit
		_ = logs.Close()
	})
	return func() []string {
		data, err := os.ReadFile(logs.Name())
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for _, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, "msg="+reporting.StreamFailedMessage) {
				lines = append(lines, line)
			}
		}
		return lines
	}
}

// breaksAfterReady authenticates, and its connection is gone, with cause, by the time the ready frame is written.
type breaksAfterReady struct {
	nullStream
	input *bytes.Reader
	broke func()
}

func (s breaksAfterReady) Read(b []byte) (int, error)  { return s.input.Read(b) }
func (s breaksAfterReady) Write(b []byte) (int, error) { s.broke(); return len(b), nil }

// A carrier that breaks between its ready frame and the admission of its lifetime fails that admission too: its
// line must still name the break, not pass it off as this relay's refusal.
func TestCarrierThatBreaksRightAfterReadyIsLogged(t *testing.T) {
	for name, c := range map[string]struct {
		cause error
		lines int
	}{
		"failed": {&quic.ApplicationError{Remote: true, ErrorCode: 7}, 1},
		"closed": {&quic.ApplicationError{Remote: true}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			s, err := NewServer(f.verifier)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			cert := certificate(t)
			var auth bytes.Buffer
			if err := writeFrame(&auth, frameAuth, []byte(f.token(f.grant(key.NewNode().Public(), cert, "early-endpoint")))); err != nil {
				t.Fatal(err)
			}
			failures := captureFailureLines(t)
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			s.servePeer(&peerConn{
				stream: breaksAfterReady{input: bytes.NewReader(auth.Bytes()), broke: func() { cancel(c.cause) }},
				ctx:    ctx, cancel: func() { cancel(nil) }, tlsState: tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert.Leaf}},
				rate: newBudget(carrierBytesPerSecond), out: newSendQueue(), control: make(chan controlFrame, 8),
			})
			lines := failures()
			if len(lines) != c.lines {
				t.Fatalf("failed-stream lines = %v, want %d", lines, c.lines)
			}
			if c.lines == 1 && !strings.Contains(lines[0], "reason=peer_closed_with_error") {
				t.Errorf("line = %s", lines[0])
			}
		})
	}
}

func TestFailedCarrierIsLoggedOnceAndCleanEndsAreNot(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	failures := captureFailureLines(t)
	gone := func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.connections) == 0 }
	connected := func(endpoint string) (*Client, Grant) {
		cert := certificate(t)
		grant := f.grant(key.NewNode().Public(), cert, endpoint)
		client := f.client(address, cert, grant)
		connect(t, client)
		return client, grant
	}

	// A client that closes, and a carrier the relay revokes, are normal ends.
	clean, _ := connected("clean-endpoint")
	if err := clean.Close(); err != nil {
		t.Fatal(err)
	}
	eventually(t, gone)
	_, revoked := connected("revoked-endpoint")
	if err := s.Revoke(revoked.AccountID, revoked.EndpointID, revoked.Generation+1); err != nil {
		t.Fatal(err)
	}
	eventually(t, gone)
	// Wait for both handlers to have returned, which is after any line they write.
	if got := failures(); len(got) != 0 {
		t.Fatalf("normal ends logged: %v", got)
	}

	broken, grant := connected("broken-endpoint")
	broken.mu.Lock()
	conn := broken.current.conn
	broken.mu.Unlock()
	_ = conn.CloseWithError(7, "client failed")
	eventually(t, func() bool { return len(failures()) > 0 })
	eventually(t, gone)
	s.Close()
	s.Wait()
	lines := failures()
	if len(lines) != 1 {
		t.Fatalf("failed-stream lines = %v", lines)
	}
	for _, want := range []string{"level=WARN", "stream=relay_peer", "endpoint_id=" + grant.EndpointID, "account_id=" + grant.AccountID, "reason=peer_closed_with_error", "close_code=7", "transport=quic", "duration_ms="} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("line missing %q: %s", want, lines[0])
		}
	}
}
