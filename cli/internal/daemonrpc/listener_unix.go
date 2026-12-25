//go:build !windows

package daemonrpc

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/ospeer"
)

// Listen takes a process lock that fences both stale-socket cleanup and the entire listener
// lifetime; one already held is localapi.ErrAlreadyRunning. Callers are authenticated by uid (checkPeer); the parent directories are the user's.
func Listen(addr string) (net.Listener, error) {
	path := strings.TrimPrefix(addr, "unix://")
	if !filepath.IsAbs(path) {
		return nil, errors.New("daemon socket path must be absolute")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	// The user's own directory permissions are theirs to choose; peers are authenticated by uid (checkPeer).
	lockPath := path + ".lock"
	fd, err := syscall.Open(lockPath, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	lock := os.NewFile(uintptr(fd), lockPath)
	if err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, localapi.ErrAlreadyRunning
		}
		return nil, err
	}
	success := false
	defer func() {
		if !success {
			syscall.Flock(fd, syscall.LOCK_UN)
			lock.Close()
		}
	}()
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("refusing to remove a non-socket daemon path")
		}
		conn, dialErr := net.DialTimeout("unix", path, 200*time.Millisecond)
		if dialErr == nil {
			conn.Close()
			return nil, localapi.ErrAlreadyRunning
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("cannot establish stale daemon socket: %w", dialErr)
		}
		if err = os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(path, 0600); err != nil {
		listener.Close()
		return nil, err
	}
	success = true
	return &ownedListener{Listener: listener, lock: lock}, nil
}

// Accept serves only this user's (or root's) processes: the socket's mode is the first fence, the peer's kernel
// credentials the second, as tailscale ipnauth GetConnIdentity reads them. Another account's connection is closed.
func (l *ownedListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if err := checkPeer(conn); err != nil {
			_ = conn.Close()
			continue
		}
		return conn, nil
	}
}

// checkPeer accepts a connection whose other end runs as this process's user or as root.
func checkPeer(conn net.Conn) error {
	identity, err := ospeer.Get(conn)
	if err != nil {
		return fmt.Errorf("read daemon socket peer: %w", err)
	}
	if !trustedPeerUID(identity.UID) {
		return fmt.Errorf("daemon socket peer runs as user %d, not %d", identity.UID, os.Geteuid())
	}
	return nil
}

func trustedPeerUID(uid int) bool { return uid == os.Geteuid() || uid == 0 }

type ownedListener struct {
	net.Listener
	lock *os.File
	once sync.Once
	err  error
}

func (l *ownedListener) Close() error {
	l.once.Do(func() {
		l.err = l.Listener.Close()
		syscall.Flock(int(l.lock.Fd()), syscall.LOCK_UN)
		l.err = errors.Join(l.err, l.lock.Close())
	})
	return l.err
}
