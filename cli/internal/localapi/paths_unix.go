//go:build darwin || linux

package localapi

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
)

type Paths struct {
	StateRoot   string
	RuntimeRoot string
	SocketPath  string
	LockPath    string
}

// DNSFile is where pb and the daemon keep verified addresses ("" without a home); it creates nothing.
func DNSFile() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	root, err := userStateRoot(os.Getenv, home)
	if err != nil {
		return ""
	}
	return filepath.Join(root, "dns.json")
}

// CurrentPaths is the work socket every local client and the host child agree on (WorkPaths). uid is kept for the
// callers' signature only: the address no longer depends on the caller.
func CurrentPaths(uid int) (Paths, error) {
	if uid < 0 {
		return Paths{}, ErrInvalidConfig
	}
	return WorkPaths(), nil
}

func ResolvePaths(environ func(string) string, home string, uid int) (Paths, error) {
	if environ == nil || !filepath.IsAbs(home) || uid < 0 {
		return Paths{}, ErrInvalidConfig
	}
	stateRoot, err := userStateRoot(environ, home)
	if err != nil {
		return Paths{}, err
	}
	if err := ensureOwnerDirectory(stateRoot, uid); err != nil {
		return Paths{}, err
	}
	// The daemon is a system service that starts at boot, when no login session (XDG_RUNTIME_DIR, /run/user/<uid>,
	// TMPDIR) exists: the socket lives in the protected state directory so daemon, GUI and SSH clients always agree.
	runtimeRoot := filepath.Join(stateRoot, "run")
	if err := ensureOwnerDirectory(runtimeRoot, uid); err != nil {
		return Paths{}, err
	}
	result := Paths{StateRoot: stateRoot, RuntimeRoot: runtimeRoot, SocketPath: filepath.Join(runtimeRoot, "local-api.sock"), LockPath: filepath.Join(stateRoot, "daemon.lock")}
	if len(result.SocketPath) > maxUnixSocketPath {
		return Paths{}, ErrInvalidConfig
	}
	return result, nil
}

func userStateRoot(environ func(string) string, home string) (string, error) {
	if runtime.GOOS == "linux" {
		if base := environ("XDG_STATE_HOME"); base != "" {
			// A relative XDG_STATE_HOME is ignored, as the XDG spec says, and the default is used.
			if filepath.IsAbs(base) {
				return filepath.Join(filepath.Clean(base), "paperboat"), nil
			}
		}
		return filepath.Join(home, ".local", "state", "paperboat"), nil
	}
	return filepath.Join(home, "Library", "Application Support", "Paperboat", "state"), nil
}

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

// RemovalCandidates lists every state and runtime root CurrentPaths may resolve for uid, without creating
// any of them, so uninstall can find what to delete.
func RemovalCandidates(uid int) []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	var paths []string
	if stateRoot, err := userStateRoot(os.Getenv, home); err == nil {
		paths = append(paths, stateRoot)
	}
	if runtime.GOOS == "linux" && uid != 0 {
		if base := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(base) {
			paths = append(paths, filepath.Join(filepath.Clean(base), "paperboat"))
		}
		paths = append(paths, filepath.Join("/run/user", strconv.Itoa(uid), "paperboat"))
	}
	return paths
}
