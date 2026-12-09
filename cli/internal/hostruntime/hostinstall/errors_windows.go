//go:build windows

package hostinstall

import (
	"context"
	"errors"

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

// Bridges for callers in other parts' areas until they move to the one-service design (removed at integration).

// ErrRemovalAtRestart: Uninstall scheduled files still in use for deletion at the next restart.
var ErrRemovalAtRestart = errors.New("Paperboat was removed; files that are still in use are deleted when Windows restarts")

// Purge is Uninstall. TODO(l9-p4): pb uninstall calls adminapi uninstall, then Uninstall (amendment D15).
func Purge(ctx context.Context, _ string) error { return Uninstall(ctx) }
