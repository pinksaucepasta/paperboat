//go:build windows

package machineguard

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard/wfp"
)

var (
	getExtendedUDPTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedUdpTable")
	setTCPEntry         = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("SetTcpEntry")
)

const udpTableOwnerPID = 1 // UDP_TABLE_OWNER_PID

func programAt(uid string, tuple socketTuple) (programRun, error) {
	rows, err := lookupTCPOwners(tuple)
	if err != nil {
		return programRun{}, err
	}
	if len(rows) != 1 {
		return programRun{}, errAttributionNotFound
	}
	if sid, err := processUserSID(rows[0].UID, rows[0].bound); err != nil || sid != uid {
		return programRun{}, errors.Join(errOtherUsersProgram, err)
	}
	started, err := processStart(rows[0].UID)
	return programRun{pid: rows[0].UID, started: started}, err
}

func processStart(pid uint32) (uint64, error) {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(process)
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(process, &created, &exited, &kernel, &user); err != nil {
		return 0, err
	}
	return uint64(created.HighDateTime)<<32 | uint64(created.LowDateTime), nil
}

// connectionsOf is a program's TCP connections. Windows lists a UDP socket without its far end: endConnections stops HTTP/3 from
// each of them.
func connectionsOf(run programRun) ([]openConnection, error) {
	if started, err := processStart(run.pid); err != nil || started != run.started {
		return nil, errors.Join(errAttributionNotFound, err)
	}
	var open []openConnection
	for _, family := range []uint32{windows.AF_INET, windows.AF_INET6} {
		table, err := readTCPTable(family)
		if err != nil {
			return nil, err
		}
		rows, err := tcpOwners(table, family == windows.AF_INET6, func(row tcpOwner) bool {
			return row.UID == run.pid && (row.Live || row.opening) && processBoundConnection(int64(run.started), row.bound)
		})
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			open = append(open, openConnection{socketTuple: row.Tuple})
		}
	}
	return open, nil
}

// endConnections resets the connections: IPv4 ones in the TCP table, IPv6 ones, which that cannot change, by a filter on
// exactly each of them, beside one on HTTP/3 from the program's UDP ports.
func endConnections(run programRun, open []openConnection) error {
	var failed error
	var v6 []wfp.Connection
	for _, connection := range open {
		if !connection.Source.Addr().Is4() {
			v6 = append(v6, wfp.Connection{Local: connection.Source, Remote: connection.Destination})
			continue
		}
		if err := resetIPv4(connection.socketTuple); err != nil {
			if left, _ := lookupTCPOwners(connection.socketTuple); len(left) > 0 { // else it ended meanwhile
				failed = errors.Join(failed, err)
			}
		}
	}
	quic, err := udpPorts(run)
	return errors.Join(failed, err, wfp.End(quic, v6))
}

// udpPorts is the local ports of the UDP sockets of a program that still runs.
func udpPorts(run programRun) ([]uint16, error) {
	var ports []uint16
	for _, family := range []struct{ id, length, port uint32 }{{windows.AF_INET, 12, 4}, {windows.AF_INET6, 28, 20}} { // MIB_UDPROW_OWNER_PID, MIB_UDP6ROW_OWNER_PID
		table, err := readOwnerTable(getExtendedUDPTable, family.id, udpTableOwnerPID)
		if err != nil {
			return nil, err
		}
		rows := table[4:]
		for count := binary.LittleEndian.Uint32(table); count > 0 && len(rows) >= int(family.length); count, rows = count-1, rows[family.length:] {
			if port := binary.BigEndian.Uint16(rows[family.port:]); binary.LittleEndian.Uint32(rows[family.port+4:]) == run.pid && !slices.Contains(ports, port) {
				ports = append(ports, port)
			}
		}
	}
	if started, err := processStart(run.pid); err != nil || started != run.started {
		return nil, errors.Join(errAttributionNotFound, err)
	}
	return ports, nil
}

func resetIPv4(tuple socketTuple) error {
	const deleteTCB = 12 // MIB_TCP_STATE_DELETE_TCB
	address := func(a netip.Addr) uint32 { raw := a.As4(); return binary.NativeEndian.Uint32(raw[:]) }
	port := func(p uint16) uint32 { return uint32(p>>8 | p<<8) }
	row := [5]uint32{deleteTCB, address(tuple.Source.Addr()), port(tuple.Source.Port()), address(tuple.Destination.Addr()), port(tuple.Destination.Port())}
	if result, _, _ := setTCPEntry.Call(uintptr(unsafe.Pointer(&row))); result != 0 {
		return fmt.Errorf("end a TCP connection: %w", windows.Errno(result))
	}
	return nil
}
