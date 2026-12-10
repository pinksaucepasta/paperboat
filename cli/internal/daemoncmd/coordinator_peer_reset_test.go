package daemoncmd

import (
	"context"
	"net"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// forwardFaults runs one forward whose machine side fails as a peer's reset would, and returns every fault the
// real forward path recorded locally (the same Fault the Reporter then decides on).
func forwardFaults(t *testing.T, dial func(context.Context, string, int) (net.Conn, error)) []errorreport.Fault {
	t.Helper()
	var faults []errorreport.Fault
	defer errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) { faults = append(faults, f) })()
	c, err := NewCoordinator(CoordinatorConfig{DialMachine: dial, ConnectNameClient: func(context.Context) (guardedNameClient, error) { return &coordinatorNameClient{}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	local, app := net.Pipe()
	defer app.Close()
	c.forward(ctx, local, "machine", 8080)
	return faults
}

// A peer that resets the stream (TCP RST) is recorded locally on both the dial and the copy step, and is a fault
// the reporter keeps out of Sentry exceptions (errorreport.TestPeerResetsAreObservedNotExceptions sends it).
func TestCoordinatorForwardPeerResetIsObservedOnly(t *testing.T) {
	t.Run("copy", func(t *testing.T) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		go func() {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.(*net.TCPConn).SetLinger(0) // close sends RST
			_ = conn.Close()
		}()
		faults := forwardFaults(t, func(ctx context.Context, _ string, _ int) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", listener.Addr().String())
		})
		assertObservedReset(t, faults, "delivery")
	})
	t.Run("dial", func(t *testing.T) {
		faults := forwardFaults(t, func(context.Context, string, int) (net.Conn, error) {
			return nil, &net.OpError{Op: "read", Err: syscall.ECONNRESET}
		})
		assertObservedReset(t, faults, "peer_connect")
	})
}

func assertObservedReset(t *testing.T, faults []errorreport.Fault, stage string) {
	t.Helper()
	for _, f := range faults {
		if f.Code == "private_access_reset" && f.Stage == stage && f.Cause == "connection_reset" {
			if !errorreport.ObservedOnlyPeerReset(f) {
				t.Fatalf("peer reset would become a Sentry exception: %+v", f)
			}
			return
		}
	}
	t.Fatalf("no private_access_reset fault at stage %s recorded: %+v", stage, faults)
}
