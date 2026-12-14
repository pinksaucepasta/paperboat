//go:build linux || darwin

package service

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func accountReadableCarrierFixture(root, account, group string, readable bool) (*Installer, error) {
	generation := "0123456789abcdef0123456789abcdef"
	return New(Config{Platform: runtime.GOOS, Kind: CarrierKind, Generation: generation, ConfigRoot: root, Executable: filepath.Join(root, "pb"), User: account, Group: group, Arguments: []string{"daemon", "__runtime-carrier", "--generation", generation}, AccountReadableDefinition: readable, Controller: SystemdController{Runner: ExecRunner{}}})
}

// The publication/verification machinery this policy fed is gone; what remains live is the policy itself in
// New: an account-readable declaration is admitted only for the carrier, daemon and config roles.
func TestAccountReadableDefinitionPolicy(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "pb"), []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := accountReadableCarrierFixture(root, "alice", "staff", true); err != nil {
		t.Fatalf("carrier with an account-readable definition refused: %v", err)
	}
	if _, err := New(Config{Platform: runtime.GOOS, Kind: DaemonKind, ConfigRoot: root, Executable: filepath.Join(root, "pb"), User: "alice", Group: "staff", Arguments: []string{"daemon"}, AccountReadableDefinition: true, Controller: SystemdController{Runner: ExecRunner{}}}); err != nil {
		t.Fatalf("daemon with an account-readable definition refused: %v", err)
	}
	if _, err := New(Config{Platform: runtime.GOOS, Kind: UpdaterKind, ConfigRoot: root, Executable: filepath.Join(root, "pb"), User: "alice", Group: "staff", Arguments: []string{"daemon", "__runtime-updated"}, AccountReadableDefinition: true, Controller: SystemdController{Runner: ExecRunner{}}}); !errors.Is(err, ErrInvalidDefinition) {
		t.Fatalf("unrelated role gained account-readable policy: %v", err)
	}
}
