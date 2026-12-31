package native_test

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/mesh"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"github.com/pinksaucepasta/paperboat/relay/derpquic"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"

	"tailscale.com/envknob"
)

// Two linked relays in one region, and a machine with its old and its new pb during an update, both homed on the first one. A
// stream open to the old pb goes on when the new one has started, and also when their relay goes away: the new pb is on the
// next relay first and answers there, seconds before the old one, whose session the computer keeps.
func TestNativeOpenStreamSurvivesAnUpdateAndTheLossOfTheSharedRelay(t *testing.T) {
	if testing.Short() {
		t.Skip("real DERP QUIC integration")
	}
	t.Setenv("IN_TS_TEST", "true")
	envknob.SetenvForTest(t, "TS_DEBUG_ALWAYS_USE_DERP", "true")
	pub, signer, _ := ed25519.GenerateKey(nil)
	keys := testKeys{"native_test": pub}
	clientTLS, clientFP := testTLS(t, "loss-client")
	machineTLS, machineFP := testTLS(t, "loss-machine")
	client := tailnet.NetworkBinding{AccountID: "loss-pair", EndpointID: "loss-client", Role: "cli", EndpointGeneration: 1, QUICCertificateFingerprint: clientFP, VirtualAddress: "fd7a:115c:a1e0::81"}
	machine := bindTestQUICKey(tailnet.NetworkBinding{AccountID: "loss-pair", EndpointID: "loss-machine", Role: "machine", MachineID: "loss-machine", EndpointGeneration: 1, MachineGeneration: 1, QUICCertificateFingerprint: machineFP, VirtualAddress: "fd7a:115c:a1e0::82"})
	clientAuthority := testAuthority(t, client, keys)
	store := config.ProfileStore{Path: shorttemp.Dir(t), Secrets: testSecrets{}} // both processes', as on a machine
	process := func(number uint32) *tailnet.Authority {
		t.Helper()
		a, err := tailnet.NewAuthority(tailnet.AuthorityOptions{Store: store, Issuer: "https://api.example.test", Self: machine, Keys: keys, Process: number})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	oldAuthority := process(1)
	client.WireGuardPublicKey, client.KeyGeneration = prepareBinding(t, clientAuthority)
	bound := machine
	bound.WireGuardPublicKey, bound.KeyGeneration = prepareBinding(t, oldAuthority)
	clientDisco, err := clientAuthority.DiscoveryPublicKey()
	if err != nil {
		t.Fatal(err)
	}
	machineDisco, err := oldAuthority.DiscoveryPublicKey()
	if err != nil {
		t.Fatal(err)
	}

	roots := x509.NewCertPool()
	now := time.Now().UTC().Truncate(time.Second)
	var nodes []tailnet.RegionalNode
	var servers []*derpquic.Server
	var stops []func()
	var peers []nodemesh.Peer
	for _, id := range []string{"a-relay", "b-relay"} {
		relayTLS, _ := testTLS(t, "localhost")
		leaf, err := x509.ParseCertificate(relayTLS.Certificates[0].Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		roots.AddCert(leaf)
		socket, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		relay, err := derpquic.NewServer(derpquic.Verifier{Issuer: "https://api.example.test", NodeID: id, NodeGeneration: 1, ProcessEpoch: "epoch", Keys: map[string]ed25519.PublicKey{"native_test": pub}})
		if err != nil {
			t.Fatal(err)
		}
		link, err := derpquic.NewMesh(derpquic.MeshConfig{Cert: tls.Certificate{Certificate: relayTLS.Certificates[0].Certificate, PrivateKey: relayTLS.Certificates[0].PrivateKey, Leaf: leaf}, RetryBase: 50 * time.Millisecond, RetryMax: 200 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		if err := relay.SetMesh(link); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- relay.Serve(ctx, socket, relayTLS) }()
		stopped := false
		stop := func() {
			if stopped {
				return
			}
			stopped = true
			cancel()
			_ = relay.Close()
			_ = socket.Close()
			<-done
			relay.Wait()
		}
		t.Cleanup(stop)
		port := uint16(socket.LocalAddr().(*net.UDPAddr).Port)
		nodes = append(nodes, tailnet.RegionalNode{NodeID: id, NodeGeneration: 1, ProcessEpoch: "epoch", Region: "test", FailureDomain: id, Roles: []string{"relay"}, Transports: []string{"derp_quic"}, EndpointHost: "127.0.0.1", EndpointQUICPort: port, State: "ready", ObservedAt: now.Unix(), ExpiresAt: now.Add(2 * time.Minute).Unix(), CapacityObservedAt: now.Unix()})
		peers = append(peers, nodemesh.Peer{NodeID: id, Region: "test", Host: "127.0.0.1", Port: port, SPKISHA256: nodemesh.SPKIPin(leaf)})
		servers, stops = append(servers, relay), append(stops, stop)
	}
	for i := range servers {
		if err := servers[1-i].SetMeshPeers([]nodemesh.Peer{peers[i]}); err != nil {
			t.Fatal(err)
		}
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if stats, _ := servers[0].MeshStats(); stats.Links == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the relays did not link")
		}
	}

	issued := now // of the generation being told: both processes get the same answer
	// tell gives one engine what the server answers: the relays that are left, and to the computer the machine's home.
	tell := func(authority *tailnet.Authority, generation uint64, left []tailnet.RegionalNode) {
		t.Helper()
		if authority == clientAuthority {
			c := testConfiguration(issued.Unix(), generation, client, bound, "dial")
			c.Peers[0].HomeRelay = left[0].NodeID
			applyTestConfiguration(t, authority, signer, c)
			applyRegionalAuthority(t, authority, signer, c, clientTLS, clientDisco, left)
			return
		}
		c := testConfiguration(issued.Unix(), generation, bound, client, "accept")
		applyTestConfiguration(t, authority, signer, c)
		applyRegionalAuthority(t, authority, signer, c, machineTLS, machineDisco, left)
	}
	tell(clientAuthority, 1, nodes)
	if _, err := clientAuthority.ConfigureRegionalRelays(regionalTLS(clientTLS, roots)); err != nil {
		t.Fatal(err)
	}
	clientOwner, err := native.NewOwner(native.Config{Authority: clientAuthority, TLS: clientTLS})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = clientOwner.Close() })
	serve := func(authority *tailnet.Authority) mesh.Addr {
		t.Helper()
		tell(authority, 1, nodes)
		regions, err := authority.ConfigureRegionalRelays(regionalTLS(machineTLS, roots))
		if err != nil {
			t.Fatal(err)
		}
		owner, err := native.NewOwner(native.Config{Authority: authority, TLS: machineTLS})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = owner.Close() })
		descriptor := startRelayEchoServer(t, owner, authority, regions[0])
		if home := authority.HomeRelay().NodeID; home != nodes[0].NodeID {
			t.Fatalf("homed on %q, want %q", home, nodes[0].NodeID)
		}
		return descriptor
	}
	open := func(within time.Duration) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(t.Context(), within)
		defer cancel()
		descriptor, err := clientAuthority.Descriptor(machine.EndpointID)
		if err != nil {
			return nil, err
		}
		session, err := clientOwner.Dial(ctx, descriptor, machine.EndpointID, peerquic.ClassInteractive)
		if err != nil {
			return nil, err
		}
		t.Cleanup(func() { _ = session.Close() })
		header, err := streamauth.New("loss-op", "terminal", "loss-stream", "credential_terminal", time.Now().Add(2*time.Minute), 1<<20)
		if err != nil {
			return nil, err
		}
		return session.OpenAuthorized(ctx, header, "grant_test", "terminal")
	}
	var step atomic.Int32
	answers := func(stream net.Conn, within time.Duration) error {
		sent := fmt.Sprintf("step %02d", step.Add(1))
		_ = stream.SetDeadline(time.Now().Add(within))
		if _, err := stream.Write([]byte(sent)); err != nil {
			return err
		}
		got := make([]byte, len(sent))
		if _, err := io.ReadFull(stream, got); err != nil {
			return err
		}
		if string(got) != sent {
			return fmt.Errorf("%q answered to %q", got, sent)
		}
		return nil
	}

	serve(oldAuthority)
	stream, err := open(20 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := answers(stream, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	nextAuthority := process(2)
	serve(nextAuthority)
	fresh, err := open(20 * time.Second)
	if err != nil {
		t.Fatalf("a new stream during the update: %v", err)
	}
	for name, s := range map[string]net.Conn{"open": stream, "new": fresh} {
		if err := answers(s, 5*time.Second); err != nil {
			t.Fatalf("the %s stream after the new pb started: %v", name, err)
		}
	}

	stops[0]()
	time.Sleep(mesh.SessionHeld + 2*time.Second) // until the servers notice, nothing is heard of the old pb
	issued = time.Now().UTC().Truncate(time.Second)
	tell(nextAuthority, 2, nodes[1:])
	tell(clientAuthority, 2, nodes[1:])
	asked := make(chan error, 1)
	go func() {
		s, err := open(20 * time.Second)
		if err == nil {
			err = answers(s, 10*time.Second)
		}
		asked <- err
	}()
	time.Sleep(2 * time.Second)
	tell(oldAuthority, 2, nodes[1:])
	lost := time.Now()
	if err := answers(stream, 30*time.Second); err != nil {
		t.Fatalf("the open stream after the shared relay was lost: %v", err)
	}
	t.Logf("the open stream answered %s after the old pb learned of the next relay", time.Since(lost).Round(time.Millisecond))
	if err := <-asked; err != nil {
		t.Errorf("a new stream after the shared relay was lost: %v", err)
	}
	if err := answers(stream, 5*time.Second); err != nil {
		t.Fatalf("the open stream after the new one: %v", err)
	}
	for name, a := range map[string]*tailnet.Authority{"old": oldAuthority, "new": nextAuthority} {
		if home := a.HomeRelay().NodeID; home != nodes[1].NodeID {
			t.Errorf("the %s pb is homed on %q", name, home)
		}
	}
}
