//go:build windows

package machineservices

import (
	"encoding/binary"
	"os"
	"slices"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func tcp4Table(rows ...tcpRow4) []byte {
	size := int(unsafe.Sizeof(tcpRow4{}))
	data := make([]byte, 4+len(rows)*size)
	binary.LittleEndian.PutUint32(data, uint32(len(rows)))
	copy(unsafe.Slice((*tcpRow4)(unsafe.Pointer(&data[4])), len(rows)), rows)
	return data
}

func TestParseTCPTableListsEveryUserOnExactLoopback(t *testing.T) {
	data := tcp4Table(
		tcpRow4{State: tcpStateListen, LocalPort: 0x00003815, PID: 10},
		tcpRow4{State: tcpStateListen, LocalAddress: 0x0100007f, LocalPort: 0x00003915, PID: 11},
		tcpRow4{State: tcpStateListen, LocalAddress: 0x0200007f, LocalPort: 0x00003a15, PID: 10},
	)
	got, err := parseTCPTable(data, windows.AF_INET, map[uint32]processInfo{10: {name: "postgres.exe", own: true}, 11: {name: "app.exe"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []Service{{Port: 5432, Loopback: "127.0.0.1"}, {Port: 5433, Loopback: "127.0.0.1", OtherUser: true}}
	if !slices.Equal(got, want) {
		t.Fatalf("services=%#v", got)
	}
}

func TestParseTCPTableLeavesOutOtherUsersPaperboat(t *testing.T) {
	data := tcp4Table(
		tcpRow4{State: tcpStateListen, LocalPort: 0x00005000, PID: 1}, // 80, another user's pb.exe
		tcpRow4{State: tcpStateListen, LocalPort: 0x0000419c, PID: 2}, // 40001, a managed sshd of the system
		tcpRow4{State: tcpStateListen, LocalPort: 0x00001600, PID: 2}, // 22, the system's sshd
		tcpRow4{State: tcpStateListen, LocalPort: 0x0000c094, PID: 3}, // 38080, the daemon user's pb.exe
	)
	got, err := parseTCPTable(data, windows.AF_INET, map[uint32]processInfo{1: {name: "PB.exe"}, 2: {name: "sshd.exe"}, 3: {name: "pb.exe", own: true}})
	if err != nil {
		t.Fatal(err)
	}
	want := []Service{{Port: 22, Loopback: "127.0.0.1", OtherUser: true}, {Port: 38080, Loopback: "127.0.0.1"}}
	if !slices.Equal(got, want) {
		t.Fatalf("services=%#v", got)
	}
}

func TestListProcessesKnowsThisProcess(t *testing.T) {
	user, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	processes, err := listProcesses(user.User.Sid)
	if err != nil {
		t.Fatal(err)
	}
	if info := processes[uint32(os.Getpid())]; !info.own || info.name == "" {
		t.Fatalf("this process: %#v", info)
	}
}
