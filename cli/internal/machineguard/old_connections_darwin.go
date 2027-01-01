//go:build darwin

package machineguard

import (
	"errors"
	"fmt"
	"strconv"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// macOS has no call that ends another process's connection: the guard puts the packet its far end would end it with on the
// loopback interface, a reset (TCP) or "port unreachable" (HTTP/3), which the system applies to that one connection.
const (
	resetTries = 50 // a reset counts only at the very next byte the connection expects, which a fast download moves
	resetPause = 5 * time.Millisecond
)

func programAt(uid string, tuple socketTuple) (programRun, error) {
	var owners []pcb
	err := eachPCB(true, func(p pcb) {
		if p.tuple == tuple && livePCBState(p.state) {
			owners = append(owners, p)
		}
	})
	if err != nil {
		return programRun{}, err
	}
	if len(owners) != 1 || strconv.FormatUint(uint64(owners[0].uid), 10) != uid {
		return programRun{}, errOtherUsersProgram
	}
	started, err := startOf(owners[0].pid)
	return programRun{pid: owners[0].pid, started: started}, err
}

func eachPCB(tcp bool, each func(pcb)) error {
	name := "net.inet.udp.pcblist_n"
	if tcp {
		name = "net.inet.tcp.pcblist_n"
	}
	list, err := unix.SysctlRaw(name)
	if err != nil {
		return fmt.Errorf("read the open connections: %w", err)
	}
	return readPCBList(list, tcp, each)
}

func startOf(pid uint32) (uint64, error) {
	process, err := unix.SysctlKinfoProc("kern.proc.pid", int(pid))
	if err != nil {
		return 0, err
	}
	return uint64(process.Proc.P_starttime.Nano()), nil
}

func connectionsOf(run programRun) ([]openConnection, error) {
	if started, err := startOf(run.pid); err != nil || started != run.started {
		return nil, errors.Join(errAttributionNotFound, err)
	}
	var open []openConnection
	for _, tcp := range []bool{true, false} {
		err := eachPCB(tcp, func(p pcb) {
			if p.pid == run.pid && (!tcp || openPCBState(p.state)) {
				open = append(open, openConnection{socketTuple: p.tuple, udp: !tcp, seq: p.next, ack: p.sent})
			}
		})
		if err != nil {
			return nil, err
		}
	}
	return open, nil
}

// endConnections resets each connection, and again at the byte it expects by then while it is still open.
func endConnections(_ programRun, open []openConnection) error {
	if len(open) == 0 {
		return nil
	}
	loopback, err := openLoopback()
	if err != nil {
		return err
	}
	defer unix.Close(loopback)
	for try := 0; try < resetTries && len(open) > 0; try++ {
		left := map[socketTuple]bool{}
		for _, connection := range open {
			if _, err := unix.Write(loopback, endingPacket(connection)); err != nil {
				return err
			}
			left[connection.socketTuple] = !connection.udp
		}
		//paperboat:allow-source-policy sleep owner=machineguard reason=bounded-reset-retry-pacing
		time.Sleep(resetPause)
		open = nil
		err := eachPCB(true, func(p pcb) {
			if left[p.tuple] && openPCBState(p.state) {
				open = append(open, openConnection{socketTuple: p.tuple, seq: p.next, ack: p.sent})
			}
		})
		if err != nil {
			return err
		}
	}
	if len(open) > 0 {
		return errors.New("a connection outran its reset")
	}
	return nil
}

// openLoopback opens a packet device that writes to lo0.
func openLoopback() (int, error) {
	for device := 0; device < 256; device++ {
		fd, err := unix.Open("/dev/bpf"+strconv.Itoa(device), unix.O_RDWR|unix.O_CLOEXEC, 0)
		if errors.Is(err, unix.EBUSY) {
			continue
		}
		if err != nil {
			return -1, err
		}
		var request [32]byte // struct ifreq
		copy(request[:], "lo0")
		//lint:ignore SA1019 x/sys has no wrapper for BIOCSETIF; only the SYS_ constants are deprecated
		if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.BIOCSETIF, uintptr(unsafe.Pointer(&request[0]))); errno != 0 {
			unix.Close(fd)
			return -1, errno
		}
		if err := unix.IoctlSetPointerInt(fd, unix.BIOCSHDRCMPLT, 1); err != nil { // the packet is written as it is
			unix.Close(fd)
			return -1, err
		}
		return fd, nil
	}
	return -1, unix.EBUSY
}
