//go:build linux || darwin

package machineguard

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/ownerpath"
	"golang.org/x/sys/unix"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// releaseDefersPolicy is false: the daemon keeps a descriptor of the listening socket, so only the per-port rule
// removed by the release stops it from accepting.
const releaseDefersPolicy = false

func requirePrivilege() error {
	if os.Geteuid() != 0 && !usermode.Enabled() {
		return errors.New("machine guard must run as root")
	}
	return nil
}

func lockState(path string) (io.Closer, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errGuardRunning
		}
		return nil, err
	}
	return file, nil
}

func protectedDirectory(path string, mode os.FileMode) error {
	return protectedDirectoryPath(path, mode, false)
}

func protectedDirectoryPath(path string, mode os.FileMode, allowStickyLeaf bool) error {
	if !filepath.IsAbs(path) {
		return errors.New("machine guard directory must be absolute")
	}
	path = filepath.Clean(path)
	current := string(filepath.Separator)
	rootInfo, err := os.Lstat(current)
	if err != nil {
		return err
	}
	rootStat, ok := rootInfo.Sys().(*syscall.Stat_t)
	if !ok || rootStat.Uid != 0 || !rootInfo.IsDir() || rootInfo.Mode().Perm()&0022 != 0 {
		return errors.New("filesystem root must be root-owned and protected")
	}
	components := strings.Split(strings.TrimPrefix(path, string(filepath.Separator)), string(filepath.Separator))
	for i, component := range components {
		if component == "" {
			continue
		}
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			if err = os.Mkdir(current, mode); err != nil && !os.IsExist(err) {
				return err
			}
			info, err = os.Lstat(current)
		}
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !usermode.TrustedOwner(stat.Uid) {
			return errors.New("machine guard directories and ancestors must be root-owned")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// macOS has root-owned /var and /tmp symlinks. A trusted link is safe only
			// when its entire resolved path has the same ancestor protection.
			resolved, err := filepath.EvalSymlinks(current)
			if err != nil {
				return err
			}
			if err = protectedDirectoryPath(resolved, mode, i < len(components)-1 || allowStickyLeaf); err != nil {
				return err
			}
			current = resolved
			info, err = os.Lstat(current)
			if err != nil {
				return err
			}
		}
		stickyAncestor := (i < len(components)-1 || allowStickyLeaf) && (info.Mode()&os.ModeSticky != 0 || ownerpath.ContainerVolume(current))
		if !info.IsDir() || info.Mode().Perm()&0022 != 0 && !stickyAncestor {
			return errors.New("machine guard directory and ancestors must not be writable by other users")
		}
	}
	return nil
}

type unixControlListener struct{ *net.UnixListener }

func (l unixControlListener) Accept() (controlConn, error) {
	conn, err := l.AcceptUnix()
	if err != nil {
		return nil, err
	}
	return &unixControlConn{conn}, nil
}

type unixControlConn struct{ *net.UnixConn }

func (c *unixControlConn) Identity() (string, error) {
	uid, err := peerUID(c.UnixConn)
	return strconv.FormatUint(uint64(uid), 10), err
}

func (c *unixControlConn) Receive() (request, error) {
	data, err := readFrame(c.UnixConn)
	if err != nil {
		return request{}, err
	}
	var in request
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&in); err != nil {
		return in, err
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return in, errors.New("invalid guard request")
	}
	return in, nil
}

func (c *unixControlConn) Send(out response, listener net.Listener) error {
	var rights []byte
	if listener != nil {
		file, err := listener.(interface{ File() (*os.File, error) }).File()
		if err != nil {
			return err
		}
		defer file.Close()
		fd, err := socketDescriptor(file)
		if err != nil {
			return err
		}
		rights = unix.UnixRights(fd)
	}
	data, err := json.Marshal(out)
	if err != nil {
		return err
	}
	if err = c.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	n, _, err := c.WriteMsgUnix([]byte{0}, rights, nil)
	if err != nil {
		return err
	}
	if n != 1 {
		return io.ErrShortWrite
	}
	return writeFrame(c.UnixConn, data)
}

func listenControl(path string) (controlListener, error) {
	// Every OS user of the computer reaches root's guard and is authenticated by peer credentials (a service umask may
	// have created its directory as 0700); a guard without root serves its own user alone.
	directoryMode, socketMode := os.FileMode(0o755), os.FileMode(0o666)
	if usermode.Enabled() {
		directoryMode, socketMode = 0o700, 0o600
	}
	if err := protectedDirectory(filepath.Dir(path), directoryMode); err != nil {
		return nil, err
	}
	if err := os.Chmod(filepath.Dir(path), directoryMode); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("refusing non-socket guard path")
		}
		conn, e := net.DialTimeout("unix", path, 100*time.Millisecond)
		if e == nil {
			conn.Close()
			return nil, errors.New("machine guard socket already active")
		}
		if err = os.Remove(path); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(path, socketMode); err != nil {
		listener.Close()
		return nil, err
	}
	return unixControlListener{listener}, nil
}

//paperboat:allow-source-policy atomic-replacement owner=machineguard reason=platform-state-publication
func replaceStateFile(source, target string) error { return os.Rename(source, target) }

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := directory.Sync()
	return errors.Join(syncErr, directory.Close())
}

func classifyProtectedBindError(err error) error {
	if errors.Is(err, syscall.EADDRINUSE) {
		return ErrPortInUse
	}
	if usermode.Enabled() && errors.Is(err, syscall.EACCES) { // root may open every port
		return listenerRefusal{reason: LowPortsRefused}
	}
	return err
}

// socketDescriptor reads file's descriptor without os.File.Fd, which switches the socket's open file description,
// shared with the original listener or connection, to blocking mode: their Accept/Read then pin a thread and ignore
// deadlines and Close.
func socketDescriptor(file *os.File) (int, error) {
	raw, err := file.SyscallConn()
	if err != nil {
		return -1, err
	}
	fd := -1
	if err := raw.Control(func(descriptor uintptr) { fd = int(descriptor) }); err != nil {
		return -1, err
	}
	return fd, nil
}
