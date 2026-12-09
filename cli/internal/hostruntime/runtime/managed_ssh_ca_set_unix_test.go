//go:build darwin || linux

package runtime

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth/authtest"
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
// set (a revoked key back, revocations gone) is refused and removes the managed CAs instead of installing them.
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
	if record, err := service.caSets.record(); err != nil || record.LastVersion("machine_1") != 2 {
		t.Fatalf("record=%+v err=%v", record, err)
	}
	var refused *auth.Error
	if err := service.reconcile(t.Context()); !errors.As(err, &refused) || refused.Code != auth.SignatureInvalid || trusts(other) || trusts(ca) {
		t.Fatalf("forged set: %v trusts other=%t ca=%t", err, trusts(other), trusts(ca))
	}
	if err := service.reconcile(t.Context()); err != nil || !trusts(ca) {
		t.Fatalf("good set again: %v", err)
	}
	if err := service.reconcile(t.Context()); !errors.Is(err, auth.ErrCASetStale) || trusts(other) || trusts(ca) {
		t.Fatalf("replayed set: %v trusts other=%t ca=%t", err, trusts(other), trusts(ca))
	}
}
