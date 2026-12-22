package machineguard

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// procScans bounds the /proc walks of all listeners together: a refused caller may knock as often as it likes.
var procScans = make(chan struct{}, 4)

// socketHeldHere reports whether a process of this uid in this container's /proc holds the socket. Another container's
// processes are in their own /proc, and one this uid may not look at (more rights, or not dumpable) counts as absent.
func socketHeldHere(inode uint32) bool {
	procScans <- struct{}{}
	defer func() { <-procScans }()
	want := "socket:[" + strconv.FormatUint(uint64(inode), 10) + "]"
	processes, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, process := range processes {
		if name := process.Name(); name[0] < '1' || name[0] > '9' {
			continue
		}
		info, err := process.Info()
		if err != nil {
			continue
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int(stat.Uid) != os.Geteuid() {
			continue
		}
		directory := filepath.Join("/proc", process.Name(), "fd")
		descriptors, err := os.ReadDir(directory)
		if err != nil {
			continue
		}
		for _, descriptor := range descriptors {
			if target, err := os.Readlink(filepath.Join(directory, descriptor.Name())); err == nil && target == want {
				return true
			}
		}
	}
	return false
}

// udpSocketsOn lists this network namespace's UDP sockets on a port, whatever their address (/proc/net/udp, proc(5)).
func udpSocketsOn(port uint16) ([]socketOwner, error) {
	var owners []socketOwner
	for _, table := range []string{"/proc/net/udp", "/proc/net/udp6"} {
		content, err := os.ReadFile(table)
		if errors.Is(err, fs.ErrNotExist) && table == "/proc/net/udp6" {
			continue // a kernel without IPv6
		}
		if err != nil {
			return nil, err
		}
		for i, line := range strings.Split(strings.TrimSpace(string(content)), "\n") {
			if i == 0 {
				continue // the header
			}
			fields := strings.Fields(line)
			if len(fields) < 10 {
				return nil, errAttributionInconsistent
			}
			_, local, _ := strings.Cut(fields[1], ":")
			number, portErr := strconv.ParseUint(local, 16, 16)
			uid, uidErr := strconv.ParseUint(fields[7], 10, 32)
			inode, inodeErr := strconv.ParseUint(fields[9], 10, 32)
			if err := errors.Join(portErr, uidErr, inodeErr); err != nil {
				return nil, err
			}
			if uint16(number) == port {
				owners = append(owners, socketOwner{UID: uint32(uid), Inode: uint32(inode)})
			}
		}
	}
	return owners, nil
}
