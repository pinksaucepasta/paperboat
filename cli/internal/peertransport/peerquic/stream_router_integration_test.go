package peerquic_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/quic-go/quic-go"
)

func TestStreamRouterServesHealthWithoutConsumingApplicationStream(t *testing.T) {
	client, server, closePair := routerSessionPair(t)
	defer closePair()
	router, err := peerquic.NewStreamRouter(server, peerquic.DevelopmentStreamRouterConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer router.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	payload := []byte("application-stream-prefix-and-private-payload")
	application, err := client.Connection.OpenStreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := application.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := application.Close(); err != nil {
		t.Fatal(err)
	}
	healthDone := make(chan error, 1)
	go func() {
		var nonce [16]byte
		copy(nonce[:], "router-health-ok")
		_, err := client.HealthExchange(ctx, nonce)
		healthDone <- err
	}()
	routed, err := router.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	received, err := io.ReadAll(routed)
	if err != nil {
		t.Fatal(err)
	}
	if err := routed.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(received, payload) {
		t.Fatalf("received=%q", received)
	}
	if err := <-healthDone; err != nil {
		t.Fatal(err)
	}
	if err := router.WaitInitialHealth(ctx); err != nil {
		t.Fatal(err)
	}
	var secondNonce [16]byte
	copy(secondNonce[:], "router-health-2")
	if _, err := client.HealthExchange(ctx, secondNonce); err != nil {
		t.Fatal(err)
	}
	if err := router.WaitHealthExchanges(ctx, 2); err != nil {
		t.Fatal(err)
	}
}

func TestStreamRouterReturnsHealthStreamCreditWhileApplicationStreamIsOpen(t *testing.T) {
	client, server, closePair := routerSessionPair(t)
	defer closePair()
	router, err := peerquic.NewStreamRouter(server, peerquic.DevelopmentStreamRouterConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer router.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	application, err := client.Connection.OpenStreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()
	if _, err := application.Write([]byte("application-stream-remains-open")); err != nil {
		t.Fatal(err)
	}
	routed, err := router.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer routed.Close()

	for sequence := range 80 {
		var nonce [16]byte
		nonce[0] = byte(sequence)
		if _, err := client.HealthExchange(ctx, nonce); err != nil {
			t.Fatalf("health exchange %d: %v", sequence+1, err)
		}
	}
	if err := router.WaitHealthExchanges(ctx, 64); err != nil {
		t.Fatal(err)
	}
}

func TestStreamRouterFailsClosedOnMalformedReservedHealthFrame(t *testing.T) {
	client, server, closePair := routerSessionPair(t)
	defer closePair()
	router, err := peerquic.NewStreamRouter(server, peerquic.DevelopmentStreamRouterConfig())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	stream, err := client.Connection.OpenStreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	malformed := make([]byte, 22)
	copy(malformed, []byte{'P', 'B', 'L', 'P', 99, 1})
	if _, err := stream.Write(malformed); err != nil {
		t.Fatal(err)
	}
	_ = stream.Close()
	if _, err := router.Accept(ctx); !errors.Is(err, peerquic.ErrStreamRouterProtocol) {
		t.Fatalf("accept error=%v", err)
	}
	if err := router.Close(); !errors.Is(err, peerquic.ErrStreamRouterProtocol) {
		t.Fatalf("close error=%v", err)
	}
}

func TestStreamRouterKeepsSessionAfterCanceledHealthProbe(t *testing.T) {
	client, server, closePair := routerSessionPair(t)
	defer closePair()
	router, err := peerquic.NewStreamRouter(server, peerquic.DevelopmentStreamRouterConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer router.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	stream, err := client.Connection.OpenStreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Write([]byte{'P', 'B', 'L', 'P'}); err != nil {
		t.Fatal(err)
	}
	stream.CancelRead(quic.StreamErrorCode(0x5042))
	stream.CancelWrite(quic.StreamErrorCode(0x5042))
	_ = stream.Close()

	var nonce [16]byte
	copy(nonce[:], "after-canceled-probe")
	if _, err := client.HealthExchange(ctx, nonce); err != nil {
		t.Fatalf("health exchange after canceled probe: %v", err)
	}
	if err := router.WaitInitialHealth(ctx); err != nil {
		t.Fatalf("router closed after canceled probe: %v", err)
	}
}

func TestStreamRouterCloseInterruptsBlockedConsumerAccept(t *testing.T) {
	_, server, closePair := routerSessionPair(t)
	defer closePair()
	router, err := peerquic.NewStreamRouter(server, peerquic.DevelopmentStreamRouterConfig())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	healthDone := make(chan error, 1)
	go func() {
		_, err := router.Accept(context.Background())
		done <- err
	}()
	go func() { healthDone <- router.WaitInitialHealth(context.Background()) }()
	if err := router.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("accept error=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("router close did not interrupt accept")
	}
	select {
	case err := <-healthDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("health readiness error=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("router close did not interrupt health readiness")
	}
}

// More concurrent new streams than classifiers wait for a classifier instead of failing the session,
// which tore down every live stream of the peer.
func TestStreamRouterQueuesStreamsBeyondItsClassifiers(t *testing.T) {
	client, server, closePair := routerSessionPair(t)
	defer closePair()
	config := peerquic.DevelopmentStreamRouterConfig()
	config.MaximumClassifiers = 1
	config.ClassificationLimit = 300 * time.Millisecond
	router, err := peerquic.NewStreamRouter(server, config)
	if err != nil {
		t.Fatal(err)
	}
	defer router.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stalled, err := client.Connection.OpenStreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close()
	if _, err := stalled.Write([]byte{'a'}); err != nil { // holds the only classifier until its limit
		t.Fatal(err)
	}
	routed, err := client.Connection.OpenStreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer routed.Close()
	if _, err := routed.Write(bytes.Repeat([]byte{'r'}, 32)); err != nil {
		t.Fatal(err)
	}
	accepted, err := router.Accept(ctx)
	if err != nil {
		t.Fatalf("the waiting stream was not routed: %v", err)
	}
	_ = accepted.Close()
	if err := client.Connection.Context().Err(); err != nil {
		t.Fatalf("session failed: %v", err)
	}
}

func routerSessionPair(t *testing.T) (*peerquic.Session, *peerquic.Session, func()) {
	return routerSessionPairForClass(t, peerquic.ClassInteractive)
}

func routerSessionPairForClass(t *testing.T, class peerquic.Class) (*peerquic.Session, *peerquic.Session, func()) {
	t.Helper()
	clientTLS, serverTLS := probeTLSConfigs(t)
	clientConn, serverConn := net.Pipe()
	listener, err := peerquic.ListenPacket(pipeSocket(t, serverConn), serverTLS, peerquic.DevelopmentSessionConfig(class))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	accepted := make(chan *peerquic.Session, 1)
	acceptErr := make(chan error, 1)
	go func() {
		session, err := listener.Accept(ctx)
		if err != nil {
			acceptErr <- err
			return
		}
		accepted <- session
	}()
	client, err := peerquic.DialPacket(ctx, pipeSocket(t, clientConn), clientTLS, peerquic.DevelopmentSessionConfig(class))
	if err != nil {
		cancel()
		_ = listener.Close()
		t.Fatal(err)
	}
	var server *peerquic.Session
	select {
	case server = <-accepted:
	case err := <-acceptErr:
		cancel()
		_ = client.Close()
		_ = listener.Close()
		t.Fatal(err)
	case <-ctx.Done():
		_ = client.Close()
		_ = listener.Close()
		t.Fatal(ctx.Err())
	}
	return client, server, func() {
		cancel()
		_ = client.Close()
		_ = server.Close()
		_ = listener.Close()
	}
}

func TestStreamRouterShutdownDistinguishesGracefulPeerCloseFromRejection(t *testing.T) {
	for _, code := range []quic.ApplicationErrorCode{0, 7} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			client, server, cleanup := routerSessionPair(t)
			defer cleanup()
			router, err := peerquic.NewStreamRouter(server, peerquic.DevelopmentStreamRouterConfig())
			if err != nil {
				t.Fatal(err)
			}
			stopped := make(chan error, 1)
			go func() { _, err := router.Accept(t.Context()); stopped <- err }()
			if err := client.Connection.CloseWithError(code, ""); err != nil {
				t.Fatal(err)
			}
			select {
			case <-stopped:
			case <-time.After(time.Second):
				t.Fatal("peer close did not stop router")
			}
			err = router.Close()
			if code == 0 && err != nil {
				t.Fatal("graceful peer close became an owner shutdown failure", err)
			}
			if code != 0 && err == nil {
				t.Fatal("peer application rejection was hidden")
			}
		})
	}
}
