package machineguard

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"runtime"

	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// DefaultSocket is the guard's control socket (defaultSocket per system). A test binary with a test root
// (localtestroot, as localapi's work pipe) gets its own, so no test dials or replaces an installed guard.
func DefaultSocket() string {
	root := localtestroot.Root()
	if root == "" || defaultSocket == "" {
		return defaultSocket
	}
	if runtime.GOOS == "windows" {
		digest := sha256.Sum256([]byte(root))
		return defaultSocket + "-test-" + hex.EncodeToString(digest[:12])
	}
	return filepath.Join(root, "machineguard", "control.sock")
}
