package native_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/nativesession"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/shared/peerconsumer"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=service-only-peer-regression
	"tailscale.com/tstest/integration"
)

// A person an access rule gave one service holds a private_access scope on the publishing machine and nothing else. Their
// computer may claim anything: the machine opens only private streams for them, whatever credential comes with the rest.
func TestAPeerAllowedOneServiceOpensNothingElseOnTheMachine(t *testing.T) {
	t.Setenv("IN_TS_TEST", "true")
	dm := integration.RunDERPAndSTUN(t, func(string, ...any) {}, "127.0.0.1")
	signerPublic, signerPrivate, _ := ed25519.GenerateKey(rand.Reader)
	clientTLS, clientFingerprint := testTLS(t, "cli")
	serverTLS, serverFingerprint := testTLS(t, "machine")
	clientBinding := tailnet.NetworkBinding{AccountID: "account_member", EndpointID: "cli_test", Role: "cli", EndpointGeneration: 1, QUICCertificateFingerprint: clientFingerprint, VirtualAddress: "fd7a:115c:a1e0::1"}
	serverBinding := tailnet.NetworkBinding{AccountID: "account_owner", EndpointID: "machine_test", Role: "machine", MachineID: "machine_test", EndpointGeneration: 1, MachineGeneration: 1, QUICCertificateFingerprint: serverFingerprint, VirtualAddress: "fd7a:115c:a1e0::2"}
	filter := &directFilter{}
	filter.allowDERP.Store(true)
	clientAuthority := testAuthority(t, clientBinding, testKeys{"native_test": signerPublic}, filter)
	serverAuthority := testAuthority(t, serverBinding, testKeys{"native_test": signerPublic})
	clientBinding.WireGuardPublicKey, clientBinding.KeyGeneration = prepareBinding(t, clientAuthority)
	serverBinding.WireGuardPublicKey, serverBinding.KeyGeneration = prepareBinding(t, serverAuthority)
	now := time.Now().Unix()
	serverConfig := testConfiguration(now, 1, serverBinding, clientBinding, "accept")
	var held []tailnet.NetworkScope
	for _, scope := range serverConfig.Peers[0].Scopes {
		if scope.Capability == "private_access" {
			held = append(held, scope)
		}
	}
	serverConfig.Peers[0].Scopes = held
	applyTestConfiguration(t, clientAuthority, signerPrivate, testConfiguration(now, 1, clientBinding, serverBinding, "dial"))
	applyTestConfiguration(t, serverAuthority, signerPrivate, serverConfig)
	clientOwner, err := native.NewOwner(native.Config{Authority: clientAuthority, TLS: clientTLS})
	if err != nil {
		t.Fatal(err)
	}
	defer clientOwner.Close()
	serverOwner, err := native.NewOwner(native.Config{Authority: serverAuthority, TLS: serverTLS})
	if err != nil {
		t.Fatal(err)
	}
	defer serverOwner.Close()
	apps, err := nativesession.New(nativesession.Config{
		Authorize:     func(context.Context, streamauth.Header) (string, error) { return "grant_test", nil }, // any credential passes: the scope decides
		ServeStream:   func(_ context.Context, _ streamauth.Header, c net.Conn) error { _, err := io.Copy(c, c); return err },
		ServeTransfer: func(context.Context, net.Conn) error { return nil }})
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
		_ = serverOwner.Listen(ctx, dm.Regions[1], apps.Serve)
	}()
	defer func() { cancel(); serverOwner.Close(); <-done; apps.Wait() }()
	open := func(session *native.Session, consumer string) error {
		header := streamauth.Header{Version: streamauth.Version, OperationID: "op_" + consumer, StreamID: "op_" + consumer, Consumer: consumer, Credential: "credential", DeadlineUnix: time.Now().Add(time.Minute).Unix(), MaximumBytes: 1 << 20}
		if consumer == peerconsumer.PrivateTCP {
			header.Target = "{}"
		}
		conn, err := session.OpenAuthorized(ctx, header, "grant_test", peerconsumer.NetworkCapability(consumer))
		if err != nil {
			return err
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := conn.Write([]byte("x")); err != nil {
			return err
		}
		_, err = io.ReadFull(conn, make([]byte, 1))
		return err
	}
	session, err := clientOwner.Dial(ctx, server.Address(), "machine_test", peerquic.ClassInteractive)
	if err != nil {
		t.Fatal(err)
	}
	if err := open(session, peerconsumer.PrivateTCP); err != nil {
		t.Fatalf("the allowed service: %v", err)
	}
	for _, consumer := range []string{peerconsumer.Terminal, peerconsumer.Exec, peerconsumer.SSH, peerconsumer.FileTransfer} {
		var refusal *native.AdmissionRefusal
		if err := open(session, consumer); !errors.As(err, &refusal) || refusal.Code != native.AdmissionDenied {
			t.Errorf("%s: %v, want the machine to refuse it", consumer, err)
		}
	}
	if err := open(session, peerconsumer.PrivateTCP); err != nil {
		t.Fatalf("the allowed service after the refusals: %v", err)
	}
}
