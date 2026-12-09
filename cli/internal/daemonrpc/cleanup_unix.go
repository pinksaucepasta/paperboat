//go:build !windows

package daemonrpc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/ownerpath"
)

// cleanupCanonicalAddress removes the persistent RPC lock only after its caller
// has confirmed daemon termination. Ordinary listener shutdown keeps the lock.
func cleanupCanonicalAddress(ctx context.Context, address string) error {
	path := strings.TrimPrefix(address, "unix://")
	if filepath.Base(path) != "daemon.sock" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("invalid daemon cleanup address")
	}
	// Accept only finite platform runtime namespaces, never an arbitrary
	// PAPERBOAT_DAEMON_SOCK override supplied to the process.
	allowed, err := cleanupAddresses()
	if err != nil {
		return err
	}
	matched := false
	for _, candidate := range allowed {
		if path == candidate {
			matched = true
		}
	}
	if !matched {
		return errors.New("invalid daemon cleanup namespace")
	}
	return cleanupUnusedAddress(ctx, path)
}

// CleanupUnusedAddresses includes Linux's finite default fallback locations
// because the socket's removal can already have changed DefaultAddress.
func CleanupUnusedAddresses(ctx context.Context) error {
	addresses, err := cleanupAddresses()
	if err != nil {
		return err
	}
	var result error
	seen := map[string]bool{}
	for _, path := range addresses {
		if seen[path] {
			continue
		}
		seen[path] = true
		if ctx == nil {
			return errors.New("missing daemon cleanup context")
		}
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		result = errors.Join(result, cleanupCanonicalAddress(ctx, path))
	}
	return result
}

func cleanupAddresses() ([]string, error) {
	if runtime.GOOS == "darwin" {
		paths, err := localapi.CurrentPaths(os.Geteuid())
		if err != nil {
			return nil, err
		}
		return []string{filepath.Join(paths.RuntimeRoot, "daemon.sock")}, nil
	}
	allowed := []string{filepath.Join("/run/user", fmt.Sprint(os.Geteuid()), "paperboat", "daemon.sock"), filepath.Join(os.TempDir(), fmt.Sprintf("paperboat-%d", os.Geteuid()), "daemon.sock")}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		allowed = append(allowed, filepath.Join(xdg, "paperboat", "daemon.sock"))
	}
	return allowed, nil
}

func cleanupUnusedAddress(ctx context.Context, path string) (resultErr error) {
	if ctx == nil {
		return errors.New("missing daemon cleanup context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	directory, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	owner, ok := directory.Sys().(*syscall.Stat_t)
	if !ok || !directory.IsDir() || int(owner.Uid) != os.Geteuid() || directory.Mode().Perm() != 0700 {
		return errors.New("untrusted daemon cleanup directory")
	}
	// Root's home on macOS is below /var, a root-owned link: CheckAncestors follows it and checks its target too.
	if err := ownerpath.CheckAncestors(dir, os.Geteuid()); err != nil {
		// TMPDIR below a directory other accounts can change (a harness's 0777 work dir): a swapped path could lead
		// elsewhere, so nothing there is removed, but the daemon's stop is what this step proves, and a stopped daemon
		// must not fail the reset or uninstall and keep the old credentials (P-10). A socket that answers still does.
		return refuseAnsweringSocket(path)
	}
	lockPath := path + ".lock"
	fd, err := syscall.Open(lockPath, syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
			return removeEmptyRuntimeDirectory(dir)
		}
		// A socket without its lock: open the lock as Listen does (create, never exclusive), so a daemon starting now
		// and this cleanup exclude each other and the stale-socket removal below never unlinks a socket that daemon
		// just bound. The lock is removed only while held; a refused cleanup may leave it, which blocks no daemon.
		fd, err = syscall.Open(lockPath, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0600)
	}
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), lockPath)
	defer func() { resultErr = errors.Join(resultErr, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || int(st.Uid) != os.Geteuid() || st.Nlink != 1 {
		return errors.New("untrusted daemon cleanup lock")
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, syscall.Flock(fd, syscall.LOCK_UN)) }()
	named, err := os.Lstat(lockPath)
	if err != nil {
		return err
	}
	if !os.SameFile(info, named) {
		return errors.New("daemon cleanup lock changed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// With the lock held no daemon serves this socket (Listen takes the lock first): what is left is a killed
	// daemon's file, which Listen would replace too.
	if err := removeStaleSocket(path); err != nil {
		return err
	}
	if err := os.Remove(lockPath); err != nil {
		return err
	}
	return removeEmptyRuntimeDirectory(dir)
}

// refuseAnsweringSocket fails only when a daemon still answers on path; it changes nothing.
func refuseAnsweringSocket(path string) error {
	conn, err := net.DialTimeout("unix", path, 200*time.Millisecond)
	if err != nil {
		return nil
	}
	_ = conn.Close()
	return errors.New("daemon socket still present")
}

// removeStaleSocket removes a daemon socket nobody answers on, as Listen does before it binds: a daemon that was
// killed (SIGKILL, a container stop) never unlinks it, and its stop was what the cleanup waited for (P-01, P-10).
// A socket that answers is a running daemon; a path that is not a socket is never removed.
func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return errors.New("daemon socket path is not a socket")
	}
	conn, dialErr := net.DialTimeout("unix", path, 200*time.Millisecond)
	if dialErr == nil {
		_ = conn.Close()
		return errors.New("daemon socket still present")
	}
	if errors.Is(dialErr, os.ErrNotExist) {
		return nil // the stopping daemon unlinked it after the Lstat
	}
	if !errors.Is(dialErr, syscall.ECONNREFUSED) {
		return fmt.Errorf("daemon socket still present: %w", dialErr)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func removeEmptyRuntimeDirectory(dir string) error {
	err := os.Remove(dir)
	if errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST) || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
