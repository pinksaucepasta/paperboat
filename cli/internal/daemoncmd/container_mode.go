package daemoncmd

import (
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
)

// inContainerMode is a daemon in a pb daemon --foreground container, whoever started it; tests replace it.
var inContainerMode = hostruntimecmd.InContainerMode

// daemonEUID is the daemon's effective uid; tests replace it.
var daemonEUID = os.Geteuid

// containerSkipsGuard is the unsupported non-root container: its supervisor runs no machine guard, so the daemon
// runs without local machine names instead of failing to dial one. Root containers and system installs dial it.
func containerSkipsGuard() bool { return inContainerMode() && daemonEUID() != 0 }
