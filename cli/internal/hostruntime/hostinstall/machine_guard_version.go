package hostinstall

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/selfupdate"
)

// MachineGuardNotOlder reports whether a running guard is at least version (moved out of machine_guard.go so
// Windows builds it too).
func MachineGuardNotOlder(status machineguard.RuntimeStatus, version string, revision int) bool {
	if status.Version == version {
		return true
	}
	if order, err := selfupdate.CompareVersions(status.Version, version); err == nil {
		return order >= 0
	}
	if revision == 0 {
		return false
	}
	if _, err := selfupdate.CompareVersions(version, version); err == nil {
		return status.Revision > revision
	}
	return status.Revision >= revision
}
