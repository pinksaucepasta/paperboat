package runtime

import (
	"crypto/ed25519"
	"errors"
	"os"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth/authtest"
	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

var testCASetRegistration = runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}

func testManagedSSHCASets(t testing.TB) *managedSSHCASets {
	t.Helper()
	return newManagedSSHCASets(authtest.NewKeys(), t.TempDir())
}

// testCASetClaims and signTestCASet are for machine_1 at generation 4, the registration the reconciler tests use.
func testCASetClaims(keys, revoked []string, version uint64) wire.CASetClaims {
	return authtest.CASet("machine_1", 4, version, keys, revoked)
}

func signTestCASet(keys, revoked []string, version uint64) string {
	return authtest.SignCASet(testCASetClaims(keys, revoked, version))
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

// The applied set is recorded in the login user's state dir before the files are written: a restarted host child
// still refuses the replay, the same version passes again (a failed write is retried), and a damaged record is
// reported, never read as "nothing applied".
func TestManagedSSHCASetsRecordTheSetBeforeItIsWritten(t *testing.T) {
	root := t.TempDir()
	ca := managedSSHTestPublicKey(t)
	sets := newManagedSSHCASets(authtest.NewKeys(), root)
	set, err := sets.accept(t.Context(), signTestCASet([]string{ca}, nil, 9), testCASetRegistration)
	if err != nil || set.signed == "" || set.Version != 9 {
		t.Fatalf("good set: %+v %v", set, err)
	}
	restarted := newManagedSSHCASets(authtest.NewKeys(), root)
	if record, err := restarted.record(); err != nil || record != (auth.CASetRecord{MachineID: "machine_1", Generation: 4, Version: 9, IssuedAt: set.IssuedAt}) {
		t.Fatalf("record before any file was written: %+v %v", record, err)
	}
	if _, err := restarted.accept(t.Context(), signTestCASet([]string{ca}, nil, 8), testCASetRegistration); !errors.Is(err, auth.ErrCASetStale) {
		t.Fatalf("replay after restart: %v", err)
	}
	if _, err := restarted.accept(t.Context(), signTestCASet([]string{ca}, nil, 9), testCASetRegistration); err != nil {
		t.Fatalf("the same set again (a retried write): %v", err)
	}
	if err := os.WriteFile(restarted.recordPath, []byte("nine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.accept(t.Context(), signTestCASet([]string{ca}, nil, 10), testCASetRegistration); err == nil {
		t.Fatal("a damaged record was ignored")
	}
}
