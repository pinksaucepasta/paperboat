//go:build windows

package machineguard

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard/wfp"
)

var setTCPEntry = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("SetTcpEntry")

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

// connectionsOf is a program's TCP connections. Windows lists a UDP socket without its far end: endConnections stops HTTP/3 for
// the whole program.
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
// exactly each of them, beside one on the program's HTTP/3.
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
	path, user, err := programOf(run)
	if err != nil {
		return errors.Join(failed, err)
	}
	return errors.Join(failed, wfp.End(path, user, v6))
}

// programOf is the file and the user of a program that still runs.
func programOf(run programRun) (path, user string, resultErr error) {
	if started, err := processStart(run.pid); err != nil || started != run.started {
		return "", "", errors.Join(errAttributionNotFound, err)
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, run.pid)
	if err != nil {
		return "", "", err
	}
	defer windows.CloseHandle(process)
	name := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(name))
	if err := windows.QueryFullProcessImageName(process, 0, &name[0], &size); err != nil {
		return "", "", err
	}
	user, err = processUserSID(run.pid, int64(run.started))
	return windows.UTF16ToString(name[:size]), user, err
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
