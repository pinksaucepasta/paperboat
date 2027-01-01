package privatetunnelproxy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

func startPeerTestProxy(t *testing.T, owner func(net.Conn) (uint32, error), ownerUID uint32) *AccessProxy {
	t.Helper()
	proxy, err := StartAccessProxy(t.Context(), AccessProxyConfig{gate: &peerGate{owner: owner, uid: ownerUID}, Source: &accessTestSource{routes: []AccessRoute{{MatchType: AccessMatchExact, Hostname: "one.private.example.test"}}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	return proxy
}

func fetchPAC(t *testing.T, proxy *AccessProxy) int {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	response, err := client.Get(proxy.PACURL)
	if err != nil {
		return 0 // the connection was closed unanswered
	}
	_ = response.Body.Close()
	return response.StatusCode
}

func TestProxyRefusesAConnectionFromAnotherUserAndCountsIt(t *testing.T) {
	proxy := startPeerTestProxy(t, func(net.Conn) (uint32, error) { return 502, nil }, 501)
	if code := fetchPAC(t, proxy); code != 0 {
		t.Fatalf("another user's connection: status %d, want no answer", code)
	}
	if got := proxy.Refusals()[refusalOtherUser]; got != 1 {
		t.Fatalf("other_user refusals = %d, want 1 (%v)", got, proxy.Refusals())
	}
}

func TestProxyRefusesAConnectionItCannotAttribute(t *testing.T) {
	proxy := startPeerTestProxy(t, func(net.Conn) (uint32, error) { return 0, errors.New("no owner") }, 501)
	if code := fetchPAC(t, proxy); code != 0 {
		t.Fatalf("unattributed connection: status %d, want no answer (fail closed)", code)
	}
	if got := proxy.Refusals()[refusalLookupFailed]; got != 1 {
		t.Fatalf("lookup_failed refusals = %v", proxy.Refusals())
	}
}

func TestProxyServesTheOwningUser(t *testing.T) {
	proxy := startPeerTestProxy(t, func(net.Conn) (uint32, error) { return 501, nil }, 501)
	if code := fetchPAC(t, proxy); code != http.StatusOK {
		t.Fatalf("owner's connection: status %d, want 200", code)
	}
	if len(proxy.Refusals()) != 0 {
		t.Fatalf("owner counted as refused: %v", proxy.Refusals())
	}
}

// The kernel lookup itself: this process's own loopback connection is attributed to this process's uid.
func TestProxyAttributesItsOwnProcessWithTheKernelLookup(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no peer attribution on this platform")
	}
	proxy, err := StartAccessProxy(t.Context(), AccessProxyConfig{Source: &accessTestSource{}})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	if proxy.gate.owner == nil || proxy.gate.uid != uint32(os.Geteuid()) {
		t.Fatalf("proxy does not enforce the owning user by default (owner %v, uid %d)", proxy.gate.owner != nil, proxy.gate.uid)
	}
	if code := fetchPAC(t, proxy); code != http.StatusOK {
		t.Fatalf("own connection through the real lookup: status %d refusals %v", code, proxy.Refusals())
	}
}

func startTCPPeerProxy(t *testing.T, owner func(net.Conn) (uint32, error), uid uint32, dials *atomic.Int32) *Proxy {
	t.Helper()
	proxy, err := Start(t.Context(), Config{gate: &peerGate{owner: owner, uid: uid}, Dial: func(context.Context) (io.ReadWriteCloser, error) {
		dials.Add(1)
		left, right := net.Pipe()
		go func() { defer right.Close(); _, _ = io.Copy(right, right) }()
		return left, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	return proxy
}

func echoes(t *testing.T, proxy *Proxy) bool {
	t.Helper()
	conn, err := net.Dial("tcp4", strings.TrimPrefix(proxy.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write([]byte("x")); err != nil {
		return false
	}
	buf := make([]byte, 1)
	_, err = io.ReadFull(conn, buf)
	return err == nil
}

// The private-TCP listener refuses another user before opening any stream for it (a dial is a grant and a carrier stream).
func TestPrivateTCPProxyRefusesAnotherUserBeforeDialing(t *testing.T) {
	var dials atomic.Int32
	proxy := startTCPPeerProxy(t, func(net.Conn) (uint32, error) { return 502, nil }, 501, &dials)
	preflight := dials.Load()
	if echoes(t, proxy) {
		t.Fatal("another user's connection was carried")
	}
	if dials.Load() != preflight {
		t.Fatalf("a stream was opened for another user (%d dials after preflight)", dials.Load()-preflight)
	}
	if got := proxy.Refusals()[refusalOtherUser]; got != 1 {
		t.Fatalf("other_user refusals = %v", proxy.Refusals())
	}
}

func TestPrivateTCPProxyCarriesTheOwningUser(t *testing.T) {
	var dials atomic.Int32
	proxy := startTCPPeerProxy(t, func(net.Conn) (uint32, error) { return 501, nil }, 501, &dials)
	if !echoes(t, proxy) {
		t.Fatal("the owner's connection was refused")
	}
}

// Another user's connection whose owner is slow to find does not hold up the owner's next one.
func TestPrivateTCPProxyServesTheOwnerDuringASlowLookup(t *testing.T) {
	var dials, lookups atomic.Int32
	release := make(chan struct{})
	proxy := startTCPPeerProxy(t, func(net.Conn) (uint32, error) {
		if lookups.Add(1) == 1 {
			<-release
			return 502, nil
		}
		return 501, nil
	}, 501, &dials)
	stuck, err := net.Dial("tcp4", strings.TrimPrefix(proxy.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer stuck.Close()
	// The released lookup refuses and reports to the process-wide fault observer. Its close comes after the report:
	// wait for it, or the report lands in a later test.
	defer func() {
		close(release)
		_ = stuck.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := stuck.Read(make([]byte, 1)); errors.Is(err, os.ErrDeadlineExceeded) {
			t.Error("another user's connection was not closed after its lookup")
		}
	}()
	for lookups.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	if !echoes(t, proxy) {
		t.Fatal("the owner's connection waited for another user's lookup")
	}
}

// An IPv6 loopback listener serves its owner and refuses another uid (fake lookup), and the real kernel lookup
// attributes this process's own ::1 connection.
func TestPrivateTCPProxyOnIPv6LoopbackServesItsOwnerAndRefusesAnotherUser(t *testing.T) {
	probe, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skip("IPv6 loopback unavailable")
	}
	_ = probe.Close()
	start := func(gate *peerGate) *Proxy {
		proxy, err := Start(t.Context(), Config{ListenAddress: "[::1]:0", gate: gate, Dial: func(context.Context) (io.ReadWriteCloser, error) {
			left, right := net.Pipe()
			go func() { defer right.Close(); _, _ = io.Copy(right, right) }()
			return left, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = proxy.Close() })
		return proxy
	}
	echo6 := func(proxy *Proxy) bool {
		conn, err := net.Dial("tcp6", strings.TrimPrefix(proxy.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := conn.Write([]byte("x")); err != nil {
			return false
		}
		_, err = io.ReadFull(conn, make([]byte, 1))
		return err == nil
	}
	other := start(&peerGate{owner: func(net.Conn) (uint32, error) { return 502, nil }, uid: 501})
	if echo6(other) || other.Refusals()[refusalOtherUser] != 1 {
		t.Fatalf("another uid on ::1 was not refused: %v", other.Refusals())
	}
	if !echo6(start(&peerGate{owner: func(net.Conn) (uint32, error) { return 501, nil }, uid: 501})) {
		t.Fatal("the owner on ::1 was refused")
	}
	root := func(net.Conn) (uint32, error) { return 0, nil }
	if echo6(start(&peerGate{owner: root, uid: 501})) || !echo6(start(&peerGate{owner: root, uid: 501, guard: true})) {
		t.Fatal("root connects only where the machine guard brings the user's programs")
	}
	if platformPeerOwner != nil {
		if real := start(nil); !echo6(real) {
			t.Fatalf("own ::1 connection through the real kernel lookup was refused: %v", real.Refusals())
		}
	}
}

// Another user's process on the loopback port is the gate working (counted, logged: ObserveFailure); a Windows gate
// that cannot read its own SID would call every peer "another user", which is ours to fix and is its own code.
func TestPeerGateReportsOwnIdentityLoss(t *testing.T) {
	// The observer is process-wide: another test's goroutine may still report (private_access_copy_failed seen), so
	// only the peer gate's own codes are recorded, under a lock.
	var mu sync.Mutex
	var codes []string
	defer errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) {
		if !strings.HasPrefix(f.Code, "private_access_peer_") {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		codes = append(codes, f.Code)
	})()
	peer, _ := net.Pipe()
	defer peer.Close()
	other := &peerGate{ownerSID: func(net.Conn) (string, error) { return "S-1-5-21-2", nil }, sid: "S-1-5-21-1"}
	if other.allow(peer) || other.refusals()[refusalOtherUser] != 1 {
		t.Fatalf("another user was not refused and counted: %v", other.refusals())
	}
	blind := &peerGate{ownerSID: func(net.Conn) (string, error) { return "S-1-5-21-2", nil }}
	if blind.allow(peer) || blind.refusals()[refusalLookupFailed] != 1 || blind.refusals()[refusalOtherUser] != 0 {
		t.Fatalf("a gate without its own identity was not refused as a lookup failure: %v", blind.refusals())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(codes) != 2 || codes[0] != "private_access_peer_other_user" || codes[1] != "private_access_peer_lookup_failed" {
		t.Fatalf("fault codes = %v", codes)
	}
}

// A local user who is refused again and again is refused and counted every time, but each reason is reported once a minute.
func TestPeerGateReportsARepeatedRefusalOnce(t *testing.T) {
	var reports atomic.Int32
	defer errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) {
		if f.Code == "private_access_peer_other_user" {
			reports.Add(1)
		}
	})()
	peer, _ := net.Pipe()
	defer peer.Close()
	gate := &peerGate{uid: 501, owner: func(net.Conn) (uint32, error) { return 502, nil }}
	refuse := func(times int) {
		t.Helper()
		for range times {
			if gate.allow(peer) {
				t.Fatal("another user was let in")
			}
		}
	}
	refuse(1000)
	if got := gate.refusals()[refusalOtherUser]; got != 1000 || reports.Load() != 1 {
		t.Fatalf("%d refusals counted, %d reported; want 1000 and 1", got, reports.Load())
	}
	gate.reported[refusalOtherUser] = time.Now().Add(-refusalReportEvery)
	refuse(2)
	if reports.Load() != 2 {
		t.Fatalf("%d reports after a minute, want 2", reports.Load())
	}
}

// Another user's silent connections take no slot of the owner's proxy.
func TestProxyLimitCountsOnlyTheOwner(t *testing.T) {
	var other atomic.Bool
	other.Store(true)
	gate := &peerGate{uid: 501, owner: func(net.Conn) (uint32, error) {
		if other.Load() {
			return 502, nil
		}
		return 501, nil
	}}
	proxy, err := StartAccessProxy(t.Context(), AccessProxyConfig{gate: gate, MaximumConnections: 1, HeaderTimeout: time.Minute, Source: &accessTestSource{}})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	for range 3 {
		conn, err := net.Dial("tcp", proxy.ProxyAddress)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
	}
	for deadline := time.Now().Add(5 * time.Second); proxy.Refusals()[refusalOtherUser] < 3; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("refusals = %v", proxy.Refusals())
		}
	}
	other.Store(false)
	if code := fetchPAC(t, proxy); code != http.StatusOK {
		t.Fatalf("the owner behind another user's connections: status %d", code)
	}
}

// Connections whose owner takes long to find do not hold up the owner's.
func TestProxyLooksOwnersUpSideBySide(t *testing.T) {
	stuck, first := make(chan struct{}), atomic.Bool{}
	gate := &peerGate{uid: 501, owner: func(net.Conn) (uint32, error) {
		if first.CompareAndSwap(false, true) {
			<-stuck
			return 0, errors.New("no owner")
		}
		return 501, nil
	}}
	proxy, err := StartAccessProxy(t.Context(), AccessProxyConfig{gate: gate, Source: &accessTestSource{}})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	defer close(stuck)
	conn, err := net.Dial("tcp", proxy.ProxyAddress)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for deadline := time.Now().Add(5 * time.Second); !first.Load(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the first connection was never looked up")
		}
	}
	if code := fetchPAC(t, proxy); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
}
