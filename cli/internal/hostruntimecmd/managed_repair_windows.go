//go:build windows

package hostruntimecmd

import (
	"context"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
)

// EnrolledInstallation reports whether the current user has a paired Paperboat installation: the one thing the
// elevated repair restores. It reads the installation record, which the user may read, and asks for no approval.
func EnrolledInstallation() (bool, error) {
	installed, err := hostinstall.LoadWindowsRuntimeConfig()
	if runtimeCausesOnly(err, os.ErrNotExist, hostinstall.ErrNotInstalled) {
		return false, nil
	}
	return err == nil && !installed.EnrollmentPending, err
}
