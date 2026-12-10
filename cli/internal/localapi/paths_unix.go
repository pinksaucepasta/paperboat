//go:build darwin || linux

package localapi

import (
	"os"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

type Paths struct {
	StateRoot   string
	RuntimeRoot string
	SocketPath  string
	LockPath    string
}

// DNSFile is where pb and the daemon keep verified addresses; it creates nothing. A root process has none: it must
// not leave a root-owned file in the login user's state (B8).
func DNSFile() string {
	if statedir.Privileged() {
		return ""
	}
	paths := resolve(statedir.UserOverride)
	return filepath.Join(paths.StateRoot, "dns.json")
}

// CurrentPaths is the work socket layout: the host child's local API state in statedir.RuntimeDir()/daemon and its
// socket at statedir.WorkSocket() (a directory paperboatd creates for the login user). The directories are created
// only by a process that is not root (the host child itself), or by a test binary with its own local root.
func CurrentPaths(uid int) (Paths, error) {
	return ResolvePaths(statedir.UserOverride, "", uid)
}

// ResolvePaths is CurrentPaths with the environment given: PAPERBOAT_RUNTIME_STATE_ROOT (absolute) moves the whole
// layout below it (state in <root>/daemon, socket in <root>/run), for tests and a login user's own tools. home is
// no longer used: nothing of the local API lives in a home directory.
func ResolvePaths(environ func(string) string, _ string, uid int) (Paths, error) {
	if environ == nil || uid < 0 {
		return Paths{}, ErrInvalidConfig
	}
	result := resolve(environ)
	if len(result.SocketPath) > maxUnixSocketPath {
		return Paths{}, ErrInvalidConfig
	}
	if os.Geteuid() == 0 && !usermode.Enabled() && localtestroot.Root() == "" {
		return result, nil
	}
	if err := ensureOwnerDirectory(result.StateRoot, uid); err != nil {
		return Paths{}, err
	}
	// Best effort: paperboatd made RunDir()/user for the login user; a test root is the caller's own.
	_ = ensureOwnerDirectory(result.RuntimeRoot, uid)
	return result, nil
}

func resolve(environ func(string) string) Paths {
	if root := environ(helperRuntimeRootEnv); filepath.IsAbs(root) {
		root = filepath.Clean(root)
		state := filepath.Join(root, "daemon")
		run := filepath.Join(root, "run")
		return Paths{StateRoot: state, RuntimeRoot: run, SocketPath: filepath.Join(run, "pb.sock"), LockPath: filepath.Join(state, "daemon.lock")}
	}
	state := filepath.Join(statedir.RuntimeDir(), "daemon")
	socket := statedir.WorkSocket()
	return Paths{StateRoot: state, RuntimeRoot: filepath.Dir(socket), SocketPath: socket, LockPath: filepath.Join(state, "daemon.lock")}
}

// helperRuntimeRootEnv is hostruntime/config.RuntimeRootEnv (not imported: that package imports this one's users).
const helperRuntimeRootEnv = "PAPERBOAT_RUNTIME_STATE_ROOT"

func ensureOwnerDirectory(path string, uid int) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return ErrInvalidConfig
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	// This is Paperboat's own directory: keep it 0700 when it is ours. How the user set up the directories
	// above it (owner, mode, links) is their choice and never refused.
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return ErrInvalidConfig
	}
	if fileOwner(info) == uid && info.Mode().Perm()&0o077 != 0 {
		return os.Chmod(path, 0o700)
	}
	return nil
}

// RemovalCandidates lists the local API state root CurrentPaths resolves, without creating it.
func RemovalCandidates(int) []string {
	return []string{resolve(statedir.UserOverride).StateRoot}
}
