package native_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/nativesession"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=native-quiesce-handover-regression
	"tailscale.com/tstest/integration"
)

// L15: a retiring runtime worker still carries the machine's peer connection, so clients keep reaching it until it
// exits. Quiesce keeps admitting new streams while any is open, finishes them, and only then refuses new ones, as
// temporarily unavailable (the client retries; the host read nothing). Before, the worker exited once its SSH bridges
// ended and cut the stream a client had just opened (device run: one pb ssh and one pb exec probe per update).
func TestQuiesceServesUntilNoneOpenThenRefusesRetryably(t *testing.T) {
	t.Setenv("IN_TS_TEST", "true")
	dm := integration.RunDERPAndSTUN(t, func(string, ...any) {}, "127.0.0.1")
	signerPublic, signerPrivate, _ := ed25519.GenerateKey(rand.Reader)
	clientTLS, clientFingerprint := testTLS(t, "cli")
	serverTLS, serverFingerprint := testTLS(t, "machine")
	clientBinding := tailnet.NetworkBinding{AccountID: "account_test", EndpointID: "cli_test", Role: "cli", EndpointGeneration: 1, QUICCertificateFingerprint: clientFingerprint, VirtualAddress: "fd7a:115c:a1e0::1"}
	serverBinding := tailnet.NetworkBinding{AccountID: "account_test", EndpointID: "machine_test", Role: "machine", MachineID: "machine_test", EndpointGeneration: 1, MachineGeneration: 1, QUICCertificateFingerprint: serverFingerprint, VirtualAddress: "fd7a:115c:a1e0::2"}
	clientAuthority := testAuthority(t, clientBinding, testKeys{"native_test": signerPublic})
	serverAuthority := testAuthority(t, serverBinding, testKeys{"native_test": signerPublic})
	clientBinding.WireGuardPublicKey, clientBinding.KeyGeneration = prepareBinding(t, clientAuthority)
	serverBinding.WireGuardPublicKey, serverBinding.KeyGeneration = prepareBinding(t, serverAuthority)
	now := time.Now().Unix()
	applyTestConfiguration(t, clientAuthority, signerPrivate, testConfiguration(now, 1, clientBinding, serverBinding, "dial"))
	applyTestConfiguration(t, serverAuthority, signerPrivate, testConfiguration(now, 1, serverBinding, clientBinding, "accept"))

	clientOwner, err := native.NewOwner(native.Config{Authority: clientAuthority, TLS: clientTLS})
	if err != nil {
		t.Fatal(err)
	}
	defer clientOwner.Close()
	var unavailable atomic.Int64
	serverOwner, err := native.NewOwner(native.Config{Authority: serverAuthority, TLS: serverTLS, DenyIncoming: func(denied native.DeniedStream) {
		if denied.Reason == native.DenyUnavailable {
			unavailable.Add(1)
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer serverOwner.Close()
	apps, err := nativesession.New(nativesession.Config{
		Authorize:     func(_ context.Context, h streamauth.Header) (string, error) { return h.Credential, nil },
		ServeStream:   func(_ context.Context, _ streamauth.Header, c net.Conn) error { _, err := io.Copy(c, c); return err },
		ServeTransfer: func(context.Context, net.Conn) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	server, err := serverAuthority.Listen(dm.Regions[1])
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = serverOwner.Listen(ctx, dm.Regions[1], func(ctx context.Context, session *native.Session) error { return apps.Serve(ctx, session) })
	}()
	defer func() { cancel(); serverOwner.Close(); <-done; apps.Wait() }()
	session, err := clientOwner.Dial(ctx, server.Address(), "machine_test", peerquic.ClassInteractive)
	if err != nil {
		t.Fatal(err)
	}
	open := func(id string, limit time.Duration) (net.Conn, error) {
		h, err := streamauth.New(id, "terminal", id, "grant_test", time.Now().Add(time.Minute), 1<<20)
		if err != nil {
			return nil, err
		}
		openCtx, cancelOpen := context.WithTimeout(ctx, limit)
		defer cancelOpen()
		return session.OpenAuthorized(openCtx, h, "grant_test", "terminal")
	}
	echo := func(c net.Conn) error {
		if err := c.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			return err
		}
		if _, err := c.Write([]byte("x")); err != nil {
			return err
		}
		var b [1]byte
		_, err := io.ReadFull(c, b[:])
		return err
	}

	held, err := open("held", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := echo(held); err != nil {
		t.Fatal(err)
	}
	quiesced := make(chan error, 1)
	go func() { quiesced <- apps.Quiesce(ctx) }()

	late, err := open("late", 5*time.Second)
	if err == nil {
		err = echo(late)
		late.Close()
	}
	if err != nil {
		t.Fatalf("a new stream was refused while another was open: %v", err)
	}
	select {
	case err := <-quiesced:
		t.Fatalf("Quiesce returned (%v) with a stream open", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := echo(held); err != nil {
		t.Fatalf("the open stream was cut: %v", err)
	}
	if unavailable.Load() != 0 {
		t.Fatalf("%d streams refused before the worker was idle", unavailable.Load())
	}
	held.Close()
	select {
	case err := <-quiesced:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Quiesce did not return after the last stream closed")
	}
	if c, err := open("after", 500*time.Millisecond); err == nil {
		c.Close()
		t.Fatal("a quiesced worker admitted a new stream")
	}
	if unavailable.Load() == 0 {
		t.Fatal("the new stream was not refused as temporarily unavailable")
	}
}
