//go:build darwin

package machineservices

import (
	"context"
	"errors"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestParseNetstatListsEveryUserAndLeavesOutOtherUsersPaperboat(t *testing.T) {
	data := []byte(`Active Internet connections (including servers)
Proto Recv-Q Send-Q  Local Address    Foreign Address  (state)   rxbytes  txbytes  rhiwat  shiwat  process:pid  state options gencnt
tcp4       0      0  127.0.0.1.47811  *.*              LISTEN          0        0  131072  131072  Python:100   00080 00000002 01
tcp46      0      0  *.8080           *.*              LISTEN          0        0  131072  131072  Google Chrome:101 00180 00000006 02
tcp4       0      0  *.22             *.*              LISTEN          0        0  131072  131072  launchd:1    00180 00000006 03
tcp4       0      0  127.0.0.1.17391  *.*              LISTEN          0        0  131072  131072  pb:102       00180 00000006 04
tcp4       0      0  127.0.0.1.17392  *.*              LISTEN          0        0  131072  131072  io.paperboat.mac:105 00180 00000006 08
tcp4       0      0  127.0.0.1.38080  *.*              LISTEN          0        0  131072  131072  pb:103       00180 00000006 05
tcp4       0      0  127.100.0.1.80   *.*              LISTEN          0        0  131072  131072  pb:102       00180 00000006 06
tcp6       0      0  ::1.5000         *.*              LISTEN     131072   131072     104       0 00180 00000006
tcp4       0      0  192.0.2.5.51000  192.0.2.9.443    ESTABLISHED     0        0  131072  131072  curl:100     00080 00000002 07
`)
	processes := parseProcesses([]byte(`  100   502 /usr/local/bin/python3
  101   501 /Applications/Google Chrome.app/Contents/MacOS/Google Chrome
    1     0 /sbin/launchd
  102     0 /usr/local/libexec/paperboat-machineguard/pb
  105     0 /Library/PrivilegedHelperTools/io.paperboat.machineguard
  103   501 /usr/local/libexec/paperboat/pb
  104     0 /usr/sbin/thing
`))
	got := parseNetstat(data, processes, 501)
	want := []Service{
		{Port: 47811, Loopback: "127.0.0.1", OtherUser: true},
		{Port: 8080, Loopback: "127.0.0.1"}, {Port: 8080, Loopback: "::1"},
		{Port: 22, Loopback: "127.0.0.1", OtherUser: true},
		{Port: 38080, Loopback: "127.0.0.1"},
		{Port: 5000, Loopback: "::1", OtherUser: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("services=%#v", got)
	}
}

// The fallback for a hidden socket table finds this process's own listener.
func TestOwnListenersAnswerWhenNetstatIsHidden(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	got, err := ownListeners(context.Background(), uint64(os.Geteuid()))
	want := Service{Port: uint16(listener.Addr().(*net.TCPAddr).Port), Loopback: "127.0.0.1"}
	if err != nil || !slices.Contains(got, want) {
		t.Fatalf("services=%#v err=%v", got, err)
	}
}

func TestPSArgumentsNeverTruncateThePath(t *testing.T) {
	if !strings.Contains(psArguments[0], "ww") {
		t.Fatalf("ps %v cuts long executable paths", psArguments)
	}
}

func TestListenLinesKeepsOnlyListenersAndBoundsInput(t *testing.T) {
	got, err := keepLines(strings.NewReader("a ESTABLISHED b\nc LISTEN d\n"), " LISTEN ")
	if err != nil || string(got) != "c LISTEN d\n" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := keepLines(strings.NewReader(strings.Repeat("x ESTABLISHED y\n", maximumNetstatBytes/16+1)), " LISTEN "); !errors.Is(err, ErrSnapshotTooLarge) {
		t.Fatalf("err=%v", err)
	}
}
