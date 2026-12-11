//go:build darwin || linux

package runtime

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"path/filepath"
	"testing"
	"time"

	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/shared/peertransport/endpointidentity"
)

// covRuntimeIdentityRoot plants a machine_1/generation 1 registration under a temp state root and, when
// plant is set, a signed machine endpoint certificate (issuedAt..expiresAt) saved as if at saveAt.
func covRuntimeIdentityRoot(t *testing.T, issuedAt, expiresAt, saveAt time.Time, plant bool) (string, []byte, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "identity")
	store, err := runtimeidentity.Open(runtimeidentity.Config{StateRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	key := store.Current()
	if err := store.SaveRegistration(runtimeidentity.Registration{ServerURL: "https://api.example.test", MachineID: "machine_1", EnvironmentID: "environment_1", PublicKeyID: key.ID, PublicIdentityKey: base64.RawURLEncoding.EncodeToString(key.Public()), InboxPath: filepath.Join(root, "inbox"), InstallationGeneration: 1, UpdatedAt: issuedAt}); err != nil {
		t.Fatal(err)
	}
	endpoint, err := store.PeerEndpoint()
	if err != nil {
		t.Fatal(err)
	}
	if !plant {
		return root, nil, ""
	}
	rootPublic, rootPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := endpointidentity.Sign(rootPrivate, endpointidentity.Claims{AccountID: "account_1", Role: endpointidentity.RoleMachine, EndpointID: "machine_1", QUICPublicKey: endpoint.QUICPublicKey(), Generation: 1, Serial: 1, IssuedAt: issuedAt, ExpiresAt: expiresAt})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := certificate.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SavePeerEndpointCertificate(rootPublic, raw, saveAt); err != nil {
		t.Fatal(err)
	}
	saved, err := store.PeerEndpoint()
	if err != nil {
		t.Fatal(err)
	}
	return root, raw, saved.RootKeyID
}

func TestCovRuntimeProductionBrowserTerminalIdentityRefusesUnsignedExpiredForeignAndGeneration(t *testing.T) {
	now := time.Now().UTC()

	unsignedRoot, _, _ := covRuntimeIdentityRoot(t, now, now.Add(time.Hour), now, false)
	if identity, err := productionBrowserTerminalIdentity(unsignedRoot, "machine_1", 1); !errors.Is(err, errEnvironmentEndpointPending) || errors.Is(err, ErrProductionInvalid) || len(identity.Certificate) != 0 || identity.RootKeyID != "" {
		t.Fatalf("unsigned endpoint: certificate bytes=%d root key id=%q err=%v, want empty + pending only", len(identity.Certificate), identity.RootKeyID, err)
	}

	validRoot, _, _ := covRuntimeIdentityRoot(t, now.Add(-time.Minute), now.Add(time.Hour), now, true)
	if _, err := productionBrowserTerminalIdentity(validRoot, "machine_1", 2); !errors.Is(err, errEnvironmentEndpointPending) || errors.Is(err, ErrProductionInvalid) {
		t.Fatalf("generation mismatch: err=%v, want pending only", err)
	}
	if _, err := productionBrowserTerminalIdentity(validRoot, "machine_2", 1); !errors.Is(err, ErrProductionInvalid) || errors.Is(err, errEnvironmentEndpointPending) {
		t.Fatalf("foreign machine: err=%v, want invalid only", err)
	}

	expiredIssued := now.Add(-48 * time.Hour)
	expiredRoot, _, _ := covRuntimeIdentityRoot(t, expiredIssued, expiredIssued.Add(time.Hour), expiredIssued.Add(time.Minute), true)
	if identity, err := productionBrowserTerminalIdentity(expiredRoot, "machine_1", 1); !errors.Is(err, ErrProductionInvalid) || errors.Is(err, errEnvironmentEndpointPending) || len(identity.Certificate) != 0 || identity.RootKeyID != "" {
		t.Fatalf("expired endpoint: certificate bytes=%d root key id=%q err=%v, want empty + invalid only", len(identity.Certificate), identity.RootKeyID, err)
	}
}

func TestCovRuntimeProductionBrowserTerminalIdentityCapsLongLivedLeaf(t *testing.T) {
	now := time.Now().UTC()
	root, raw, rootKeyID := covRuntimeIdentityRoot(t, now.Add(-time.Minute), now.Add(72*time.Hour), now, true)
	before := time.Now().UTC()
	identity, err := productionBrowserTerminalIdentity(root, "machine_1", 1)
	after := time.Now().UTC()
	if err != nil {
		t.Fatalf("valid endpoint: %v", err)
	}
	if !bytes.Equal(identity.Certificate, raw) {
		t.Fatal("returned certificate differs from the stored endpoint certificate")
	}
	if identity.RootKeyID != rootKeyID {
		t.Fatalf("root key id = %q, want %q", identity.RootKeyID, rootKeyID)
	}
	leaf := identity.TLSCertificate.Leaf
	if leaf == nil {
		t.Fatal("TLS certificate has no leaf")
	}
	if span := leaf.NotAfter.Sub(leaf.NotBefore); span > 24*time.Hour || span < 23*time.Hour {
		t.Fatalf("leaf span = %v, want ~24h cap for a 72h endpoint certificate (notbefore=%v notafter=%v)", span, leaf.NotBefore, leaf.NotAfter)
	}
	if !leaf.NotAfter.After(before.Add(23*time.Hour)) || leaf.NotAfter.After(after.Add(24*time.Hour)) {
		t.Fatalf("leaf NotAfter=%v, want within 24h of the call (before=%v after=%v)", leaf.NotAfter, before, after)
	}
}

func TestCovRuntimeWaitEnvironmentBootstrapCancelAndInterval(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan bool, 1)
	go func() { done <- waitEnvironmentBootstrap(cancelled, time.Hour) }()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("cancelled context reported bootstrap ready")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled context did not return promptly; shutdown would hang for the interval")
	}

	started := time.Now()
	if !waitEnvironmentBootstrap(context.Background(), 5*time.Millisecond) {
		t.Fatal("live context did not report bootstrap ready after the interval")
	}
	if elapsed := time.Since(started); elapsed < 5*time.Millisecond {
		t.Fatalf("returned after %v, before the 5ms interval elapsed", elapsed)
	}
}
