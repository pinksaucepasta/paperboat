package lanscan

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	iphlpapi       = windows.NewLazySystemDLL("iphlpapi.dll")
	getIPNetTable2 = iphlpapi.NewProc("GetIpNetTable2")
	freeMibTable   = iphlpapi.NewProc("FreeMibTable")
)

// readNeighbors reads the IPv4 and IPv6 neighbour table (GetIpNetTable2, AF_UNSPEC).
func readNeighbors() ([]neighbor, error) {
	var table unsafe.Pointer
	if status, _, _ := getIPNetTable2.Call(uintptr(windows.AF_UNSPEC), uintptr(unsafe.Pointer(&table))); status != 0 {
		return nil, fmt.Errorf("read the neighbour table: %w", windows.Errno(status))
	}
	defer freeMibTable.Call(uintptr(table))
	count := *(*uint32)(table)
	size := ipnetRowsOffset + int(min(count, MaxItems*4))*ipnetRowSize
	return parseIPNetTable2(unsafe.Slice((*byte)(table), size)), nil
}
