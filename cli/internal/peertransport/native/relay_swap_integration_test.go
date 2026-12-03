package native_test

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"io"
	"net"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/relay/derpquic"
)

// relaySwapPause is the longest a relayed session may stall while pbh swaps the relay image that carries it.
const relaySwapPause = time.Second

// pbh swaps a relay image with docker stop: the relay process gets SIGTERM. Two peers whose session runs through the
// selected relay, with the other relay as backup, must carry data again (a round trip, both directions) within
// relaySwapPause of the shutdown. "old_order" is the shutdown before DrainAnnounced (drain 5 s, then exit), logged as
// the baseline; "drain_announced" is paperboat-relay's SIGTERM path and is asserted.
func TestNativeRelayImageSwapPausesASessionAtMostOneSecond(t *testing.T) {
	if testing.Short() {
		t.Skip("real two-node DERP/QUIC integration")
	}
	t.Run("old_order", func(t *testing.T) {
		pause := measureRelaySwap(t, func(r *derpquic.Server, stop func()) {
			r.Drain(time.Now().Add(5 * time.Second))
			time.Sleep(5 * time.Second)
			stop()
		}, nil)
		t.Logf("old order: session paused %v", pause.Round(time.Millisecond))
	})
	t.Run("drain_announced", func(t *testing.T) {
		pause := measureRelaySwap(t, func(r *derpquic.Server, stop func()) {
			r.DrainAnnounced(t.Context(), func(context.Context) error { return nil })
		}, func(stop func()) {
			time.Sleep(5 * time.Second) // paperboat-relay keeps refusing redials until its 5 s shutdown timer, then exits
			stop()
		})
		t.Logf("drain announced: session paused %v", pause.Round(time.Millisecond))
		if pause > relaySwapPause {
			t.Fatalf("session paused %v across the relay swap, want at most %v", pause, relaySwapPause)
		}
	})
}

