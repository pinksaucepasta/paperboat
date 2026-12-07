//go:build darwin || linux

package hostruntimecmd

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

// installRunningBinaryIn installs with the pb command link in directory instead of /usr/local/bin.
func installRunningBinaryIn(ctx context.Context, executable string, source installsource.Source, directory, controlURL string) (string, error) {
	previous := systemCommandDirectory
	systemCommandDirectory = directory
	defer func() { systemCommandDirectory = previous }()
	return InstallRunningBinary(ctx, executable, source, controlURL)
}
