//go:build darwin || linux

package hostruntimecmd

import (
	"errors"
	"testing"
)

// Another administrator who runs uninstall or the inventory is not the operator: the installation record names the
// account, and only a missing record falls back to whoever invoked.
func TestOperatorServiceUIDComesFromTheInstallationRecord(t *testing.T) {
	previous := installedOperatorUID
	t.Cleanup(func() { installedOperatorUID = previous })
	installedOperatorUID = func() (int, error) { return 4321, nil }
	if uid := operatorServiceUID(); uid != 4321 {
		t.Fatalf("operator uid = %d, want the recorded 4321", uid)
	}
	installedOperatorUID = func() (int, error) { return -1, errors.New("no installation record") }
	if uid := operatorServiceUID(); uid != invokingServiceUID() {
		t.Fatalf("operator uid without a record = %d, want the invoking %d", uid, invokingServiceUID())
	}
}