// end ends the carriers (and for the old order the process); exit, when set, runs the rest of the process's
// shutdown concurrently with the measurement.
func measureRelaySwap(t *testing.T, end func(*derpquic.Server, func()), exit func(func())) time.Duration {
	t.Setenv("IN_TS_TEST", "true")
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	pub, signer, _ := ed25519.GenerateKey(nil)
	clientTLS, clientFP := testTLS(t, "swap-client")
	serverTLS, serverFP := testTLS(t, "swap-server")
	clientBinding := tailnet.NetworkBinding{AccountID: "swap", EndpointID: "swap-client", Role: "cli", EndpointGeneration: 1, QUICCertificateFingerprint: clientFP, VirtualAddress: "fd7a:115c:a1e0::51"}
	serverBinding := tailnet.NetworkBinding{AccountID: "swap", EndpointID: "swap-server", Role: "machine", MachineID: "swap-server", EndpointGeneration: 1, MachineGeneration: 1, QUICCertificateFingerprint: serverFP, VirtualAddress: "fd7a:115c:a1e0::52"}
	clientAuthority := testAuthority(t, clientBinding, testKeys{"native_test": pub}, &regionalDirectBlock{})
	serverAuthority := testAuthority(t, serverBinding, testKeys{"native_test": pub}, &regionalDirectBlock{})
	clientBinding.WireGuardPublicKey, clientBinding.KeyGeneration = prepareBinding(t, clientAuthority)
	serverBinding.WireGuardPublicKey, serverBinding.KeyGeneration = prepareBinding(t, serverAuthority)
	clientDisco, err := clientAuthority.DiscoveryPublicKey()
	if err != nil {
		t.Fatal(err)
	}
	serverDisco, err := serverAuthority.DiscoveryPublicKey()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	clientConfig := testConfiguration(now.Unix(), 1, clientBinding, serverBinding, "dial")
	serverConfig := testConfiguration(now.Unix(), 1, serverBinding, clientBinding, "accept")
	applyTestConfiguration(t, clientAuthority, signer, clientConfig)
	applyTestConfiguration(t, serverAuthority, signer, serverConfig)

	relayTLS, _ := testTLS(t, "localhost")
	cert, _ := x509.ParseCertificate(relayTLS.Certificates[0].Certificate[0])
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	type relay struct {
		server *derpquic.Server
		node   tailnet.RegionalNode
		stop   func()
	}
	start := func(id string) relay {
		pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		r, err := derpquic.NewServer(derpquic.Verifier{Issuer: "https://api.example.test", NodeID: id, NodeGeneration: 1, ProcessEpoch: "epoch-" + id, Keys: map[string]ed25519.PublicKey{"native_test": pub}})
		if err != nil {
			t.Fatal(err)
		}
		rctx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- r.Serve(rctx, pc, relayTLS) }()
		stopped := false
		shutdown := func() {
			if stopped {
				return
			}
			stopped = true
			stop()
			_ = r.Close()
			_ = pc.Close()
			<-done
			r.Wait()
		}
		t.Cleanup(shutdown)
		port := pc.LocalAddr().(*net.UDPAddr).Port
		return relay{server: r, stop: shutdown, node: tailnet.RegionalNode{NodeID: id, NodeGeneration: 1, ProcessEpoch: "epoch-" + id, Region: "test", FailureDomain: "rack-" + id, Roles: []string{"relay"}, Transports: []string{"derp_quic"}, EndpointHost: "127.0.0.1", EndpointQUICPort: uint16(port), State: "ready", ObservedAt: now.Unix(), ExpiresAt: now.Add(90 * time.Second).Unix(), CapacityUsed: 1, CapacityObservedAt: now.Unix()}}
	}
	relays := map[string]relay{}
	for _, id := range []string{"swap-a", "swap-b"} {
		relays[id] = start(id)
	}
	nodes := []tailnet.RegionalNode{relays["swap-a"].node, relays["swap-b"].node}
	applyRegionalAuthority(t, clientAuthority, signer, clientConfig, clientTLS, clientDisco, nodes)
	applyRegionalAuthority(t, serverAuthority, signer, serverConfig, serverTLS, serverDisco, nodes)
	if _, err = clientAuthority.ConfigureRegionalRelays(regionalTLS(clientTLS, roots)); err != nil {
		t.Fatal(err)
	}
	serverRegions, err := serverAuthority.ConfigureRegionalRelays(regionalTLS(serverTLS, roots))
	if err != nil {
		t.Fatal(err)
	}
	clientOwner, _ := native.NewOwner(native.Config{Authority: clientAuthority, TLS: clientTLS})
	defer clientOwner.Close()
	serverOwner, _ := native.NewOwner(native.Config{Authority: serverAuthority, TLS: serverTLS})
	defer serverOwner.Close()
	descriptor := startRelayEchoServer(t, serverOwner, serverAuthority, serverRegions[0])
	dialCtx, stopDial := context.WithTimeout(ctx, 10*time.Second)
	session, err := clientOwner.Dial(dialCtx, descriptor, serverBinding.EndpointID, peerquic.ClassInteractive)
	stopDial()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer session.Close()
	assertRegionalBytes(t, ctx, session, "before-swap")
	// Both relays selected and both peers agreeing on the carrier: the steady state a swap interrupts.
	var carrier string
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		c, s := clientAuthority.RegionalStatus(), serverAuthority.RegionalStatus()
		if c.NodeID != "" && c.NodeID == s.NodeID && c.Redundancy == tailnet.RedundancyAvailable {
			carrier = c.NodeID
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("peers never settled on one relay with a backup: client=%+v server=%+v", c, s)
		}
	}
	assertRegionalBytes(t, ctx, session, "settled")
	began := time.Now()
	end(relays[carrier].server, relays[carrier].stop)
	// Measure only once the old relay holds no carrier (and, draining or stopped, admits none): the round trip crosses the backup.
	for relays[carrier].server.Snapshot().Connections != 0 {
		time.Sleep(time.Millisecond)
	}
	if exit != nil {
		exited := make(chan struct{})
		go func() { defer close(exited); exit(relays[carrier].stop) }()
		defer func() { <-exited }()
	}
	// One round trip (client to server and back) on the existing session after the relay is gone.
	h, _ := streamauth.New("swap-op", "terminal", "swap-stream", "credential_terminal", time.Now().Add(time.Minute), 1<<20)
	s, err := session.OpenAuthorized(ctx, h, "grant_test", "terminal")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_ = s.SetDeadline(time.Now().Add(30 * time.Second))
	if _, err = s.Write([]byte("after-swap")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len("after-swap"))
	if _, err = io.ReadFull(s, got); err != nil || string(got) != "after-swap" {
		t.Fatalf("bytes after the swap=%q err=%v (client=%+v server=%+v)", got, err, clientAuthority.RegionalStatus(), serverAuthority.RegionalStatus())
	}
	pause := time.Since(began)
	return pause
}
