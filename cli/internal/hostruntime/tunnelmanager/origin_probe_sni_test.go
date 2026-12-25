package tunnelmanager

import (
	"context"
	"crypto/tls"
	"net"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hoststate"
)

// The check made before a tunnel's first visitor must present the name visitors will: an app that picks its site by
// SNI refuses a nameless handshake (F7-08: the start probe sent no SNI).
func TestOriginProbeSendsThePublicNameAsSNI(t *testing.T) {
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
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = NetworkOriginProber{}.ProbeOrigin(ctx, hoststate.TunnelConfigRoute{ID: "route_sni", Protocol: "http", OriginScheme: "https", OriginAddress: listener.Addr().String(), MatchHostname: "app.example.test", TLSVerification: "system", ConnectTimeoutMs: 4000, DesiredState: "active"})
	select {
	case got := <-seen:
		if got != "app.example.test" {
			t.Fatalf("SNI = %q, want the public name", got)
		}
	case <-ctx.Done():
		t.Fatal("the origin saw no handshake")
	}
}
