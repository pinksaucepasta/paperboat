package native_test

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"github.com/pinksaucepasta/paperboat/shared/derpquic"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"

	"tailscale.com/envknob"
)

// linkedRelays starts two relays of one region that are linked with each other; stops[i] ends one.
func linkedRelays(t *testing.T, pub ed25519.PublicKey) (nodes []tailnet.RegionalNode, roots *x509.CertPool, stops []func()) {
	t.Helper()
	roots = x509.NewCertPool()
	now := time.Now().UTC().Truncate(time.Second)
	var servers []*derpquic.Server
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
	return nodes, roots, stops
}

// updatedMachine is a machine whose old and new pb serve one key during an update, and a computer that uses it, over linkedRelays only.
type updatedMachine struct {
	t                       *testing.T
	signer                  ed25519.PrivateKey
	keys                    testKeys
	roots                   *x509.CertPool
	clientTLS, machineTLS   *tls.Config
	client, machine         tailnet.NetworkBinding // the machine's with its keys
	clientDisco, machineKey string                 // discovery keys
	store                   config.ProfileStore    // both processes', as on a machine
	self                    tailnet.NetworkBinding
	clientAuthority         *tailnet.Authority
	clientOwner             *native.Owner
	issued                  time.Time // of the generation being told: both processes get the same answer
	step                    atomic.Int32
}

func newUpdatedMachine(t *testing.T, pub ed25519.PublicKey, signer ed25519.PrivateKey, roots *x509.CertPool, nodes []tailnet.RegionalNode) *updatedMachine {
	t.Helper()
	m := &updatedMachine{t: t, signer: signer, keys: testKeys{"native_test": pub}, roots: roots, issued: time.Now().UTC().Truncate(time.Second),
		store: config.ProfileStore{Path: shorttemp.Dir(t), Secrets: testSecrets{}}}
	var clientFP, machineFP string
	m.clientTLS, clientFP = testTLS(t, "loss-client")
	m.machineTLS, machineFP = testTLS(t, "loss-machine")
	m.client = tailnet.NetworkBinding{AccountID: "loss-pair", EndpointID: "loss-client", Role: "cli", EndpointGeneration: 1, QUICCertificateFingerprint: clientFP, VirtualAddress: "fd7a:115c:a1e0::81"}
	m.self = bindTestQUICKey(tailnet.NetworkBinding{AccountID: "loss-pair", EndpointID: "loss-machine", Role: "machine", MachineID: "loss-machine", EndpointGeneration: 1, MachineGeneration: 1, QUICCertificateFingerprint: machineFP, VirtualAddress: "fd7a:115c:a1e0::82"})
	m.clientAuthority = testAuthority(t, m.client, m.keys)
	m.client.WireGuardPublicKey, m.client.KeyGeneration = prepareBinding(t, m.clientAuthority)
	first := m.authority(1)
	m.machine = m.self
	m.machine.WireGuardPublicKey, m.machine.KeyGeneration = prepareBinding(t, first)
	var err error
	if m.clientDisco, err = m.clientAuthority.DiscoveryPublicKey(); err != nil {
		t.Fatal(err)
	}
	if m.machineKey, err = first.DiscoveryPublicKey(); err != nil {
		t.Fatal(err)
	}
	m.tell(m.clientAuthority, 1, nodes)
	if _, err := m.clientAuthority.ConfigureRegionalRelays(regionalTLS(m.clientTLS, roots)); err != nil {
		t.Fatal(err)
	}
	if m.clientOwner, err = native.NewOwner(native.Config{Authority: m.clientAuthority, TLS: m.clientTLS}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.clientOwner.Close() })
	return m
}

// authority is the one of the machine's process with this number.
func (m *updatedMachine) authority(number uint32) *tailnet.Authority {
	m.t.Helper()
	a, err := tailnet.NewAuthority(tailnet.AuthorityOptions{Store: m.store, Issuer: "https://api.example.test", Self: m.self, Keys: m.keys, Process: number})
	if err != nil {
		m.t.Fatal(err)
	}
	return a
}

// tell gives one engine what the server answers: its relays, and to the computer the machine's home, the first of them.
func (m *updatedMachine) tell(authority *tailnet.Authority, generation uint64, relays []tailnet.RegionalNode) {
	m.t.Helper()
	self, peer, direction, endpointTLS, disco := m.machine, m.client, "accept", m.machineTLS, m.machineKey
	if authority == m.clientAuthority {
		self, peer, direction, endpointTLS, disco = m.client, m.machine, "dial", m.clientTLS, m.clientDisco
	}
	c := testConfiguration(m.issued.Unix(), generation, self, peer, direction)
	if authority == m.clientAuthority {
		c.Peers[0].HomeRelay = relays[0].NodeID
	}
	applyTestConfiguration(m.t, authority, m.signer, c)
	applyRegionalAuthority(m.t, authority, m.signer, c, endpointTLS, disco, relays)
}

// serve starts the process with this number on relays.
func (m *updatedMachine) serve(number uint32, relays []tailnet.RegionalNode) (*tailnet.Authority, *native.Owner) {
	m.t.Helper()
	authority := m.authority(number)
	m.tell(authority, 1, relays)
	regions, err := authority.ConfigureRegionalRelays(regionalTLS(m.machineTLS, m.roots))
	if err != nil {
		m.t.Fatal(err)
	}
	owner, err := native.NewOwner(native.Config{Authority: authority, TLS: m.machineTLS})
	if err != nil {
		m.t.Fatal(err)
	}
	m.t.Cleanup(func() { _ = owner.Close() })
	startRelayEchoServer(m.t, owner, authority, regions[0])
	return authority, owner
}

