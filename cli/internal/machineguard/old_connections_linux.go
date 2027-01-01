//go:build linux

package machineguard

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	tcpSynSent       = 2
	sockDestroy      = 21 // SOCK_DESTROY (linux/sock_diag.h)
	inetDiagSockID   = 48 // sizeof(struct inet_diag_sockid)
	maxDiagDumpBytes = 64 << 20
)

// programAt is the one process of uid that holds the client socket of tuple.
func programAt(uid string, tuple socketTuple) (programRun, error) {
	owners, err := lookupOwnersINETDiag(tuple)
	if err != nil {
		return programRun{}, err
	}
	if len(owners) != 1 || owners[0].Inode == 0 || strconv.FormatUint(uint64(owners[0].UID), 10) != uid {
		return programRun{}, errOtherUsersProgram
	}
	processes, err := os.ReadDir("/proc")
	if err != nil {
		return programRun{}, err
	}
	for _, process := range processes {
		pid, err := strconv.ParseUint(process.Name(), 10, 32)
		if err != nil {
			continue
		}
		info, err := process.Info()
		if err != nil {
			continue
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); !ok || strconv.FormatUint(uint64(stat.Uid), 10) != uid && stat.Uid != 0 { // root: a process that hides its memory
			continue
		}
		if sockets, err := socketsOf(uint32(pid)); err == nil && sockets[owners[0].Inode] {
			started, err := startOf(uint32(pid))
			return programRun{pid: uint32(pid), started: started}, err
		}
	}
	return programRun{}, errAttributionNotFound
}

// socketsOf is the inodes of the sockets a process has open.
func socketsOf(pid uint32) (map[uint32]bool, error) {
	directory := filepath.Join("/proc", strconv.FormatUint(uint64(pid), 10), "fd")
	descriptors, err := os.ReadDir(directory)
	if err != nil {
		return nil, err
	}
	sockets := map[uint32]bool{}
	for _, descriptor := range descriptors {
		target, _ := os.Readlink(filepath.Join(directory, descriptor.Name()))
		if inode, ok := strings.CutPrefix(target, "socket:["); ok {
			if number, err := strconv.ParseUint(strings.TrimSuffix(inode, "]"), 10, 32); err == nil {
				sockets[uint32(number)] = true
			}
		}
	}
	return sockets, nil
}

// startOf is when a process started: field 22 of /proc/<pid>/stat, counted after the name, which can hold anything.
func startOf(pid uint32) (uint64, error) {
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.FormatUint(uint64(pid), 10), "stat"))
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	if len(fields) < 20 {
		return 0, errors.New("unreadable process start time")
	}
	return strconv.ParseUint(fields[19], 10, 64)
}

func connectionsOf(run programRun) ([]openConnection, error) {
	sockets, err := socketsOf(run.pid)
	if err != nil {
		return nil, err
	}
	if started, err := startOf(run.pid); err != nil || started != run.started {
		return nil, errors.Join(errAttributionNotFound, err)
	}
	var open []openConnection
	for _, protocol := range []uint8{unix.IPPROTO_TCP, unix.IPPROTO_UDP} {
		for _, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
			request := inetDiagRequest(socketTuple{Source: netip.AddrPortFrom(netip.IPv4Unspecified(), 0), Destination: netip.AddrPortFrom(netip.IPv4Unspecified(), 0)}, 1)
			binary.NativeEndian.PutUint16(request[6:], unix.NLM_F_REQUEST|unix.NLM_F_DUMP)
			request[unix.NLMSG_HDRLEN], request[unix.NLMSG_HDRLEN+1] = family, protocol
			binary.NativeEndian.PutUint32(request[unix.NLMSG_HDRLEN+4:], 1<<tcpEstablished|1<<tcpSynSent) // for UDP: connected
			err := sockDiag(request, func(data []byte) error {
				owner, err := parseInetDiagMessage(data)
				if err == nil && sockets[owner.Inode] {
					open = append(open, openConnection{socketTuple: owner.Tuple, udp: protocol == unix.IPPROTO_UDP, id: append([]byte{family}, data[4:4+inetDiagSockID]...)})
				}
				return err
			})
			if err != nil && !errors.Is(err, unix.ENOENT) { // no IPv6, or no UDP diagnostics, in this kernel
				return nil, err
			}
		}
	}
	return open, nil
}

// endConnections aborts each connection in the kernel: the program reads an error at once. One that is gone is no failure; a
// kernel without SOCK_DESTROY leaves them open.
func endConnections(_ programRun, open []openConnection) (failed error) {
	for _, connection := range open {
		request := make([]byte, unix.NLMSG_HDRLEN+inetDiagReqLen)
		binary.NativeEndian.PutUint32(request[0:], uint32(len(request)))
		binary.NativeEndian.PutUint16(request[4:], sockDestroy)
		binary.NativeEndian.PutUint16(request[6:], unix.NLM_F_REQUEST|unix.NLM_F_ACK)
		binary.NativeEndian.PutUint32(request[8:], 1)
		request[unix.NLMSG_HDRLEN], request[unix.NLMSG_HDRLEN+1] = connection.id[0], unix.IPPROTO_TCP
		if connection.udp {
			request[unix.NLMSG_HDRLEN+1] = unix.IPPROTO_UDP
		}
		binary.NativeEndian.PutUint32(request[unix.NLMSG_HDRLEN+4:], ^uint32(0))
		copy(request[unix.NLMSG_HDRLEN+8:], connection.id[1:])
		if err := sockDiag(request, func([]byte) error { return nil }); !errors.Is(err, unix.ENOENT) {
			failed = errors.Join(failed, err)
		}
	}
	return failed
}

// sockDiag sends one request and hands every answer to each until the kernel is done.
func sockDiag(request []byte, each func([]byte) error) error {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, unix.NETLINK_SOCK_DIAG)
	if err != nil {
		return fmt.Errorf("open sock_diag: %w", err)
	}
	defer unix.Close(fd)
	timeout := unix.NsecToTimeval(int64(switchDelay))
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &timeout); err != nil {
		return err
	}
	if err := unix.Sendto(fd, request, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return err
	}
	buffer := make([]byte, 64<<10)
	for read := 0; read < maxDiagDumpBytes; {
		n, _, err := unix.Recvfrom(fd, buffer, 0)
		if err != nil {
			return fmt.Errorf("read sock_diag answer: %w", err)
		}
		read += n
		messages, err := syscall.ParseNetlinkMessage(buffer[:n])
		if err != nil {
			return err
		}
		for _, message := range messages {
			switch message.Header.Type {
			case unix.NLMSG_DONE:
				return nil
			case unix.NLMSG_ERROR:
				if len(message.Data) < 4 {
					return errAttributionInconsistent
				}
				if code := -int32(binary.NativeEndian.Uint32(message.Data)); code != 0 {
					return syscall.Errno(code)
				}
				return nil
			case unix.SOCK_DIAG_BY_FAMILY:
				if err := each(message.Data); err != nil {
					return err
				}
			}
		}
	}
	return errors.New("the socket list is too long")
}
