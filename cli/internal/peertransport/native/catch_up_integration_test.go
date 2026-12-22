package native_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/testleak"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"tailscale.com/tstest/integration"
)

// A host whose held rules still admit the peer applies a missed revocation before it admits a stream on them: the
// revoked machine of e2e-multi 2026-12-22 had lost its event stream with the killed server and ran the exec.
func TestHostCatchesUpBeforeAdmittingAStreamFromItsHeldRules(t *testing.T) {
	testleak.Check(t)
	t.Setenv("IN_TS_TEST", "true")
	dm := integration.RunDERPAndSTUN(t, func(string, ...any) {}, "127.0.0.1")
	signerPublic, signerPrivate, _ := ed25519.GenerateKey(rand.Reader)
	clientTLS, clientFingerprint := testTLS(t, "cli")
	serverTLS, serverFingerprint := testTLS(t, "machine")
	clientBinding := tailnet.NetworkBinding{AccountID: "account_peer", EndpointID: "cli_client", Role: "cli", EndpointGeneration: 1, QUICCertificateFingerprint: clientFingerprint, VirtualAddress: "fd7a:115c:a1e0::1"}
	serverBinding := tailnet.NetworkBinding{AccountID: "account_host", EndpointID: "machine_host", Role: "machine", MachineID: "machine_host", EndpointGeneration: 1, MachineGeneration: 1, QUICCertificateFingerprint: serverFingerprint, VirtualAddress: "fd7a:115c:a1e0::2"}
	clientAuthority := testAuthority(t, clientBinding, testKeys{"native_test": signerPublic})
	serverAuthority := testAuthority(t, serverBinding, testKeys{"native_test": signerPublic})
	clientBinding.WireGuardPublicKey, clientBinding.KeyGeneration = prepareBinding(t, clientAuthority)
	serverBinding.WireGuardPublicKey, serverBinding.KeyGeneration = prepareBinding(t, serverAuthority)
	now := time.Now().Unix()
	clientConfig := testConfiguration(now, 1, clientBinding, serverBinding, "dial")
	serverConfig := testConfiguration(now, 1, serverBinding, clientBinding, "accept")
	applyTestConfiguration(t, clientAuthority, signerPrivate, clientConfig)
	applyTestConfiguration(t, serverAuthority, signerPrivate, serverConfig)

	serverConfig.Peers[0].Scopes = append(serverConfig.Peers[0].Scopes,
		tailnet.NetworkScope{ResourceKind: "machine_access", ResourceID: "machine_host", ResourceGeneration: 1, Capability: "exec", Direction: "accept", Port: tailnet.NetworkPort, ExpiresAt: serverConfig.ExpiresAt})
	serverConfig.Generation++
	applyTestConfiguration(t, serverAuthority, signerPrivate, serverConfig)
	var revoked atomic.Bool
	clientOwner, err := native.NewOwner(native.Config{Authority: clientAuthority, TLS: clientTLS})
	if err != nil {
		t.Fatal(err)
	}
	defer clientOwner.Close()
	serverOwner, err := native.NewOwner(native.Config{Authority: serverAuthority, TLS: serverTLS,
		AdmitOffline: func(context.Context, native.OfflineAdmission) error { return nil },
		CatchUp: func(context.Context) {
			if !revoked.Load() {
				return
			}
			serverConfig.Generation++
			serverConfig.Peers[0].Scopes = serverConfig.Peers[0].Scopes[:len(serverConfig.Peers[0].Scopes)-1]
			applyTestConfiguration(t, serverAuthority, signerPrivate, serverConfig)
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer serverOwner.Close()
	descriptor := startOfflineTestServer(t, serverOwner, serverAuthority, dm.Regions[1])
	session, err := clientOwner.Dial(t.Context(), descriptor, "machine_host", peerquic.ClassInteractive)
	if err != nil {
		t.Fatal(err)
	}
	echo := func(consumer string) error {
		header, err := streamauth.NewOffline("op_"+consumer, consumer, "stream_"+consumer, time.Now().Add(time.Minute), 1<<20)
		if err != nil {
			return err
		}
		stream, err := session.OpenOffline(t.Context(), header)
		if err != nil {
			return err
		}
		defer stream.Close()
		if _, err := stream.Write([]byte("x")); err != nil {
			return err
		}
		_ = stream.SetReadDeadline(time.Now().Add(5 * time.Second))
		var response [1]byte
		if _, err := io.ReadFull(stream, response[:]); err != nil || response[0] != 'x' {
			return errors.New("not echoed")
		}
		return nil
	}
	if err := echo("exec"); err != nil {
		t.Fatalf("exec from the host's held rules: %v", err)
	}
	revoked.Store(true)
	if err := echo("exec"); err == nil {
		t.Fatal("the host admitted an exec on rules older than the revocation")
	}
}
