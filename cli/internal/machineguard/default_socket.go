package machineguard

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"runtime"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// stateDir is where the guard keeps its reservations and local CA: DefaultStateDir, or in user mode (a container run
// with --user) a directory of the user's own state, which the guard then serves for that user alone.
func stateDir() string {
	if usermode.Enabled() {
		return filepath.Join(statedir.Base(), "machineguard")
	}
	return DefaultStateDir
}

// DefaultSocket is the guard's control socket (defaultSocket per system). A test binary with a test root
// (localtestroot, as localapi's work pipe) gets its own, so no test dials or replaces an installed guard.
func DefaultSocket() string {
	root := localtestroot.Root()
	if root == "" || defaultSocket == "" {
		if usermode.Enabled() {
			return filepath.Join(statedir.RunDir(), "machineguard", "control.sock")
		}
		return defaultSocket
	}
	if runtime.GOOS == "windows" {
		digest := sha256.Sum256([]byte(root))
		return defaultSocket + "-test-" + hex.EncodeToString(digest[:12])
	}
	return filepath.Join(root, "machineguard", "control.sock")
}
