package machineguard

import (
	"os"
	"path/filepath"
	"strconv"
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
