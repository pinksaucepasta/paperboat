package derpquic

import (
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

func TestFailedCarrierIsLoggedOnceAndCleanEndsAreNot(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	previousLimit := streamFailures
	streamFailures = reporting.NewStreamFailureLog()
	logs, err := os.CreateTemp(t.TempDir(), "ends")
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	defer func() { slog.SetDefault(previous); streamFailures = previousLimit }()
	failures := func() []string {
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
