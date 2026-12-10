package native_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/mesh"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/quic-go/quic-go"
	"tailscale.com/tailcfg"
	"tailscale.com/tstest/integration"
)

func TestNativeNewHandshakeRecoversPacketLossWithoutClosingAdmittedPeer(t *testing.T) {
	for _, live := range []bool{false, true} {
		name := "IdleClientKept"
		if live {
			name = "LiveClientReused"
		}
		t.Run(name, func(t *testing.T) { testNativeLostHandshake(t, live, false) })
	}
}

func TestConcurrentNativeDialsRecoverRestartedPeer(t *testing.T) {
	testNativeLostHandshake(t, false, true)
}

// The server never gets the client's Finished, so it never accepts the association the client already completed. Its
// streams waited out the two-minute idle timeout, and DialShared kept handing it out.
func TestNativeAssociationTheServerNeverConfirmedIsDroppedAndReplaced(t *testing.T) {
	testNativeLostHandshake(t, false, false, true)
}

func testUnconfirmedAssociation(t *testing.T, ctx context.Context, owner *native.Owner, address mesh.Addr, flows *atomic.Int32) {
	t.Helper()
	open := func() (*native.Session, net.Conn) {
		t.Helper()
		session, err := owner.DialShared(ctx, address, "machine_test", peerquic.ClassInteractive)
		if err != nil {
			t.Fatal(err)
		}
		stream, err := session.Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := stream.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		return session, stream
	}
	started := time.Now()
	first, stream := open()
	defer first.Close() // held throughout: a later caller must not be given the dropped association
	// Dial does not wait for the confirmation: it returned long before the bound.
	if took := time.Since(started); took >= 4*time.Second {
		t.Fatalf("dial waited %s", took)
	}
	_, err := stream.Read(make([]byte, 1))
	if !errors.Is(err, quic.ErrTransportClosed) || !strings.Contains(err.Error(), "try again") {
		t.Fatalf("stream on the unconfirmed association: %v after %s", err, time.Since(started))
	}
	var lostConnection *native.ReconnectRequiredError
	if !errors.As(err, &lostConnection) {
		t.Fatalf("an unconfirmed association must ask to reconnect: %v", err)
	}
	second, replacement := open()
	defer second.Close()
	if _, err := io.ReadFull(replacement, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	// The healthy association outlives the bound.
	time.Sleep(12 * time.Second)
	if err := replacement.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := replacement.Write([]byte("y")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(replacement, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if flows.Load() != 2 {
		t.Fatalf("wanted the unconfirmed flow and its replacement; got %d", flows.Load())
	}
}

// P-15: a loaded host answered every first flight 1.35 s late, longer than a dial attempt's 1 s handshake silence, so
// every retry lost and the dial never connected. A retry waits for the handshake until the dial's deadline: the first
// flow is cut at 1 s, the second completes.
func TestNativeHandshakeSlowerThanOneSecondConnectsWithinTheDeadline(t *testing.T) {
	testNativeLostHandshake(t, false, false, false, false, true)
}

// A retry's longer handshake wait is bounded (P-15 review): when the listener misses the first retry's flow too, a
// third flow follows well inside the dial's deadline instead of the retry waiting the deadline out in silence.
func TestNativeLostRetryFlowIsFollowedByAnotherWithinTheDeadline(t *testing.T) {
	testNativeLostHandshake(t, false, false, false, false, false, true)
}

// A healthy association on a slow path (800 ms round trip) is not cut by the confirmation watch.
func TestNativeSlowAssociationOutlivesTheConfirmationWatch(t *testing.T) {
	testNativeLostHandshake(t, false, false, false, true)
}

// delayedPackets holds each datagram the server receives for delay, keeping order.
type delayedPackets struct {
	peerquic.PacketSocket
	queue chan delayedPacket
}

type delayedPacket struct {
	data []byte
	from net.Addr
	due  time.Time
	err  error
}

func delayPackets(socket peerquic.PacketSocket, delay time.Duration) delayedPackets {
	delayed := delayedPackets{socket, make(chan delayedPacket, 4096)}
	go func() {
		for {
			buffer := make([]byte, 2048)
			count, from, err := socket.ReadFrom(buffer)
			delayed.queue <- delayedPacket{buffer[:count], from, time.Now().Add(delay), err}
			if err != nil {
				return
			}
		}
	}()
	return delayed
}

func (d delayedPackets) ReadFrom(buffer []byte) (int, net.Addr, error) {
	packet := <-d.queue
	if packet.err != nil {
		d.queue <- packet
		return 0, nil, packet.err
	}
	time.Sleep(time.Until(packet.due))
	return copy(buffer, packet.data), packet.from, nil
}

// onlyInitialPackets delivers the client's first flight and loses every datagram that carries a later packet.
type onlyInitialPackets struct{ peerquic.PacketSocket }

func (c onlyInitialPackets) ReadFrom(buffer []byte) (int, net.Addr, error) {
	for {
		count, from, err := c.PacketSocket.ReadFrom(buffer)
		if err != nil || initialOnly(buffer[:count]) {
			return count, from, err
		}
	}
}

// initialOnly reports a QUIC v1 datagram holding one Initial packet and at most padding (RFC 9000 section 17.2.2).
func initialOnly(packet []byte) bool {
	if len(packet) < 7 || packet[0]&0xb0 != 0x80 {
		return false
	}
	at := 5
	for range 2 { // destination and source connection IDs
		if at >= len(packet) {
			return false
		}
		at += 1 + int(packet[at])
	}
	varint := func() int {
		if at >= len(packet) || at+1<<(packet[at]>>6) > len(packet) {
			at = len(packet) + 1
			return 0
		}
		size, value := 1<<(packet[at]>>6), int(packet[at]&0x3f)
		for _, next := range packet[at+1 : at+size] {
			value = value<<8 | int(next)
		}
		at += size
		return value
	}
	token := varint()
	at += token
	length := varint()
	at += length
	return at == len(packet) || at < len(packet) && packet[at] == 0
}

func testNativeLostHandshake(t *testing.T, live, restart bool, unconfirmed ...bool) {
	slow := len(unconfirmed) > 1 && unconfirmed[1]
	everySlow := len(unconfirmed) > 2 && unconfirmed[2] // every flow's server reads 1.3 s late
	twoLost := len(unconfirmed) > 3 && unconfirmed[3]   // the first flow and the first retry's flow are both lost
	t.Setenv("IN_TS_TEST", "true")
	regions := integration.RunDERPAndSTUN(t, func(string, ...any) {}, "127.0.0.1")
	public, signer, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientTLS, clientFingerprint := testTLS(t, "cli")
	serverTLS, serverFingerprint := testTLS(t, "machine")
	client := tailnet.NetworkBinding{AccountID: "account_test", EndpointID: "cli_test", Role: "cli", EndpointGeneration: 1, QUICCertificateFingerprint: clientFingerprint, VirtualAddress: "fd7a:115c:a1e0::1"}
	machine := tailnet.NetworkBinding{AccountID: "account_test", EndpointID: "machine_test", Role: "machine", MachineID: "machine_test", EndpointGeneration: 1, MachineGeneration: 1, QUICCertificateFingerprint: serverFingerprint, VirtualAddress: "fd7a:115c:a1e0::2"}
	sender := testAuthority(t, client, testKeys{"native_test": public})
	receiver := testAuthority(t, machine, testKeys{"native_test": public})
	client.WireGuardPublicKey, client.KeyGeneration = prepareBinding(t, sender)
	machine.WireGuardPublicKey, machine.KeyGeneration = prepareBinding(t, receiver)
	now := time.Now().Unix()
	applyTestConfiguration(t, sender, signer, testConfiguration(now, 1, client, machine, "dial"))
	applyTestConfiguration(t, receiver, signer, testConfiguration(now, 1, machine, client, "accept"))
	serverTLS.ClientAuth = tls.RequireAnyClientCert
	serverTLS.VerifyConnection = func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) != 1 {
			return errors.New("missing fixture client certificate")
		}
		fingerprint := sha256.Sum256(state.PeerCertificates[0].Raw)
		if hex.EncodeToString(fingerprint[:]) != clientFingerprint {
			return errors.New("wrong fixture client certificate")
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	lost := int32(1)
	if live {
		lost = 2
	}
	if restart {
		lost = 0
	}
	unfinished := len(unconfirmed) > 0 && unconfirmed[0]
	var halfLost, slowFlow int32
	if slow {
		lost, slowFlow = 0, 1
	}
	wantFlows := lost + 1
	if everySlow {
		lost, slowFlow, wantFlows = 0, -1, 2
	}
	if unfinished {
		lost, halfLost = 0, 1
	}
	lostFlows := []int32{lost}
	if twoLost {
		lostFlows, wantFlows = []int32{1, 2}, 3
	}
	address, flows, failures, stop := listenWithHalfLostHandshake(t, ctx, receiver, regions.Regions[1], serverTLS, halfLost, slowFlow, lostFlows...)
	defer stop()
	owner, err := native.NewOwner(native.Config{Authority: sender, TLS: clientTLS})
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if restart {
		testConcurrentRestart(t, ctx, owner, receiver, regions.Regions[1], serverTLS, address, stop)
		return
	}
	var stream net.Conn
	if live {
		first, err := owner.Dial(ctx, address, "machine_test", peerquic.ClassInteractive)
		if err != nil {
			t.Fatal(err)
		}
		defer first.Close()
		stream, err = first.Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
	}
	exchange := func(value string) {
		t.Helper()
		if err := stream.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := stream.Write([]byte(value)); err != nil {
			t.Fatal(err)
		}
		response := make([]byte, len(value))
		if _, err := io.ReadFull(stream, response); err != nil || string(response) != value {
			t.Fatalf("admitted peer lost its byte stream: %v", err)
		}
	}
	if live {
		exchange("before-loss")
	}
	cached, err := sender.Client(address, "machine_test")
	if err != nil {
		t.Fatal(err)
	}
	if slow {
		session, err := owner.Dial(ctx, address, "machine_test", peerquic.ClassInteractive)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		stream, err = session.Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		exchange("first")
		time.Sleep(13 * time.Second)
		exchange("after-the-bound")
		if flows.Load() != 1 {
			t.Fatalf("slow association was replaced: %d flows", flows.Load())
		}
		return
	}
	if unfinished {
		testUnconfirmedAssociation(t, ctx, owner, address, flows)
		return
	}
	dialStarted := time.Now()
	second, dialErr := owner.Dial(ctx, address, "machine_test", peerquic.ClassInteractive)
	if twoLost && dialErr == nil && time.Since(dialStarted) > 15*time.Second {
		t.Fatalf("the third flow connected only after %v", time.Since(dialStarted))
	}
	if live {
		exchange("after-loss")
	}
	if dialErr != nil {
		var idle *quic.IdleTimeoutError
		if !errors.As(dialErr, &idle) {
			t.Fatalf("unexpected new-handshake failure: %v", dialErr)
		}
		t.Fatalf("a lost new handshake was not recovered while the admitted peer survived: %v", dialErr)
	}
	defer second.Close()
	again, err := sender.Client(address, "machine_test")
	// A failed attempt keeps its client and path for the retry (P-15: rebuilding them per attempt never converged under
	// load), whether or not a live flow owns it.
	if err != nil || again != cached {
		t.Fatal("a lost handshake replaced the warm client", err)
	}
	if flows.Load() != wantFlows {
		t.Fatalf("wanted %d flows including one lost and one replacement; got %d", wantFlows, flows.Load())
	}
	select {
	case err := <-failures:
		t.Fatal(err)
	default:
	}
}

func listenWithLostHandshake(t *testing.T, parent context.Context, receiver *tailnet.Authority, region *tailcfg.DERPRegion, serverTLS *tls.Config, lost ...int32) (mesh.Addr, *atomic.Int32, <-chan error, func()) {
	t.Helper()
	return listenWithHalfLostHandshake(t, parent, receiver, region, serverTLS, 0, 0, lost...)
}

// listenWithHalfLostHandshake also lets the halfLost flow deliver only its first flight, and delays the slow one (every
// flow when slowFlow is negative).
func listenWithHalfLostHandshake(t *testing.T, parent context.Context, receiver *tailnet.Authority, region *tailcfg.DERPRegion, serverTLS *tls.Config, halfLost, slowFlow int32, lost ...int32) (mesh.Addr, *atomic.Int32, <-chan error, func()) {
	t.Helper()
	server, err := receiver.Listen(region)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(parent)
	var workers sync.WaitGroup
	var flows atomic.Int32
	failures := make(chan error, 16)
	report := func(err error) {
		if err != nil && ctx.Err() == nil {
			select {
			case failures <- err:
			default:
			}
		}
	}
	workers.Add(1)
	go func() {
		defer workers.Done()
		for {
			socket, err := server.Accept(ctx)
			if err != nil {
				report(err)
				return
			}
			ordinal := flows.Add(1)
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer socket.Close()
				stop := context.AfterFunc(ctx, func() { _ = socket.Close() })
				defer stop()
				// Lose only the next association's datagrams. The already admitted
				// association and all later UDP flows continue using the real peer engine.
				if slices.Contains(lost, ordinal) {
					buffer := make([]byte, 2048)
					for {
						if _, _, err := socket.ReadFrom(buffer); err != nil {
							return
						}
					}
				}
				var packets peerquic.PacketSocket = socket
				if ordinal == halfLost {
					packets = onlyInitialPackets{socket}
				}
				if ordinal == slowFlow {
					packets = delayPackets(socket, 800*time.Millisecond)
				} else if slowFlow < 0 {
					packets = delayPackets(socket, 1300*time.Millisecond)
				}
				listener, err := peerquic.ListenPacket(packets, serverTLS, peerquic.DevelopmentSessionConfig(peerquic.ClassInteractive))
				if err != nil {
					report(err)
					return
				}
				defer listener.Close()
				session, err := listener.Accept(ctx)
				if err != nil {
					if ordinal != halfLost {
						report(err)
					}
					return
				}
				defer session.Close()
				stream, err := session.Connection.AcceptStream(ctx)
				if err != nil {
					report(err)
					return
				}
				_, err = io.Copy(stream, stream)
				if err != nil && ctx.Err() == nil && session.Connection.Context().Err() == nil {
					report(err)
				}
			}()
		}
	}()
	return server.Address(), &flows, failures, func() { cancel(); _ = server.Close(); workers.Wait() }
}
