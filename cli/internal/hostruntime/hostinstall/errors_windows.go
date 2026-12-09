//go:build windows

package hostinstall

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
)

var (
	ErrInvalidRequest = errors.New("invalid privileged installation request")
	ErrNotPrivileged  = errors.New("installing Paperboat needs administrator approval")
	ErrNotInstalled   = errors.New("Paperboat is not installed on this computer")
)

// checkAdministrator reports whether this process runs elevated.
func checkAdministrator() (bool, error) {
	token, err := windowssecurity.OpenEffectiveToken()
	if err != nil {
		return false, err
	}
	defer token.Close()
	return token.IsElevated(), nil
}

// MaintenanceBusyTimeoutError is the Unix updater's busy refusal (update_bundle.go); the CLI's error text names it on
// every OS. TODO(l9-p7): goes with the old update path.
type MaintenanceBusyTimeoutError struct{ Cause error }

func (e *MaintenanceBusyTimeoutError) Error() string   { return "Paperboat is busy" }
func (e *MaintenanceBusyTimeoutError) Unwrap() []error { return []error{e.Cause} }

// Bridges for callers in other parts' areas until they move to the one-service design (removed at integration).

// ErrRemovalAtRestart: Uninstall scheduled files still in use for deletion at the next restart.
var ErrRemovalAtRestart = errors.New("Paperboat was removed; files that are still in use are deleted when Windows restarts")

// WindowsProgramDataRoot is statedir.Base(). TODO(l9-p1): callers use statedir.
func WindowsProgramDataRoot() string { return statedir.Base() }

// Purge is Uninstall. TODO(l9-p4): pb uninstall calls adminapi uninstall, then Uninstall (amendment D15).
func Purge(ctx context.Context, _ string) error { return Uninstall(ctx) }

// PurgeForReset: reset is adminapi reset now. TODO(l9-p4).
func PurgeForReset(context.Context, string) error {
	return errors.New("reset is done by the Paperboat service (pb reset)")
}

// ReadWindowsOperatorMarker: the operator marker is gone (P1 deletes the operator gate). TODO(l9-p1).
func ReadWindowsOperatorMarker() (string, error) {
	install, err := statedir.ReadInstall()
	if err != nil {
		return "", err
	}
	return install.SID, nil
}

// CarrierOpenSSH: the carrier service is gone (one carrier in the host child). TODO(l9-p3).
func CarrierOpenSSH(context.Context) (int, error) { return 0, nil }
