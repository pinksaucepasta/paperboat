//go:build linux

package machineservices

import (
	"context"
	"encoding/binary"
	"net"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

func diagMessage(family, state uint8, port uint16, address []byte, uid uint32) []byte {
	message := make([]byte, diagMessageBytes)
	message[0], message[1] = family, state
	binary.BigEndian.PutUint16(message[4:], port)
	copy(message[8:], address)
	binary.NativeEndian.PutUint32(message[64:], uid)
	return message
}

// diagService applies the rule parseProc applies to a /proc line: a listener of any user on the wildcard or the
// loopback address, with a port.
func TestDiagServiceKeepsEveryUsersWildcardAndLoopbackListeners(t *testing.T) {
	loopback6 := make([]byte, 16)
	loopback6[15] = 1
	routable := []byte{192, 0, 2, 7}
	for name, test := range map[string]struct {
		message []byte
		family  uint8
		want    Service
		ok      bool
	}{
		"ipv4 loopback":      {diagMessage(unix.AF_INET, diagListenState, 8080, []byte{127, 0, 0, 1}, 1000), unix.AF_INET, Service{Port: 8080, Loopback: "127.0.0.1"}, true},
		"ipv4 wildcard":      {diagMessage(unix.AF_INET, diagListenState, 3000, nil, 1000), unix.AF_INET, Service{Port: 3000, Loopback: "127.0.0.1"}, true},
		"ipv6 loopback":      {diagMessage(unix.AF_INET6, diagListenState, 8081, loopback6, 1000), unix.AF_INET6, Service{Port: 8081, Loopback: "::1"}, true},
		"ipv6 wildcard":      {diagMessage(unix.AF_INET6, diagListenState, 3001, nil, 1000), unix.AF_INET6, Service{Port: 3001, Loopback: "::1"}, true},
		"another user":       {diagMessage(unix.AF_INET, diagListenState, 8080, []byte{127, 0, 0, 1}, 1001), unix.AF_INET, Service{Port: 8080, Loopback: "127.0.0.1", OtherUser: true}, true},
		"root on 443":        {diagMessage(unix.AF_INET, diagListenState, 443, nil, 0), unix.AF_INET, Service{Port: 443, Loopback: "127.0.0.1", OtherUser: true}, true},
		"another user on 80": {diagMessage(unix.AF_INET6, diagListenState, 80, nil, 1001), unix.AF_INET6, Service{Port: 80, Loopback: "::1", OtherUser: true}, true},
		"root on 22":         {diagMessage(unix.AF_INET, diagListenState, 22, nil, 0), unix.AF_INET, Service{Port: 22, Loopback: "127.0.0.1", OtherUser: true}, true},
		"root on 8080":       {diagMessage(unix.AF_INET, diagListenState, 8080, nil, 0), unix.AF_INET, Service{Port: 8080, Loopback: "127.0.0.1", OtherUser: true}, true},
		"a routable address": {diagMessage(unix.AF_INET, diagListenState, 8080, routable, 1000), unix.AF_INET, Service{}, false},
		"not listening":      {diagMessage(unix.AF_INET, 1, 8080, []byte{127, 0, 0, 1}, 1000), unix.AF_INET, Service{}, false},
		"port zero":          {diagMessage(unix.AF_INET, diagListenState, 0, []byte{127, 0, 0, 1}, 1000), unix.AF_INET, Service{}, false},
		"wrong family":       {diagMessage(unix.AF_INET6, diagListenState, 8080, nil, 1000), unix.AF_INET, Service{}, false},
		"truncated":          {diagMessage(unix.AF_INET, diagListenState, 8080, nil, 1000)[:40], unix.AF_INET, Service{}, false},
	} {
		got, ok := diagService(test.message, test.family, unix.IPPROTO_TCP, 1000)
		if ok != test.ok || got != test.want {
			t.Errorf("%s: got %+v, %v; want %+v, %v", name, got, ok, test.want, test.ok)
		}
	}
}

// The kernel's listener dump and /proc/net/tcp must agree on a live machine: both find the listeners this test
// opens (IPv4 loopback, IPv4 wildcard, IPv6 loopback) and neither reports a connected socket.
func TestListenersByDiagAgreeWithProcOnALiveMachine(t *testing.T) {
	var opened []uint16
	for _, address := range []string{"127.0.0.1:0", "0.0.0.0:0", "[::1]:0"} {
		listener, err := net.Listen("tcp", address)
		if err != nil {
			t.Logf("skipping %s: %v", address, err)
			continue
		}
		defer listener.Close()
		port := uint16(listener.Addr().(*net.TCPAddr).Port)
		opened = append(opened, port)
		// A connected pair on the listener: its sockets are established, not listening.
		if client, err := net.Dial("tcp", listener.Addr().String()); err == nil {
			defer client.Close()
		}
	}
	if len(opened) == 0 {
		t.Skip("no listener could be opened")
	}
	ports := func(services []Service) []uint16 {
		var out []uint16
		for _, service := range services {
			out = append(out, service.Port)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	readDiag := func() []uint16 {
		services, err := listenersByDiag(context.Background(), uint64(unixGeteuid()))
		if err != nil {
			t.Skipf("sock_diag is not available here: %v", err)
		}
		return ports(services)
	}
	readProc := func() []uint16 {
		services, err := snapshotProc(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return ports(services)
	}
	// Other programs open and close listeners meanwhile, so each source is read between two reads of the other: what was
	// there before and after has to be in it.
	proc, diag, procAfter, diagAfter := readProc(), readDiag(), readProc(), readDiag()
	missing := func(source string, before, between, after []uint16) {
		for _, port := range before {
			if slices.Contains(after, port) && !slices.Contains(between, port) {
				t.Errorf("%s misses port %d: %v, the other source has %v", source, port, between, before)
			}
		}
	}
	missing("sock_diag", proc, diag, procAfter)
	missing("/proc", diag, procAfter, diagAfter)
	for _, port := range opened {
		if !slices.Contains(diag, port) || !slices.Contains(procAfter, port) {
			t.Errorf("port %d: diag %v, proc %v", port, diag, procAfter)
		}
	}
}

func unixGeteuid() int { return unix.Geteuid() }

// BenchmarkPortWatchWithManyConnections is the worker's two-second poll on a machine holding n established TCP
// connections: /proc renders every socket, the listener dump does not.
func BenchmarkPortWatchWithManyConnections(b *testing.B) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Skip(err)
	}
	defer listener.Close()
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			defer connection.Close()
		}
	}()
	for range 2000 {
		client, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			break
		}
		defer client.Close()
	}
	owner := uint64(unix.Geteuid())
	b.Run("proc", func(b *testing.B) {
		for range b.N {
			if _, err := snapshotProc(context.Background()); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("diag", func(b *testing.B) {
		for range b.N {
			if _, err := listenersByDiag(context.Background(), owner); err != nil {
				b.Skip(err)
			}
		}
	})
}

func netlinkMessage(kind, flags uint16, body []byte) []byte {
	message := make([]byte, nlHeaderBytes+len(body))
	binary.NativeEndian.PutUint32(message[0:], uint32(len(message)))
	binary.NativeEndian.PutUint16(message[4:], kind)
	binary.NativeEndian.PutUint16(message[6:], flags)
	copy(message[nlHeaderBytes:], body)
	return message
}

// A dump the kernel flagged as interrupted by a concurrent change may be partial: it is an error, so the port watch
// reads /proc instead of announcing a port gone. An unflagged dump returns its listeners.
func TestReadDiagDumpRefusesAnInterruptedDump(t *testing.T) {
	for name, test := range map[string]struct {
		flags uint16
		fails bool
	}{"complete": {0, false}, "interrupted": {nlmDumpInterrupted, true}} {
		fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
		if err != nil {
			t.Fatal(err)
		}
		listener := netlinkMessage(sockDiagByFamily, 0, diagMessage(unix.AF_INET, diagListenState, 8080, []byte{127, 0, 0, 1}, 1000))
		done := netlinkMessage(unix.NLMSG_DONE, test.flags, make([]byte, 4))
		if err := unix.Send(fds[1], append(listener, done...), 0); err != nil {
			t.Fatal(err)
		}
		services, err := readDiagDump(context.Background(), fds[0], make([]byte, 64<<10), unix.AF_INET, unix.IPPROTO_TCP, 1000)
		unix.Close(fds[0])
		unix.Close(fds[1])
		if (err != nil) != test.fails || !test.fails && (len(services) != 1 || services[0].Port != 8080) {
			t.Errorf("%s dump: services %+v, err %v", name, services, err)
		}
	}
}
