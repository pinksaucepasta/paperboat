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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/mesh"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"tailscale.com/tstest/integration"
)

// silentMachine is a machine whose flows go silent one by one: nothing in, nothing out, nothing closed, as after kill -9.
type silentMachine struct {
	flows      atomic.Int32
	silent     atomic.Int32 // flows up to this ordinal are silent
	unadmitted atomic.Bool  // streams opened now are read and never answered
}

type silentPackets struct {
	peerquic.PacketSocket
	machine *silentMachine
	ordinal int32
}

func (p silentPackets) muted() bool { return p.ordinal <= p.machine.silent.Load() }

func (p silentPackets) ReadFrom(buffer []byte) (int, net.Addr, error) {
	for {
		count, from, err := p.PacketSocket.ReadFrom(buffer)
		if err != nil || !p.muted() {
			return count, from, err
		}
	}
}

func (p silentPackets) WriteTo(packet []byte, to net.Addr) (int, error) {
	if p.muted() {
		return len(packet), nil
	}
	return p.PacketSocket.WriteTo(packet, to)
}

// serve echoes every stream. The first byte of a stream is the high byte of its header's length, zero, which echoed is
// the host's admission.
func (m *silentMachine) serve(t *testing.T, ctx context.Context, socket peerquic.PacketSocket, serverTLS *tls.Config) {
	defer socket.Close()
	defer context.AfterFunc(ctx, func() { _ = socket.Close() })()
	listener, err := peerquic.ListenPacket(silentPackets{socket, m, m.flows.Add(1)}, serverTLS, peerquic.DevelopmentSessionConfig(peerquic.ClassInteractive))
	if err != nil {
		t.Errorf("the machine cannot listen: %v", err)
		return
	}
	defer listener.Close()
	session, err := listener.Accept(ctx)
	if err != nil {
		return
	}
	defer session.Close()
	for {
		stream, err := session.Connection.AcceptStream(ctx)
		if err != nil {
			return
		}
		if m.unadmitted.Load() {
			go func() { _, _ = io.Copy(io.Discard, stream) }()
			continue
		}
		go func() { _, _ = io.Copy(stream, stream) }()
	}
}

func startSilentMachine(t *testing.T) (context.Context, *silentMachine, *native.Owner, func(context.Context) (net.Conn, error)) {
	t.Helper()
	t.Setenv("IN_TS_TEST", "true")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	regions := integration.RunDERPAndSTUN(t, func(string, ...any) {}, "127.0.0.1")
	public, signer, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientTLS, clientFingerprint := testTLS(t, "cli")
	serverTLS, serverFingerprint := testTLS(t, "machine")
	serverTLS.ClientAuth = tls.RequireAnyClientCert
	serverTLS.VerifyConnection = func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) != 1 {
			return errors.New("missing fixture client certificate")
		}
		if fingerprint := sha256.Sum256(state.PeerCertificates[0].Raw); hex.EncodeToString(fingerprint[:]) != clientFingerprint {
			return errors.New("wrong fixture client certificate")
		}
		return nil
	}
	client := tailnet.NetworkBinding{AccountID: "account_test", EndpointID: "cli_test", Role: "cli", EndpointGeneration: 1, QUICCertificateFingerprint: clientFingerprint, VirtualAddress: "fd7a:115c:a1e0::1"}
	host := tailnet.NetworkBinding{AccountID: "account_test", EndpointID: "machine_test", Role: "machine", MachineID: "machine_test", EndpointGeneration: 1, MachineGeneration: 1, QUICCertificateFingerprint: serverFingerprint, VirtualAddress: "fd7a:115c:a1e0::2"}
	sender := testAuthority(t, client, testKeys{"native_test": public})
	receiver := testAuthority(t, host, testKeys{"native_test": public})
	client.WireGuardPublicKey, client.KeyGeneration = prepareBinding(t, sender)
	host.WireGuardPublicKey, host.KeyGeneration = prepareBinding(t, receiver)
	now := time.Now().Unix()
	applyTestConfiguration(t, sender, signer, testConfiguration(now, 1, client, host, "dial"))
	applyTestConfiguration(t, receiver, signer, testConfiguration(now, 1, host, client, "accept"))
	server, err := receiver.Listen(regions.Regions[1])
	if err != nil {
		t.Fatal(err)
	}
	machine := &silentMachine{}
	var workers sync.WaitGroup
	workers.Go(func() {
		for {
			socket, err := server.Accept(ctx)
			if err != nil {
				return
			}
			workers.Go(func() { machine.serve(t, ctx, socket, serverTLS) })
		}
	})
	t.Cleanup(func() { cancel(); _ = server.Close(); workers.Wait() })
	owner, err := native.NewOwner(native.Config{Authority: sender, TLS: clientTLS})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	var address mesh.Addr = server.Address()
	return ctx, machine, owner, func(ctx context.Context) (net.Conn, error) {
		session, err := owner.DialShared(ctx, address, "machine_test", peerquic.ClassInteractive)
		if err != nil {
			return nil, err
		}
		stream, err := openAdmissionStream(ctx, session, "silent")
		if err != nil {
			_ = session.Close()
		}
		return stream, err
	}
}

