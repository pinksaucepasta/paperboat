package statedir

import (
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// UserOverride returns the environment variable name for a process that is neither root nor an elevated Windows
// administrator, and "" otherwise. Tests and a login user's own tools may point config or runtime state elsewhere
// with it; paperboatd and `sudo pb ...` never take a state location from the environment. A test binary with its
// own local root (localtestroot, never honored by a shipped pb) keeps its overrides when it runs as root.
func UserOverride(name string) string {
	if Privileged() && localtestroot.Root() == "" {
		return ""
	}
	return os.Getenv(name)
}
