//go:build darwin || linux

package runtime

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"net"
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"
	"time"

	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth/authtest"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// scriptedCASetClient answers active host keys and the next scripted CA set token.
type scriptedCASetClient struct{ tokens []string }

func (c *scriptedCASetClient) ObserveManagedSSHHostKeys(context.Context, string, string, string, uint64, uint64, []string, []byte) (clientapi.ManagedSSHHostKeySet, error) {
	return clientapi.ManagedSSHHostKeySet{State: "active"}, nil
}

func (c *scriptedCASetClient) ManagedSSHUserCAs(context.Context, string, string, uint64, []byte) (clientapi.ManagedSSHUserCAs, error) {
	token := c.tokens[0]
	c.tokens = c.tokens[1:]
	return clientapi.ManagedSSHUserCAs{Signed: token}, nil
}

// The host child writes authorized_keys only from a set the server signed for it: a forged CA or a replayed older
// set (a revoked key back, revocations gone) is never installed. A forgery removes the managed CAs; an older set leaves
// the newer ones, which another worker of this machine may have written.
func TestManagedSSHReconcilerWritesOnlyVerifiedCASets(t *testing.T) {
	ca, other := managedSSHTestPublicKey(t), managedSSHTestPublicKey(t)
	_, forgedKey, _ := ed25519.GenerateKey(nil)
	forged := authtest.Sign(forgedKey, authtest.KeyID, wire.CASetType, testCASetClaims([]string{other}, nil, 3))
	good := signTestCASet([]string{ca}, []string{"paperboat:user_a:session_a:machine_1"}, 2)
	client := &scriptedCASetClient{tokens: []string{good, forged, good, signTestCASet([]string{other}, nil, 1)}}
	home := managedSSHRuntimeTestHome(t)
	service := &managedSSHKeyReconciler{caSets: testManagedSSHCASets(t), client: client, identity: &refreshingManagedSSHIdentity{}, registration: testCASetRegistration, workerGeneration: 9, publicKeys: []string{"ssh-ed25519 AAAA host"}, home: home, ownerUID: uint32(os.Getuid()), interval: time.Hour, timeout: time.Second}
	path := filepath.Join(home, ".ssh", "authorized_keys")
	trusts := func(key string) bool {
		raw, _ := os.ReadFile(path)
		return bytes.Contains(raw, []byte(key))
	}
	if err := service.reconcile(t.Context()); err != nil || !trusts(ca) {
		t.Fatalf("good set: %v trusts=%t", err, trusts(ca))
	}
	if record, err := service.caSets.record(); err != nil || record.Version != 2 {
		t.Fatalf("record=%+v err=%v", record, err)
	}
	var refused *auth.Error
	if err := service.reconcile(t.Context()); !errors.As(err, &refused) || refused.Code != auth.SignatureInvalid || trusts(other) || trusts(ca) {
		t.Fatalf("forged set: %v trusts other=%t ca=%t", err, trusts(other), trusts(ca))
	}
	if err := service.reconcile(t.Context()); err != nil || !trusts(ca) {
		t.Fatalf("good set again: %v", err)
	}
	if err := service.reconcile(t.Context()); !errors.Is(err, auth.ErrCASetStale) || trusts(other) || !trusts(ca) {
		t.Fatalf("replayed set: %v trusts other=%t ca=%t", err, trusts(other), trusts(ca))
	}
}

// On Windows paperboatd refuses every set until an administrator trusts an account, and is sometimes busy or
// restarting. Neither answer is a reason to touch the files: the host child never sends the empty set after them, keeps
// the refused set to offer again locally (no server request), and treats busy as retryable.
func TestManagedSSHReconcilerNeverWipesOnAnUntrustedOrBusyService(t *testing.T) {
	answer := error(&adminapi.Error{Code: adminapi.CodeOwnerUntrusted})
	var sent []*managedSSHCASet
	previous := reconcileAuthorizedKeys
	t.Cleanup(func() { reconcileAuthorizedKeys = previous })
	reconcileAuthorizedKeys = func(_ string, _ uint32, set *managedSSHCASet) (bool, error) {
		sent = append(sent, set)
		return answer == nil, answer
	}
	good := signTestCASet([]string{managedSSHTestPublicKey(t)}, nil, 2)
	client := &scriptedCASetClient{tokens: []string{good, good, good}}
	service := &managedSSHKeyReconciler{caSets: testManagedSSHCASets(t), client: client, identity: &refreshingManagedSSHIdentity{}, registration: testCASetRegistration, workerGeneration: 9, publicKeys: []string{"ssh-ed25519 AAAA host"}, home: managedSSHRuntimeTestHome(t), interval: time.Hour, timeout: time.Second}

	if err := service.reconcile(t.Context()); !errors.Is(err, adminapi.ErrOwnerUntrusted) || service.untrustedSet == nil {
		t.Fatalf("untrusted: %v kept=%v", err, service.untrustedSet != nil)
	}
	if service.ownerTrusted() {
		t.Fatal("trusted while the service still refuses")
	}
	answer = nil
	if !service.ownerTrusted() {
		t.Fatal("not trusted after the service accepted the kept set")
	}
	answer = &adminapi.Error{Code: adminapi.CodeUnavailable}
	var unavailable *managedSSHAuthorityUnavailable
	if err := service.reconcile(t.Context()); !errors.As(err, &unavailable) {
		t.Fatalf("busy service: %v", err)
	}
	for i, set := range sent {
		if set == nil {
			t.Fatalf("call %d sent the empty set (wiping the CAs)", i)
		}
	}
	if len(sent) != 4 {
		t.Fatalf("%d calls, want 4", len(sent))
	}
}

// The trusted line follows the addresses the bridge connects from without asking the server: it accepts only the
// bridge's own sources while they work, and any loopback address where sshd answers only elsewhere.
func TestManagedSSHTrustFollowsTheBridgesSources(t *testing.T) {
	if goruntime.GOOS == "darwin" {
		t.Skip("macOS has the bridge's sources only where the machine guard aliased them")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	host, err := managedssh.NewHost(managedssh.HostConfig{ProbeTimeout: time.Second, DialTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.ReconcileTarget(t.Context(), 1, uint16(listener.Addr().(*net.TCPAddr).Port)); err != nil {
		t.Fatal(err)
	}
	var written []bool
	previous := reconcileAuthorizedKeys
	t.Cleanup(func() { reconcileAuthorizedKeys = previous })
	reconcileAuthorizedKeys = func(_ string, _ uint32, set *managedSSHCASet) (bool, error) {
		written = append(written, set.bridgeOnly)
		return true, nil
	}
	service := &managedSSHKeyReconciler{host: host, caSets: testManagedSSHCASets(t), timeout: time.Second, applied: &managedSSHCASet{}}
	service.followBridgeSources()
	service.followBridgeSources() // nothing changed: no second write
	if len(written) != 1 || !written[0] {
		t.Fatalf("written=%v, want one line for the bridge's sources", written)
	}
	service.host = nil // no target: the bridge's address is unknown
	service.followBridgeSources()
	if len(written) != 2 || written[1] {
		t.Fatalf("written=%v, want the loopback line back", written)
	}
}