// drainEcho reads what the echo still holds of the header, then checks that the stream carries value both ways.
func drainEcho(t *testing.T, stream net.Conn, value string) {
	t.Helper()
	if err := stream.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Write([]byte(value)); err != nil {
		t.Fatalf("write %s: %v", value, err)
	}
	var got []byte
	buffer := make([]byte, 1024)
	for len(got) < len(value) || string(got[len(got)-len(value):]) != value {
		count, err := stream.Read(buffer)
		if err != nil {
			t.Fatalf("read %s: %v", value, err)
		}
		got = append(got, buffer[:count]...)
	}
}

// A machine whose worker was killed with kill -9 kept every new command on the dead connection for 27 s.
func TestNativeOpenOnASilentAssociationMovesToANewOne(t *testing.T) {
	ctx, machine, _, open := startSilentMachine(t)
	running, err := open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close()
	drainEcho(t, running, "before")
	machine.silent.Store(1)
	started := time.Now()
	attempt, cancel := context.WithTimeout(ctx, 9*time.Second) // inside the daemon's 10 s bound of one open
	defer cancel()
	_, err = open(attempt)
	var lost *native.ReconnectRequiredError
	if !errors.As(err, &lost) {
		t.Fatalf("an open on the silent association ended with %v after %s", err, time.Since(started))
	}
	next, err := open(attempt)
	if err != nil {
		t.Fatalf("the open after it: %v after %s", err, time.Since(started))
	}
	defer next.Close()
	drainEcho(t, next, "next")
	if got := machine.flows.Load(); got != 2 {
		t.Fatalf("%d connections, want the silent one and its replacement", got)
	}
	// The old association was not closed: were its worker alive after all, its streams would go on.
	machine.silent.Store(0)
	drainEcho(t, running, "after")
}

// A machine that is slow to admit a stream still acknowledges its packets: nothing is dialed and the open waits.
func TestNativeSlowAdmissionKeepsTheAssociation(t *testing.T) {
	ctx, machine, owner, open := startSilentMachine(t)
	running, err := open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close()
	machine.unadmitted.Store(true)
	attempt, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if _, err := open(attempt); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the unanswered open ended with %v, want its own deadline", err)
	}
	if got := machine.flows.Load(); got != 1 || owner.OpenSessions() != 1 {
		t.Fatalf("%d connections, %d held, want the one", got, owner.OpenSessions())
	}
	drainEcho(t, running, "after")
}

// Opens to a machine that is really gone share one replacement dial at a time, and the association is still the one in use
// when the machine answers again.
func TestNativeOpensToAnOfflineMachineShareOneReplacementDial(t *testing.T) {
	ctx, machine, _, open := startSilentMachine(t)
	running, err := open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close()
	machine.silent.Store(1 << 30)
	attempt, cancel := context.WithTimeout(ctx, 6800*time.Millisecond) // one replacement dial: 4 s of silence, 2.5 s bound
	defer cancel()
	var opens sync.WaitGroup
	for range 8 {
		opens.Go(func() {
			if stream, err := open(attempt); err == nil {
				_ = stream.Close()
				t.Error("an open to an offline machine succeeded")
			}
		})
	}
	opens.Wait()
	// One dial makes a flow per handshake attempt: the first ends after 1 s, the second with the dial.
	if got := machine.flows.Load() - 1; got < 1 || got > 3 {
		t.Fatalf("8 opens made %d connection attempts, want those of one dial", got)
	}
	machine.silent.Store(0)
	drainEcho(t, running, "back")
	again, err := open(ctx)
	if err != nil {
		t.Fatalf("an open once the machine is back: %v", err)
	}
	_ = again.Close()
}
