//go:build windows

package localapi

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// localAppData is the per-user root; a test binary may replace it (localtestroot).
func localAppData() (string, error) {
	if root := localtestroot.Root(); root != "" {
		return root, nil
	}
	return windows.KnownFolderPath(windows.FOLDERID_LocalAppData, windows.KF_FLAG_DEFAULT)
}

// Paths is the per-user local API layout. Windows uses a named pipe for the
// API endpoint and LocalAppData Known Folder for state. This avoids trusting a
// caller-controlled environment variable for the local security boundary.
type Paths struct {
	StateRoot   string
	RuntimeRoot string
	SocketPath  string
	LockPath    string
}

// DNSFile is where pb and the daemon keep verified addresses ("" without a profile); it creates nothing.
func DNSFile() string {
	base, err := localAppData()
	if err != nil {
		return ""
	}
	return filepath.Join(base, "Paperboat", "state", "dns.json")
}

// CurrentPaths is the host child's work pipe (WorkPaths), the same for every local client.
func CurrentPaths(uid int) (Paths, error) {
	if uid < 0 {
		return Paths{}, ErrInvalidConfig
	}
	return WorkPaths(), nil
}

// WindowsPaths resolves the local endpoint for an already authenticated OS
// user. LocalSystem callers use it to address the enrolled user's daemon
// without accidentally selecting LocalSystem's own pipe.
func WindowsPaths(stateRoot, ownerSID string) (Paths, error) {
	if !filepath.IsAbs(stateRoot) || filepath.Clean(stateRoot) != stateRoot {
		return Paths{}, ErrInvalidConfig
	}
	sid, err := windows.StringToSid(ownerSID)
	if err != nil || sid == nil || !sid.IsValid() || sid.String() != ownerSID {
		return Paths{}, ErrInvalidConfig
	}
	salt := ownerSID
	if root := localtestroot.Root(); root != "" {
		salt += "\x00" + root
	}
	digest := sha256.Sum256([]byte(salt))
	pipeSuffix := hex.EncodeToString(digest[:12])
	runtimeRoot := filepath.Join(stateRoot, "run")
	return Paths{
		StateRoot:   stateRoot,
		RuntimeRoot: runtimeRoot,
		SocketPath:  `\\.\pipe\paperboat-local-api-` + pipeSuffix,
		LockPath:    filepath.Join(stateRoot, "daemon.lock"),
	}, nil
}

// RemovalCandidates lists the state and runtime roots CurrentPaths resolves, which it never creates.
func RemovalCandidates(uid int) []string {
	paths, err := CurrentPaths(uid)
	if err != nil {
		return nil
	}
	return []string{paths.StateRoot, paths.RuntimeRoot}
}
