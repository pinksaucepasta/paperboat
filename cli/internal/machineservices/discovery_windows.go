//go:build windows

package machineservices

import (
	"context"
	"math/bits"
	"net/netip"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	tcpTableOwnerPIDAll = 5
	tcpStateListen      = 2
	udpTableOwnerPID    = 1
)

var getExtendedTCPTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")
var getExtendedUDPTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedUdpTable")

// ephemeralFrom is where Windows' dynamic port range starts.
func ephemeralFrom() int { return 49152 }

type windowsTokenDiscoveryFailure struct{ cause error }

func (failure *windowsTokenDiscoveryFailure) Error() string { return ErrDiscoveryUnavailable.Error() }

func (failure *windowsTokenDiscoveryFailure) Unwrap() []error {
	return []error{ErrDiscoveryUnavailable, failure.cause}
}

type tcpRow4 struct {
	State, LocalAddress, LocalPort, RemoteAddress, RemotePort, PID uint32
}

type tcpRow6 struct {
	LocalAddress  [16]byte
	LocalScope    uint32
	LocalPort     uint32
	RemoteAddress [16]byte
	RemoteScope   uint32
	RemotePort    uint32
	State         uint32
	PID           uint32
}

type udpRow4 struct{ LocalAddress, LocalPort, PID uint32 }

type udpRow6 struct {
	LocalAddress [16]byte
	LocalScope   uint32
	LocalPort    uint32
	PID          uint32
}

func snapshot(ctx context.Context) ([]Service, error) {
	currentUser, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	if err != nil {
		return nil, &windowsTokenDiscoveryFailure{cause: err}
	}
	if currentUser == nil || currentUser.User.Sid == nil {
		return nil, ErrDiscoveryUnavailable
	}
	families := []uint32{windows.AF_INET, windows.AF_INET6}
	tables, udpTables := make([][]byte, len(families)), make([][]byte, len(families))
	for index, family := range families {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if tables[index], err = readTable(getExtendedTCPTable, family, tcpTableOwnerPIDAll); err != nil {
			return nil, err
		}
		if udpTables[index], err = readTable(getExtendedUDPTable, family, udpTableOwnerPID); err != nil {
			return nil, err
		}
	}
	// Listed after the tables, so a listener that has just started already has its process.
	processes, err := listProcesses(currentUser.User.Sid)
	if err != nil {
		// Without the process list another user's Paperboat listeners cannot be told apart: list nothing.
		return nil, &windowsTokenDiscoveryFailure{cause: err}
	}
	var services []Service
	for index, family := range families {
		parsed, err := parseTCPTable(tables[index], family, processes)
		if err != nil {
			return nil, err
		}
		services = append(services, parsed...)
		if parsed, err = parseUDPTable(udpTables[index], family, processes); err != nil {
			return nil, err
		}
		services = append(services, parsed...)
	}
	return services, ctx.Err()
}

func readTable(table *windows.LazyProc, family, class uint32) ([]byte, error) {
	var size uint32
	var data []byte
	for attempt := 0; attempt < 3; attempt++ {
		var address uintptr
		if len(data) != 0 {
			address = uintptr(unsafe.Pointer(&data[0]))
		}
		result, _, _ := table.Call(address, uintptr(unsafe.Pointer(&size)), 1, uintptr(family), uintptr(class), 0)
		if result == 0 {
			if size > uint32(len(data)) {
				return nil, ErrDiscoveryUnavailable
			}
			return data[:size], nil
		}
		if windows.Errno(result) != windows.ERROR_INSUFFICIENT_BUFFER || size < 4 || size > maximumSnapshotBytes {
			if size > maximumSnapshotBytes {
				return nil, ErrSnapshotTooLarge
			}
			return nil, windows.Errno(result)
		}
		data = make([]byte, size)
	}
	return nil, ErrDiscoveryUnavailable
}

func parseTCPTable(data []byte, family uint32, processes map[uint32]processInfo) ([]Service, error) {
	if len(data) < 4 {
		return nil, ErrDiscoveryUnavailable
	}
	count := *(*uint32)(unsafe.Pointer(&data[0]))
	rowSize := int(unsafe.Sizeof(tcpRow4{}))
	if family == windows.AF_INET6 {
		rowSize = int(unsafe.Sizeof(tcpRow6{}))
	}
	if uint64(count) > uint64((len(data)-4)/rowSize) {
		return nil, ErrDiscoveryUnavailable
	}
	services := make([]Service, 0)
	for index := uint32(0); index < count; index++ {
		row := unsafe.Pointer(&data[4+int(index)*rowSize])
		if family == windows.AF_INET {
			value := (*tcpRow4)(row)
			if value.State != tcpStateListen || paperboatListener(processes[value.PID], windowsPort(value.LocalPort)) {
				continue
			}
			address := bits.ReverseBytes32(value.LocalAddress)
			if address == 0 || address == 0x7f000001 {
				services = append(services, Service{Port: windowsPort(value.LocalPort), Loopback: "127.0.0.1", OtherUser: !processes[value.PID].own})
			}
			continue
		}
		value := (*tcpRow6)(row)
		if value.State != tcpStateListen || paperboatListener(processes[value.PID], windowsPort(value.LocalPort)) {
			continue
		}
		address := netip.AddrFrom16(value.LocalAddress).Unmap()
		if address.IsUnspecified() || address == netip.IPv6Loopback() {
			services = append(services, Service{Port: windowsPort(value.LocalPort), Loopback: "::1", OtherUser: !processes[value.PID].own})
		}
	}
	return services, nil
}

