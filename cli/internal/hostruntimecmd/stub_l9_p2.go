//go:build windows

package hostruntimecmd

import (
	"context"
	"fmt"
	"io"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Stubs so P2 compiles on Windows; P6 provides the Windows paperboatd. L9 removes this file at integration.

// PaperboatdOptions are `pb daemon`'s flags (paperboatd_unix.go on Linux and macOS).
type PaperboatdOptions struct{ Foreground bool }

// RunPaperboatd on Windows is the Paperboat service. TODO(l9-p6).
func RunPaperboatd(_ context.Context, _ PaperboatdOptions, _, stderr io.Writer) int {
	fmt.Fprintln(stderr, "paperboatd: the Windows service is not built yet (TODO(l9-p6))")
	return 2
}

func foregroundRunning() bool { return false }

// accountRecord is the install record for another login user (set-user): the account's SID. TODO(l9-p6).
func accountRecord(name string, current statedir.Install) (statedir.Install, error) {
	return statedir.Install{}, fmt.Errorf("set-user on Windows: TODO(l9-p6)")
}
func foregroundSupervisorSeen() bool { return false }
