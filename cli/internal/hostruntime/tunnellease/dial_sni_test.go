package tunnellease

import (
	"context"
	"crypto/tls"
	"net"
	"testing"
	"time"
)

// sniListener records the server name of every handshake an origin sees, then refuses it.
func sniListener(t *testing.T) (string, <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	seen := make(chan string, 16)
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer connection.Close()
				_ = tls.Server(connection, &tls.Config{GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
					seen <- hello.ServerName
					return nil, context.Canceled
				}}).Handshake()
			}()
		}
	}()
	return listener.Addr().String(), seen
}

// Before publishing there is no public name, so the CLI's "is anything there" check of a local https app connects
// only: no handshake, so a running app that requires SNI is not reported as down.
func TestCheckOriginOfALocalHTTPSAppDoesNotHandshakeWithoutAName(t *testing.T) {
	address, seen := sniListener(t)
	if err := (&LeaseObserverCarrier{}).CheckOrigin(context.Background(), LeaseTarget{Scheme: "https", Address: address}); err != nil {
		t.Fatalf("a listening app was reported down: %v", err)
	}
	select {
	case got := <-seen:
		t.Fatalf("handshake with SNI %q", got)
	case <-time.After(200 * time.Millisecond):
	}
}
