//go:build windows

package machineservices

import (
	"encoding/binary"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestParseTCPTableFiltersProcessOwner(t *testing.T) {
	rowSize := int(unsafe.Sizeof(tcpRow4{}))
	data := make([]byte, 4+3*rowSize)
	binary.LittleEndian.PutUint32(data, 3)
	rows := (*[3]tcpRow4)(unsafe.Pointer(&data[4]))
	rows[0] = tcpRow4{State: tcpStateListen, LocalAddress: 0, LocalPort: 0x00003815, PID: 10}
	rows[1] = tcpRow4{State: tcpStateListen, LocalAddress: 0x0100007f, LocalPort: 0x00003915, PID: 11}
	rows[2] = tcpRow4{State: tcpStateListen, LocalAddress: 0x0200007f, LocalPort: 0x00003a15, PID: 10}
	got, err := parseTCPTable(data, windows.AF_INET, func(pid uint32) bool { return pid == 10 }, func(uint16) {})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != (Service{Port: 5432, Loopback: "127.0.0.1"}) {
		t.Fatalf("services=%#v", got)
	}
}

func TestParseTCPTableListsWebPortsOfAnyProcess(t *testing.T) {
	rowSize := int(unsafe.Sizeof(tcpRow4{}))
	data := make([]byte, 4+3*rowSize)
	binary.LittleEndian.PutUint32(data, 3)
	rows := (*[3]tcpRow4)(unsafe.Pointer(&data[4]))
	rows[0] = tcpRow4{State: tcpStateListen, LocalAddress: 0, LocalPort: 0x00005000, PID: 4}
	rows[1] = tcpRow4{State: tcpStateListen, LocalAddress: 0, LocalPort: 0x0000bb01, PID: 4}
	rows[2] = tcpRow4{State: tcpStateListen, LocalAddress: 0, LocalPort: 0x00001600, PID: 4}
	got, err := parseTCPTable(data, windows.AF_INET, func(uint32) bool { return false }, func(uint16) {})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != (Service{Port: 80, Loopback: "127.0.0.1"}) || got[1] != (Service{Port: 443, Loopback: "127.0.0.1"}) {
		t.Fatalf("the system's 80 and 443 are listed, its 22 is not: %#v", got)
	}
}

func TestOwnerCheckAcceptsSameUserProcessWhoseTokenIsClosed(t *testing.T) {
	expected, err := windows.StringToSid("S-1-5-21-1-2-3-1001")
	if err != nil {
		t.Fatal(err)
	}
	denied := func(uint32, *windows.SID) (bool, error) { return false, windows.ERROR_ACCESS_DENIED }
	loads := 0
	table := func(sid *windows.SID) (map[uint32]bool, error) {
		loads++
		if !sid.Equals(expected) {
			t.Fatalf("table asked for %v", sid)
		}
		return map[uint32]bool{8412: true}, nil // the elevated origin of the same user; 9000 is another user's
	}
	owned := ownerCheck(expected, denied, table)
	if !owned(8412) {
		t.Fatal("an elevated process of the daemon's own user was refused")
	}
	if owned(9000) {
		t.Fatal("another user's process was accepted")
	}
	if loads != 1 {
		t.Fatalf("process list read %d times in one scan", loads)
	}
}

func TestOwnerCheckTrustsTheTokenAndRefusesWhenTheListFails(t *testing.T) {
	expected, _ := windows.StringToSid("S-1-5-21-1-2-3-1001")
	byToken := func(pid uint32, _ *windows.SID) (bool, error) {
		if pid == 1 {
			return false, nil // a readable token of another user: never overridden by the list
		}
		return false, windows.ERROR_ACCESS_DENIED
	}
	owned := ownerCheck(expected, byToken, func(*windows.SID) (map[uint32]bool, error) {
		return map[uint32]bool{1: true}, windows.ERROR_ACCESS_DENIED
	})
	if owned(1) || owned(2) {
		t.Fatal("a process was accepted without a matching owner")
	}
}

func TestProcessSIDTableListsThisProcess(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	owned, err := processSIDTable(user.User.Sid)
	if err != nil {
		t.Fatal(err)
	}
	if !owned[windows.GetCurrentProcessId()] {
		t.Fatal("this test process is missing from its own user's process list")
	}
}
