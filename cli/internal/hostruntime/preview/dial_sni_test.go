package preview

import (
	"context"
	"crypto/tls"
	"net"
	"testing"
	"time"
)

// An https preview origin on localhost or an IP literal is sent the preview's public name as SNI (Caddy and Traefik pick the
// site by it); a DNS-name origin keeps its own name. Found on a real device: the raw path sent no SNI at all (F7-08).
func TestPreviewHTTPSOriginGetsThePublicNameAsSNI(t *testing.T) {
	for _, test := range []struct {
		name    string
		address func(port string) string
		public  string
		want    string
	}{
		{"loopback ip", func(port string) string { return "127.0.0.1:" + port }, "app.example.test", "app.example.test"},
		{"localhost", func(port string) string { return "localhost:" + port }, "app.example.test", "app.example.test"},
		{"no public name", func(port string) string { return "127.0.0.1:" + port }, "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			seen := make(chan string, 1)
			go func() {
				connection, err := listener.Accept()
				if err != nil {
					return
				}
				defer connection.Close()
				_ = tls.Server(connection, &tls.Config{GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
					seen <- hello.ServerName
					return nil, context.Canceled // the handshake fails; only the name the client sent matters
				}}).Handshake()
			}()
			_, port, _ := net.SplitHostPort(listener.Addr().String())
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _ = dialPreviewOrigin(ctx, LeaseTarget{Scheme: "https", Address: test.address(port), PublicHost: test.public})
			select {
			case got := <-seen:
				if got != test.want {
					t.Fatalf("SNI = %q, want %q", got, test.want)
				}
			case <-ctx.Done():
				t.Fatal("the origin saw no handshake")
			}
		})
	}
}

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

// The checks made before a preview's first visitor must present the same name visitors will: an app that picks its
// site by SNI refuses a nameless handshake (F7-08: the carrier's start probe sent no SNI).
func TestPreviewStartProbeSendsThePublicNameAsSNI(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	identity := testPreviewCarrierIdentity(1)
	pair := newPreviewCarrierPair(t, ctx, identity)
	defer pair.close()
	hub, err := NewDataCarrierPreviewHub(ctx, DataCarrierPreviewHubConfig{Active: pair.active, Identity: identity})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	address, seen := sniListener(t)
	carrier, err := NewDataCarrierPreviewCarrier(DataCarrierPreviewCarrierConfig{Hub: hub, Identity: identity, OriginProbeInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	lease := Lease{ID: "preview_start_sni", Endpoint: "https://app.example.test", Target: LeaseTarget{Scheme: "https", Address: address}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = carrier.Run(ctx, lease, func(Lease) error { return nil })
	}()
	defer func() { cancel(); <-done }()
	select {
	case got := <-seen:
		if got != "app.example.test" {
			t.Fatalf("SNI = %q, want the public name", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the origin saw no handshake")
	}
}

func TestPreviewLazyProbeSendsThePublicNameAsSNI(t *testing.T) {
	address, seen := sniListener(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	carrier := &DataCarrierPreviewCarrier{routeID: "route_lazy_sni"}
	_ = carrier.probeLazyHTTP(ctx, Lease{Endpoint: "https://app.example.test", Target: LeaseTarget{Scheme: "https", Address: address}})
	select {
	case got := <-seen:
		if got != "app.example.test" {
			t.Fatalf("SNI = %q, want the public name", got)
		}
	case <-ctx.Done():
		t.Fatal("the origin saw no handshake")
	}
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
