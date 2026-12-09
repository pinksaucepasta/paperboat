package runtime

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

var testCASetSigner = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))

// testCASetKeys is the server's JWKS as the host child caches it: Refresh moves the pending keys in.
type testCASetKeys struct {
	mu         sync.Mutex
	keys       map[string]ed25519.PublicKey
	pending    map[string]ed25519.PublicKey
	refreshErr error
	refreshes  int
}

func (k *testCASetKeys) Lookup(_ context.Context, keyID string) (ed25519.PublicKey, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	key, ok := k.keys[keyID]
	return key, ok, nil
}

func (k *testCASetKeys) Refresh(context.Context) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.refreshes++
	if k.refreshErr != nil {
		return k.refreshErr
	}
	for id, key := range k.pending {
		k.keys[id] = key
	}
	return nil
}

func testManagedSSHCASets(t testing.TB) *managedSSHCASets {
	t.Helper()
	keys := &testCASetKeys{keys: map[string]ed25519.PublicKey{"test": testCASetSigner.Public().(ed25519.PublicKey)}}
	return newManagedSSHCASets(keys, t.TempDir())
}

func testCASetClaims(keys, revoked []string, version uint64) wire.CASetClaims {
	now := time.Now()
	return wire.CASetClaims{Type: wire.CASetClaimType, MachineID: "machine_1", MachineGeneration: 4, Principal: "pb:machine_1",
		Keys: keys, RevokedKeyIDs: revoked, Version: version, IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Hour).Unix()}
}

// signTestCASet signs a set for machine_1 at generation 4, the registration the reconciler tests use. It panics on
// claims Sign refuses: those are a broken test, not a case under test.
func signTestCASet(keys, revoked []string, version uint64) string {
	token, err := wire.Sign("test", testCASetSigner, testCASetClaims(keys, revoked, version))
	if err != nil {
		panic(err)
	}
	return token
}

func managedSSHTestPublicKey(t *testing.T) string {
	t.Helper()
	public, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	sshPublic, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPublic)))
}

var testCASetRegistration = runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}

func TestManagedSSHCASetsAcceptOnlyTheServersCurrentSet(t *testing.T) {
	ca := managedSSHTestPublicKey(t)
	revoked := []string{"paperboat:user_a:session_a:machine_1"}
	sets := testManagedSSHCASets(t)

	good := signTestCASet([]string{ca}, revoked, 5)
	set, err := sets.verify(t.Context(), good, testCASetRegistration)
	if err != nil || set.signed != good || set.Keys[0] != ca || set.Principal != "pb:machine_1" || len(set.RevokedKeyIDs) != 1 || set.Version != 5 {
		t.Fatalf("good set: %+v %v", set, err)
	}
	if err := sets.record(set.Version); err != nil {
		t.Fatal(err)
	}

	_, forgedKey, _ := ed25519.GenerateKey(nil)
	forged, err := wire.Sign("test", forgedKey, testCASetClaims([]string{managedSSHTestPublicKey(t)}, nil, 6))
	if err != nil {
		t.Fatal(err)
	}
	// The claims of the good set with its revocations removed, under the good signature.
	parts := strings.Split(good, ".")
	stripped := testCASetClaims([]string{ca}, nil, 5)
	payload, _ := json.Marshal(stripped)
	strippedToken := parts[0] + "." + base64.RawURLEncoding.EncodeToString(payload) + "." + parts[2]
	expiredClaims := testCASetClaims([]string{ca}, revoked, 7)
	expiredClaims.IssuedAt, expiredClaims.ExpiresAt = time.Now().Add(-3*time.Hour).Unix(), time.Now().Add(-2*time.Hour).Unix()
	expired, err := wire.Sign("test", testCASetSigner, expiredClaims)
	if err != nil {
		t.Fatal(err)
	}
	otherInstallation := testCASetRegistration
	otherInstallation.InstallationGeneration = 5
	for name, tc := range map[string]struct {
		token        string
		registration runtimeidentity.Registration
		want         error
	}{
		"a CA signed by another key":      {forged, testCASetRegistration, wire.ErrBadSignature},
		"the revocation list stripped":    {strippedToken, testCASetRegistration, wire.ErrBadSignature},
		"a replayed older set":            {signTestCASet([]string{ca}, nil, 4), testCASetRegistration, wire.ErrStale},
		"an expired set":                  {expired, testCASetRegistration, wire.ErrExpired},
		"another installation's set":      {signTestCASet([]string{ca}, nil, 6), otherInstallation, wire.ErrWrongMachine},
		"unsigned claims (no JWT at all)": {`{"keys":["` + ca + `"]}`, testCASetRegistration, wire.ErrInvalidClaims},
	} {
		if set, err := sets.verify(t.Context(), tc.token, tc.registration); !errors.Is(err, tc.want) || set != nil {
			t.Errorf("%s: set=%+v err=%v, want %v", name, set, err, tc.want)
		}
	}
	// The same version again is the set in force, not a replay.
	if _, err := sets.verify(t.Context(), good, testCASetRegistration); err != nil {
		t.Fatalf("the applied set again: %v", err)
	}
	// A lower version never overwrites the recorded one.
	if err := sets.record(3); err != nil {
		t.Fatal(err)
	}
	if applied, err := sets.applied(); err != nil || applied != 5 {
		t.Fatalf("applied=%d err=%v", applied, err)
	}
}

