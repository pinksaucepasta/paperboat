//go:build linux || darwin

package adminapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/ospeer"
	"golang.org/x/sys/unix"
)

// ErrUnsafeRunDir means the socket directory is not owned by root (or, in user mode, by this process) or others can
// write it. paperboatd refuses to serve there: another account could replace the socket.
var ErrUnsafeRunDir = errors.New("the Paperboat socket directory is not safe (owner or permissions)")

// ErrAlreadyServing means another paperboatd answers on the admin socket.
var ErrAlreadyServing = errors.New("another Paperboat service already serves the admin socket")

// ListenUnix creates statedir.AdminSocket(): RunDir() must be (or is created) owned by root and not writable by
// group or others (0755); a leftover socket is removed only if it is a socket owned by root that nobody answers on;
// the new socket is 0666 so every local account can ask for status, and every operation is checked per connection
// with kernel peer credentials.
func ListenUnix() (net.Listener, error) {
	return listenUnixAt(statedir.RunDir(), statedir.AdminSocket())
}

func listenUnixAt(dir, path string) (net.Listener, error) {
	if err := ensureRunDir(dir); err != nil {
		return nil, err
	}
	if err := removeStaleSocket(path); err != nil {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	// The socket is world-connectable by design; the directory (root, 0755) is what keeps it from being replaced.
	if err := os.Chmod(path, 0o666); err != nil {
		return nil, errors.Join(err, listener.Close())
	}
	return listener, nil
}

func ensureRunDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return ErrUnsafeRunDir
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return ErrUnsafeRunDir
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !usermode.TrustedOwner(stat.Uid) {
		return fmt.Errorf("%w: %s", ErrUnsafeRunDir, dir)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%w: %s is writable by group or others", ErrUnsafeRunDir, dir)
	}
	return nil
}

// removeStaleSocket removes path only when it is a socket owned by a trusted account (root) that does not answer.
// Anything else at that path (a file, a link, another account's socket, a live service) is refused, never removed.
func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if info.Mode()&os.ModeSocket == 0 || !ok || !usermode.TrustedOwner(stat.Uid) {
		return fmt.Errorf("%w: %s is not a socket owned by root", ErrUnsafeRunDir, path)
	}
	if conn, dialErr := net.DialTimeout("unix", path, 200*time.Millisecond); dialErr == nil {
		_ = conn.Close()
		return ErrAlreadyServing
	}
	return os.Remove(path)
}

// installUID is the recorded login user's uid; a variable so tests use a fake record.
var installUID = func() (int, error) {
	record, err := statedir.ReadInstall()
	if err != nil {
		return -1, err
	}
	return record.UID, nil
}

var peerOf = ospeer.Get

// writeWithFile sends the answer with its open socket beside it.
func writeWithFile(conn net.Conn, response Response) error {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("the admin connection cannot carry a socket")
	}
	data, err := json.Marshal(response)
	if err != nil {
		return err
	}
	raw, err := response.file.SyscallConn()
	if err != nil {
		return err
	}
	var sent error
	// Not Fd(): that would make the socket blocking for the worker too.
	if err := raw.Control(func(fd uintptr) {
		_, _, sent = unixConn.WriteMsgUnix(append(data, '\n'), unix.UnixRights(int(fd)), nil)
	}); err != nil {
		return err
	}
	return sent
}

func platformConnPeer(conn net.Conn) (peer, error) {
	identity, err := peerOf(conn)
	if err != nil {
		return nil, err
	}
	return func() caller {
		role, loginUser := roleForUID(identity.UID)
		return caller{role: role, loginUser: loginUser, pid: identity.PID}
	}, nil
}

// roleForUID: root = admin; in user mode the service's own account is admin (and so also the user); the recorded
// login user = user; everyone else = other. No group makes an account admin (Fable B9: a macOS admin-group process
// needs no password, so it must still go through sudo). loginUser: uid is the recorded login user itself. Both come
// from one read of the install record, which every call to the service pays for.
func roleForUID(uid int) (role Role, loginUser bool) {
	own := usermode.Enabled() && uid == os.Geteuid()
	recorded, err := installUID()
	loginUser = own || err == nil && recorded >= 0 && uid == recorded
	switch {
	case uid == 0 || own:
		return RoleAdmin, loginUser
	case loginUser:
		return RoleUser, true
	}
	return RoleOther, false
}