// parseUDPTable is parseTCPTable for UDP, whose sockets have no state. Paperboat's own never count.
func parseUDPTable(data []byte, family uint32, processes map[uint32]processInfo) ([]Service, error) {
	if len(data) < 4 {
		return nil, ErrDiscoveryUnavailable
	}
	count := *(*uint32)(unsafe.Pointer(&data[0]))
	rowSize, loopback := int(unsafe.Sizeof(udpRow4{})), "127.0.0.1"
	if family == windows.AF_INET6 {
		rowSize, loopback = int(unsafe.Sizeof(udpRow6{})), "::1"
	}
	if uint64(count) > uint64((len(data)-4)/rowSize) {
		return nil, ErrDiscoveryUnavailable
	}
	services := make([]Service, 0)
	for index := uint32(0); index < count; index++ {
		row := unsafe.Pointer(&data[4+int(index)*rowSize])
		var address netip.Addr
		var port uint16
		var pid uint32
		if family == windows.AF_INET {
			value := (*udpRow4)(row)
			address, port, pid = netip.AddrFrom4(*(*[4]byte)(unsafe.Pointer(&value.LocalAddress))), windowsPort(value.LocalPort), value.PID
		} else {
			value := (*udpRow6)(row)
			address, port, pid = netip.AddrFrom16(value.LocalAddress), windowsPort(value.LocalPort), value.PID
		}
		if !udpService(port) || strings.EqualFold(processes[pid].name, "pb.exe") || !address.IsUnspecified() && address.String() != loopback {
			continue
		}
		services = append(services, Service{Port: port, Loopback: loopback, OtherUser: !processes[pid].own, UDP: true})
	}
	return services, nil
}

type processInfo struct {
	name string
	own  bool
}

// paperboatListener says whether a listener belongs to another account's Paperboat: its pb.exe, or a managed
// OpenSSH server on the ports allocateGenerationPort takes. The daemon user's own listeners are never left out.
func paperboatListener(process processInfo, port uint16) bool {
	if process.own {
		return false
	}
	return strings.EqualFold(process.name, "pb.exe") || strings.EqualFold(process.name, "sshd.exe") && port >= 40000 && port < 60000
}

var (
	wtsapi32                 = windows.NewLazySystemDLL("wtsapi32.dll")
	wtsEnumerateProcessesExW = wtsapi32.NewProc("WTSEnumerateProcessesExW")
	wtsFreeMemoryExW         = wtsapi32.NewProc("WTSFreeMemoryExW")
)

const (
	wtsAnySession             = 0xFFFFFFFE
	wtsTypeProcessInfoLevel1  = 1
	maximumListedProcessCount = 1 << 16
)

// wtsProcessInfoEx is WTS_PROCESS_INFO_EXW.
type wtsProcessInfoEx struct {
	SessionID, ProcessID               uint32
	ProcessName                        *uint16
	UserSID                            *windows.SID
	NumberOfThreads, HandleCount       uint32
	PagefileUsage, PeakPagefileUsage   uint32
	WorkingSetSize, PeakWorkingSetSize uint32
	UserTime, KernelTime               int64
}

// listProcesses names every process of every session and says which run as expected
// (WTSEnumerateProcessesEx level 1, which needs no process token).
func listProcesses(expected *windows.SID) (map[uint32]processInfo, error) {
	if err := wtsEnumerateProcessesExW.Find(); err != nil {
		return nil, err
	}
	level := uint32(1)
	var list *wtsProcessInfoEx // allocated by WTS, freed below
	var count uint32
	result, _, callErr := wtsEnumerateProcessesExW.Call(0, uintptr(unsafe.Pointer(&level)), wtsAnySession, uintptr(unsafe.Pointer(&list)), uintptr(unsafe.Pointer(&count)))
	if result == 0 {
		return nil, callErr
	}
	defer wtsFreeMemoryExW.Call(wtsTypeProcessInfoLevel1, uintptr(unsafe.Pointer(list)), uintptr(count))
	if list == nil || count > maximumListedProcessCount {
		return nil, ErrDiscoveryUnavailable
	}
	rows := unsafe.Slice(list, count)
	processes := make(map[uint32]processInfo, len(rows))
	for _, row := range rows {
		info := processInfo{own: row.UserSID != nil && row.UserSID.IsValid() && row.UserSID.Equals(expected)}
		if row.ProcessName != nil {
			info.name = windows.UTF16PtrToString(row.ProcessName)
		}
		processes[row.ProcessID] = info
	}
	return processes, nil
}

func windowsPort(value uint32) uint16 { return uint16(bits.ReverseBytes32(value) >> 16) }
