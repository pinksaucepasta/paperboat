//go:build darwin

package machineguard

import (
	"encoding/binary"
	"net/netip"
	"os"
	"syscall"
	"unsafe"
)

// macOS hides other processes' sockets from the TCP pcb list when the reading process descends from an app without
// network privacy access (seen on macOS 27: pb started by Homebrew's python got a list holding only its own
// sockets, so every local client was refused and saw a reset). The per-process descriptor interface behind lsof
// (libproc) is not filtered that way and the kernel opens it only to the process's own user, so finding the exact
// connecting socket in one of this user's processes proves the client is this user's.
// Layouts and numbers are xnu bsd/sys/proc_info.h (struct socket_fdinfo); another record length is no match.
const (
	sysProcInfo        = 336 // SYS_proc_info
	procCallListPIDs   = 1
	procCallPIDInfo    = 2
	procCallPIDFDInfo  = 3
	procUIDOnly        = 4
	procPIDListFDs     = 1
	procPIDFDSocket    = 3
	proxFDTypeSocket   = 2
	sockInfoTCP        = 2
	tcpStateOffset     = 344 // tcpsi_state, after the 80 byte in_sockinfo at 264
	socketFDInfoLen    = 792
	procFDLen          = 8
	maximumOwnPIDs     = 16384
	maximumOwnFDsPerID = 65536
)

// ownSocketEUID is a variable so a test can act as root.
var ownSocketEUID = os.Geteuid

func procInfo(call, pid, flavor int, arg uint64, buf []byte) (int, error) {
	var pointer unsafe.Pointer
	if len(buf) > 0 {
		pointer = unsafe.Pointer(&buf[0])
	}
	n, _, errno := syscall.Syscall6(sysProcInfo, uintptr(call), uintptr(pid), uintptr(flavor), uintptr(arg), uintptr(pointer), uintptr(len(buf)))
	if errno != 0 {
		return 0, errno
	}
	return int(n), nil
}

// ownSockets are the live TCP sockets the processes of this effective user hold.
var ownSockets = &scanFlight[map[socketTuple]struct{}]{fetch: scanOwnSockets}

// ownProcessHasSocket reports whether a process of this effective user holds the TCP socket of tuple. Any failure
// to read is no match. Root reads every user's processes, so for root holding a socket proves nothing.
func ownProcessHasSocket(tuple socketTuple) bool {
	if ownSocketEUID() == 0 {
		return false
	}
	sockets, err := ownSockets.get()
	_, held := sockets[tuple]
	return err == nil && held
}

func scanOwnSockets() (map[socketTuple]struct{}, error) {
	pids := make([]byte, 4*maximumOwnPIDs)
	n, err := procInfo(procCallListPIDs, procUIDOnly, ownSocketEUID(), 0, pids)
	if err != nil {
		return nil, err
	}
	sockets := map[socketTuple]struct{}{}
	info := make([]byte, socketFDInfoLen)
	var fds []byte
	for at := 0; at+4 <= n && at+4 <= len(pids); at += 4 {
		pid := int(int32(binary.LittleEndian.Uint32(pids[at:])))
		if pid <= 0 {
			continue
		}
		size, err := procInfo(procCallPIDInfo, pid, procPIDListFDs, 0, nil)
		if err != nil || size <= 0 || size > procFDLen*maximumOwnFDsPerID {
			continue
		}
		if size > len(fds) {
			fds = make([]byte, size)
		}
		got, err := procInfo(procCallPIDInfo, pid, procPIDListFDs, 0, fds)
		if err != nil {
			continue
		}
		for off := 0; off+procFDLen <= got && off+procFDLen <= len(fds); off += procFDLen {
			if binary.LittleEndian.Uint32(fds[off+4:]) != proxFDTypeSocket {
				continue
			}
			fd := int(int32(binary.LittleEndian.Uint32(fds[off:])))
			length, err := procInfo(procCallPIDFDInfo, pid, procPIDFDSocket, uint64(fd), info)
			if err != nil || length != socketFDInfoLen {
				continue
			}
			if tuple, ok := socketInfoTuple(info); ok {
				sockets[tuple] = struct{}{}
			}
		}
	}
	return sockets, nil
}

// socketInfoTuple is the tuple of a live TCP socket.
func socketInfoTuple(info []byte) (socketTuple, bool) {
	le, be := binary.LittleEndian, binary.BigEndian
	// A closed or time-wait socket a process still holds no longer owns its port: another user may reuse it.
	if le.Uint32(info[256:]) != sockInfoTCP || !livePCBState(le.Uint32(info[tcpStateOffset:])) {
		return socketTuple{}, false
	}
	// in_sockinfo at 264: foreign port, local port (network order), vflag at 288, foreign and local address unions
	// at 296 and 312; an IPv4 address is the last 4 bytes of its union.
	foreignPort, localPort := be.Uint16(info[264:]), be.Uint16(info[268:])
	var local, foreign netip.Addr
	switch {
	case info[288]&0x1 != 0:
		foreign, local = netip.AddrFrom4([4]byte(info[308:312])), netip.AddrFrom4([4]byte(info[324:328]))
	case info[288]&0x2 != 0:
		foreign, local = netip.AddrFrom16([16]byte(info[296:312])), netip.AddrFrom16([16]byte(info[312:328]))
	default:
		return socketTuple{}, false
	}
	return socketTuple{Source: netip.AddrPortFrom(local.Unmap(), localPort), Destination: netip.AddrPortFrom(foreign.Unmap(), foreignPort)}, true
}