// A set signed with a key the cache does not know yet (rotation) fetches the JWKS once; an unreachable server is
// returned with the refusal, so the reconciler keeps the last keys instead of removing them.
func TestManagedSSHCASetsFetchAnUnknownSigningKeyOnce(t *testing.T) {
	ca := managedSSHTestPublicKey(t)
	_, rotated, _ := ed25519.GenerateKey(nil)
	token, err := wire.Sign("rotated", rotated, testCASetClaims([]string{ca}, nil, 1))
	if err != nil {
		t.Fatal(err)
	}
	keys := &testCASetKeys{keys: map[string]ed25519.PublicKey{}, pending: map[string]ed25519.PublicKey{"rotated": rotated.Public().(ed25519.PublicKey)}, refreshErr: &net.OpError{Op: "dial", Err: errors.New("unreachable")}}
	sets := newManagedSSHCASets(keys, t.TempDir())
	if _, err := sets.verify(t.Context(), token, testCASetRegistration); !errors.Is(err, wire.ErrBadSignature) || !retryableManagedSSHAuthorityError(err) {
		t.Fatalf("unreachable JWKS: %v (retryable %t)", err, retryableManagedSSHAuthorityError(err))
	}
	keys.refreshErr = nil
	if set, err := sets.verify(t.Context(), token, testCASetRegistration); err != nil || set.Version != 1 || keys.refreshes != 2 {
		t.Fatalf("after the fetch: %+v %v refreshes=%d", set, err, keys.refreshes)
	}
}

// The applied version persists in the login user's state dir: a restarted host child still refuses the replay.
func TestManagedSSHCASetsVersionSurvivesRestart(t *testing.T) {
	root := t.TempDir()
	keys := &testCASetKeys{keys: map[string]ed25519.PublicKey{"test": testCASetSigner.Public().(ed25519.PublicKey)}}
	if err := newManagedSSHCASets(keys, root).record(9); err != nil {
		t.Fatal(err)
	}
	restarted := newManagedSSHCASets(keys, root)
	if _, err := restarted.verify(t.Context(), signTestCASet([]string{managedSSHTestPublicKey(t)}, nil, 8), testCASetRegistration); !errors.Is(err, wire.ErrStale) {
		t.Fatalf("replay after restart: %v", err)
	}
	if err := os.WriteFile(restarted.versionPath, []byte("nine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.verify(t.Context(), signTestCASet([]string{managedSSHTestPublicKey(t)}, nil, 10), testCASetRegistration); err == nil {
		t.Fatal("a damaged version record was ignored")
	}
}
