//go:build windows

package localapi

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// Paths is the per-user local API layout. Windows uses a named pipe for the
// API endpoint and LocalAppData Known Folder for state. This avoids trusting a
// caller-controlled environment variable for the local security boundary.
type Paths struct {
	StateRoot   string
	RuntimeRoot string
	SocketPath  string
	LockPath    string
}

// DNSFile is where pb and the daemon keep verified addresses; it creates nothing.
func DNSFile() string {
	if root := localtestroot.Root(); root != "" {
		return filepath.Join(root, "Paperboat", "state", "dns.json")
	}
	return filepath.Join(statedir.RuntimeDir(), "daemon", "dns.json")
}

// CurrentPaths is the work pipe layout: the host child's local API state in statedir.RuntimeDir()\daemon and the
// user's pipe statedir.WorkPipe(SID). The owner is the current process user (the login user for the host child).
func CurrentPaths(uid int) (Paths, error) {
	if uid < 0 {
		return Paths{}, ErrInvalidConfig
	}
	tokenUser, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	if err != nil {
		return Paths{}, errors.Join(ErrInvalidConfig, err)
	}
	if tokenUser == nil || tokenUser.User.Sid == nil || !tokenUser.User.Sid.IsValid() {
		return Paths{}, ErrInvalidConfig
	}
	return WindowsPaths(defaultStateRoot(), tokenUser.User.Sid.String())
}

func defaultStateRoot() string {
	if root := localtestroot.Root(); root != "" {
		return filepath.Join(filepath.Clean(root), "Paperboat", "state")
	}
	return filepath.Join(statedir.RuntimeDir(), "daemon")
}

// WindowsPaths resolves the work pipe for an already authenticated login user: statedir.WorkPipe(ownerSID); a test
// binary with a test root (localtestroot) gets its own name.
func WindowsPaths(stateRoot, ownerSID string) (Paths, error) {
	if !filepath.IsAbs(stateRoot) || filepath.Clean(stateRoot) != stateRoot {
		return Paths{}, ErrInvalidConfig
	}
	sid, err := windows.StringToSid(ownerSID)
	if err != nil || sid == nil || !sid.IsValid() || sid.String() != ownerSID {
		return Paths{}, ErrInvalidConfig
	}
	pipe := statedir.WorkPipe(ownerSID)
	if root := localtestroot.Root(); root != "" {
		digest := sha256.Sum256([]byte(ownerSID + "\x00" + root))
		pipe += "-test-" + hex.EncodeToString(digest[:12])
	}
	return Paths{
		StateRoot:   stateRoot,
		RuntimeRoot: filepath.Join(stateRoot, "run"),
		SocketPath:  pipe,
		LockPath:    filepath.Join(stateRoot, "daemon.lock"),
	}, nil
}

// RemovalCandidates lists the state root CurrentPaths resolves, which it never creates.
func RemovalCandidates(uid int) []string {
	paths, err := CurrentPaths(uid)
	if err != nil {
		return nil
	}
	return []string{paths.StateRoot}
}
