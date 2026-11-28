//go:build windows

package machineservices

import (
	"context"
	"math/bits"
	"net/netip"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"golang.org/x/sys/windows"
)

const (
	tcpTableOwnerPIDAll = 5
	tcpStateListen      = 2
)

var getExtendedTCPTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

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

func snapshot(ctx context.Context) ([]Service, error) {
	currentUser, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	if err != nil {
		return nil, &windowsTokenDiscoveryFailure{cause: err}
	}
	if currentUser == nil || currentUser.User.Sid == nil {
		return nil, ErrDiscoveryUnavailable
	}
	var services []Service
	// A process listens on several sockets (43 listeners from 16 processes on an idle runner): ask each pid once.
	owned := memoizeByPID(ownerCheck(currentUser.User.Sid, processTokenOwnedBy, processSIDTable))
	for _, family := range []uint32{windows.AF_INET, windows.AF_INET6} {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		data, err := readTCPTable(family)
		if err != nil {
			return nil, err
		}
		parsed, err := parseTCPTable(data, family, owned, func(port uint16) {
			if wire.AutomaticPort(int(port)) { // it would be published were its process the daemon user's
				errorreport.CaptureGateway(ctx, errorreport.ServiceDiscovery, "permission_denied", nil)
			}
		})
		if err != nil {
			return nil, err
		}
		services = append(services, parsed...)
	}
	return services, ctx.Err()
}

func readTCPTable(family uint32) ([]byte, error) {
	var size uint32
	var data []byte
	for attempt := 0; attempt < 3; attempt++ {
		var address uintptr
		if len(data) != 0 {
			address = uintptr(unsafe.Pointer(&data[0]))
		}
		result, _, _ := getExtendedTCPTable.Call(address, uintptr(unsafe.Pointer(&size)), 1, uintptr(family), tcpTableOwnerPIDAll, 0)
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

func parseTCPTable(data []byte, family uint32, owned func(uint32) bool, dropped func(uint16)) ([]Service, error) {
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
			if value.State != tcpStateListen {
				continue
			}
			address := bits.ReverseBytes32(value.LocalAddress)
			if !(isWebPort(windowsPort(value.LocalPort)) || owned(value.PID)) {
				if address == 0 || address == 0x7f000001 {
					dropped(windowsPort(value.LocalPort))
				}
				continue
			}
			if address == 0 || address == 0x7f000001 {
				services = append(services, Service{Port: windowsPort(value.LocalPort), Loopback: "127.0.0.1"})
			}
			continue
		}
		value := (*tcpRow6)(row)
		if value.State != tcpStateListen {
			continue
		}
		address := netip.AddrFrom16(value.LocalAddress).Unmap()
		if !(isWebPort(windowsPort(value.LocalPort)) || owned(value.PID)) {
			if address.IsUnspecified() || address == netip.IPv6Loopback() {
				dropped(windowsPort(value.LocalPort))
			}
			continue
		}
		if address.IsUnspecified() || address == netip.IPv6Loopback() {
			services = append(services, Service{Port: windowsPort(value.LocalPort), Loopback: "::1"})
		}
	}
	return services, nil
}

// ownerCheck reports whether a process runs as expected. It reads the process token; a token this daemon may not open
// (an elevated process of the same user, seen from the medium-integrity daemon: P4, a high-integrity origin in session 0)
// is answered from the system's process list, read at most once per scan. Only an exact SID match is accepted: another
// user's process, or one the list does not know, is refused.
func ownerCheck(expected *windows.SID, byToken func(uint32, *windows.SID) (bool, error), table func(*windows.SID) (map[uint32]bool, error)) func(uint32) bool {
	var fallback map[uint32]bool
	loaded := false
	return func(pid uint32) bool {
		owned, err := byToken(pid, expected)
		if err == nil {
			return owned
		}
		if !loaded {
			loaded = true
			fallback, _ = table(expected) // a list that cannot be read refuses every unknown process, as before
		}
		return fallback[pid]
	}
}

// processTokenOwnedBy reads the process's user from its token; an error means the token could not be read.
func processTokenOwnedBy(pid uint32, expected *windows.SID) (bool, error) {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(process)
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return false, err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil {
		return false, ErrDiscoveryUnavailable
	}
	return user.User.Sid.Equals(expected), nil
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

// processSIDTable lists the processes of every session whose user is expected (WTSEnumerateProcessesEx level 1,
// which names each process's user without opening its token).
func processSIDTable(expected *windows.SID) (map[uint32]bool, error) {
	if err := wtsEnumerateProcessesExW.Find(); err != nil {
		return nil, err
	}
	level := uint32(1)
	var list uintptr
	var count uint32
	result, _, callErr := wtsEnumerateProcessesExW.Call(0, uintptr(unsafe.Pointer(&level)), wtsAnySession, uintptr(unsafe.Pointer(&list)), uintptr(unsafe.Pointer(&count)))
	if result == 0 {
		return nil, callErr
	}
	defer wtsFreeMemoryExW.Call(wtsTypeProcessInfoLevel1, list, uintptr(count))
	if list == 0 || count > maximumListedProcessCount {
		return nil, ErrDiscoveryUnavailable
	}
	rows := unsafe.Slice((*wtsProcessInfoEx)(unsafe.Pointer(list)), count)
	owned := make(map[uint32]bool)
	for _, row := range rows {
		if row.UserSID != nil && row.UserSID.IsValid() && row.UserSID.Equals(expected) {
			owned[row.ProcessID] = true
		}
	}
	return owned, nil
}

func windowsPort(value uint32) uint16 { return uint16(bits.ReverseBytes32(value) >> 16) }