// command is a stream that ends with its session, as a pb command does.
type command struct {
	net.Conn
	session *native.Session
}

func (c command) Close() error { return errors.Join(c.Conn.Close(), c.session.Close()) }

// open is a new command of the computer.
func (m *updatedMachine) open(within time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(m.t.Context(), within)
	defer cancel()
	descriptor, err := m.clientAuthority.Descriptor(m.machine.EndpointID)
	if err != nil {
		return nil, err
	}
	session, err := m.clientOwner.Dial(ctx, descriptor, m.machine.EndpointID, peerquic.ClassInteractive)
	if err != nil {
		return nil, err
	}
	header, err := streamauth.New("loss-op", "terminal", fmt.Sprintf("loss-stream-%d", m.step.Add(1)), "credential_terminal", time.Now().Add(2*time.Minute), 1<<20)
	if err != nil {
		return nil, errors.Join(err, session.Close())
	}
	stream, err := session.OpenAuthorized(ctx, header, "grant_test", "terminal")
	if err != nil {
		return nil, errors.Join(err, session.Close())
	}
	m.t.Cleanup(func() { _ = session.Close() })
	return command{stream, session}, nil
}

// answers reports whether what goes in at stream comes back.
func (m *updatedMachine) answers(stream net.Conn, within time.Duration) error {
	sent := fmt.Sprintf("step %03d", m.step.Add(1))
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

// Two linked relays in one region, and a machine with its old and its new pb during an update, on the same relay or each on its own. A
// stream open to the old pb goes on through the update, and when the relays change under it: one is lost, and the old pb is on the
// other one long after the new one, later than WireGuard waits before it makes a new session; or the two change places. A new
// command beside it works, and once the stream has ended a new one gets the new pb.
func TestNativeOpenStreamSurvivesAnUpdateWhileTheRelaysChange(t *testing.T) {
	if testing.Short() {
		t.Skip("real DERP QUIC integration")
	}
	const late = 17 * time.Second // REKEY_TIMEOUT + KEEPALIVE_TIMEOUT is 15 s
	for name, c := range map[string]struct {
		old, next   []int // the relays each process starts on
		lost        bool  // relay 0 is lost, else both stay
		oldB, nextB []int // the relays each has after that
		late        time.Duration
	}{
		"one relay for both is lost":      {old: []int{0}, next: []int{0}, lost: true, oldB: []int{1}, nextB: []int{1}, late: late},
		"the relay of the old pb is lost": {old: []int{0}, next: []int{1}, lost: true, oldB: []int{1}, nextB: []int{1}, late: late},
		"the two processes change places": {old: []int{0}, next: []int{1}, oldB: []int{1}, nextB: []int{0}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("IN_TS_TEST", "true")
			envknob.SetenvForTest(t, "TS_DEBUG_ALWAYS_USE_DERP", "true")
			pub, signer, _ := ed25519.GenerateKey(nil)
			nodes, roots, stops := linkedRelays(t, pub)
			relays := func(which []int) (list []tailnet.RegionalNode) {
				for _, i := range which {
					list = append(list, nodes[i])
				}
				return list
			}
			m := newUpdatedMachine(t, pub, signer, roots, nodes)
			old, _ := m.serve(1, relays(c.old))
			stream, err := m.open(20 * time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if err := m.answers(stream, 5*time.Second); err != nil {
				t.Fatal(err)
			}
			next, nextOwner := m.serve(2, relays(c.next))
			works := func(when string, within time.Duration) {
				t.Helper()
				if err := m.answers(stream, within); err != nil {
					t.Fatalf("%s: the open stream: %v", when, err)
				}
				beside, err := m.open(within)
				if err == nil {
					err = m.answers(beside, within)
				}
				if err != nil {
					t.Fatalf("%s: a new command: %v", when, err)
				}
				_ = beside.Close()
			}
			works("the new pb has started", 20*time.Second)

			left := nodes
			if c.lost {
				stops[0]()
				time.Sleep(3 * time.Second) // until the servers notice
				left = nodes[1:]
			}
			m.issued = time.Now().UTC().Truncate(time.Second)
			m.tell(next, 2, relays(c.nextB))
			m.tell(m.clientAuthority, 2, left)
			time.Sleep(c.late)
			m.tell(old, 2, relays(c.oldB))
			began := time.Now()
			works("the relays have changed", 30*time.Second)
			t.Logf("the open stream and a new command answered %s after the old pb learned of its relay", time.Since(began).Round(time.Millisecond))

			if nextOwner.OpenSessions() != 0 {
				t.Fatal("the computer uses both processes at once")
			}
			_ = stream.Close()
			for deadline := time.Now().Add(30 * time.Second); nextOwner.OpenSessions() == 0; {
				if time.Now().After(deadline) {
					t.Fatal("new commands still go to the old pb after the last stream there has ended")
				}
				time.Sleep(6 * time.Second) // a command within 5 s shares the connection of the one before
				if opened, err := m.open(10 * time.Second); err == nil {
					_ = opened.Close()
				}
			}
		})
	}
}
