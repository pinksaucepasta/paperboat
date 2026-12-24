package edgehttp

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type failingAccepts struct {
	net.Listener
	failures atomic.Int32
	failure  error
}

func (l *failingAccepts) Accept() (net.Conn, error) {
	if l.failures.Add(-1) >= 0 {
		return nil, &net.OpError{Op: "accept", Err: l.failure}
	}
	return l.Listener.Accept()
}

// The public port of an edge outlives "too many open files", which once ended its listener while the process lived on.
// An error that stays ends the HTTP server, and with it the process (runtime.Assembly).
func TestThePublicPortOutlivesATemporaryAcceptError(t *testing.T) {
	for _, test := range []struct {
		name     string
		failure  error
		survives bool
	}{{"too many open files", syscall.EMFILE, true}, {"a broken socket", syscall.EBADF, false}} {
		t.Run(test.name, func(t *testing.T) {
			raw, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			failing := &failingAccepts{Listener: raw, failure: test.failure}
			failing.failures.Store(3)
			registry, err := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
			if err != nil {
				t.Fatal(err)
			}
			var reported atomic.Int32
			shared := newSharedTLSListener(failing, &takedownAuthority{}, registry, func(string) bool { return false }, "", nil, func(context.Context, string, error) { reported.Add(1) })
			server, ended := &http.Server{ReadHeaderTimeout: time.Second}, make(chan error, 1)
			go func() { ended <- server.Serve(shared) }()
			t.Cleanup(func() { _ = server.Close(); _ = raw.Close() })
			if !test.survives {
				select {
				case err := <-ended:
					if !errors.Is(err, test.failure) {
						t.Fatalf("the server ended with %v", err)
					}
				case <-time.After(30 * time.Second):
					t.Fatal("the server goes on without its port")
				}
				return
			}
			for deadline := time.Now().Add(30 * time.Second); failing.failures.Load() >= 0; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the listener stopped accepting")
				}
			}
			select {
			case <-shared.done:
				t.Fatal("the listener ended")
			case err := <-ended:
				t.Fatalf("the server ended: %v", err)
			default:
			}
			if reported.Load() != 3 {
				t.Errorf("reported %d of 3 errors", reported.Load())
			}
		})
	}
}
