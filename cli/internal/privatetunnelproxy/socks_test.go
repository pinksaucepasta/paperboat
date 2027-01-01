package privatetunnelproxy

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
)

func socksDomain(host string, port uint16) []byte {
	request := append([]byte{5, 1, 0, 3, byte(len(host))}, host...)
	return binary.BigEndian.AppendUint16(request, port)
}

// socksDial greets the proxy and sends request; it returns the reply code (-1 when the proxy closed instead).
func socksDial(t *testing.T, address string, request []byte) (int, net.Conn) {
	t.Helper()
	conn, err := net.Dial("tcp4", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write([]byte{5, 2, 2, 0}); err != nil { // user/password and none
		return -1, conn
	}
	answer := make([]byte, 2)
	if _, err := io.ReadFull(conn, answer); err != nil {
		return -1, conn
	}
	if !bytes.Equal(answer, []byte{5, 0}) {
		t.Fatalf("greeting answer %v", answer)
	}
	if _, err := conn.Write(request); err != nil {
		return -1, conn
	}
	reply := make([]byte, 10)
	if _, err := io.ReadFull(conn, reply); err != nil {
		return -1, conn
	}
	return int(reply[1]), conn
}

func TestSOCKS5StreamsThroughTheSameRoutesAndNeverResolvesNames(t *testing.T) {
	lan := &lanTestSource{}
	proxy := startLANProxy(t, lan, AccessRoute{MatchType: AccessMatchExact, Hostname: "app.tunnel.example.test"})
	requests := [][]byte{
		socksDomain("Name-That-Only-The-Exit-Resolves.example.org", 8443),
		{5, 1, 0, 1, 198, 51, 100, 7, 0, 80},
		append(append([]byte{5, 1, 0, 4}, net.ParseIP("2001:db8:2::1").To16()...), 1, 187),
		socksDomain("app.tunnel.example.test", 443),
	}
	for _, request := range requests {
		reply, conn := socksDial(t, proxy.ProxyAddress, request)
		if reply != 0 {
			t.Fatalf("%v: reply %d", request, reply)
		}
		if _, err := conn.Write([]byte("canary")); err != nil {
			t.Fatal(err)
		}
		echo := make([]byte, 6)
		if _, err := io.ReadFull(conn, echo); err != nil || string(echo) != "canary" {
			t.Fatalf("%v: echo %q %v", request, echo, err)
		}
	}
	want := "name-that-only-the-exit-resolves.example.org:8443 198.51.100.7:80 [2001:db8:2::1]:443"
	if got := strings.Join(lan.openedHosts(), " "); got != want {
		t.Fatalf("opened %s, want %s (the temporary tunnel goes through its own source)", got, want)
	}
	// The port still speaks HTTP: the PAC and CONNECT.
	response, err := http.Get(proxy.PACURL)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("PAC: %v %v", response, err)
	}
	_ = response.Body.Close()
	if status, _, _ := connect(t, proxy, "example.org:443"); status != http.StatusOK {
		t.Fatalf("CONNECT status %d", status)
	}
}

// SOCKS5 refuses exactly what CONNECT refuses, and says why with the RFC 1928 code.
func TestSOCKS5RefusesWhatConnectRefuses(t *testing.T) {
	lan := &lanTestSource{refuse: map[string]error{
		"unrouted.example.org": &lanroute.Refusal{Err: lanroute.ErrNotRouted, Message: "not routed"},
		"denied.example.org":   &lanroute.Refusal{Err: lanroute.ErrNoAccess, Message: "no access"},
		"offline.example.org":  &lanroute.Refusal{Err: lanroute.ErrOffline, Message: "offline"},
		"silent.example.org":   &lanroute.Refusal{Err: lanroute.ErrNotAnswering, Message: "nothing answers"},
		"closed.example.org":   &lanroute.Refusal{Err: lanroute.ErrPortClosed, Message: "refused"},
		"broken.example.org":   errors.New("the daemon is restarting"),
	}}
	proxy := startLANProxy(t, lan, AccessRoute{MatchType: AccessMatchExact, Hostname: "app.tunnel.example.test"})
	for _, c := range []struct {
		host          string
		port          uint16
		reply, status int
	}{
		{"unrouted.example.org", 443, 2, http.StatusForbidden},
		{"denied.example.org", 443, 2, http.StatusForbidden},
		{"offline.example.org", 443, 4, http.StatusBadGateway},
		{"silent.example.org", 443, 4, http.StatusBadGateway},
		{"closed.example.org", 443, 5, http.StatusBadGateway},
		{"broken.example.org", 443, 1, http.StatusServiceUnavailable},
		{"app.tunnel.example.test", 80, 2, http.StatusBadRequest},
	} {
		if reply, _ := socksDial(t, proxy.ProxyAddress, socksDomain(c.host, c.port)); reply != c.reply {
			t.Errorf("%s:%d: reply %d, want %d", c.host, c.port, reply, c.reply)
		}
		if status, _, _ := connect(t, proxy, net.JoinHostPort(c.host, itoa(c.port))); status != c.status {
			t.Errorf("%s:%d: CONNECT %d, want %d", c.host, c.port, status, c.status)
		}
	}
	opened := len(lan.openedHosts())
	for name, c := range map[string]struct {
		request []byte
		reply   int
	}{
		"BIND":           {[]byte{5, 2, 0, 1, 198, 51, 100, 7, 0, 80}, 7},
		"UDP ASSOCIATE":  {[]byte{5, 3, 0, 1, 198, 51, 100, 7, 0, 80}, 7},
		"address type":   {[]byte{5, 1, 0, 9}, 8},
		"port 0":         {socksDomain("example.org", 0), 1},
		"invalid name":   {socksDomain("user@example.org", 80), 1},
		"line break":     {socksDomain("a.example\r\nHost: b", 80), 1},
		"empty name":     {socksDomain("", 80), -1},
		"wrong version":  {[]byte{4, 1, 0, 1, 198, 51, 100, 7, 0, 80}, -1},
		"zone in a name": {socksDomain("fe80::1%eth0", 80), 1},
	} {
		if reply, _ := socksDial(t, proxy.ProxyAddress, c.request); reply != c.reply {
			t.Errorf("%s: reply %d, want %d", name, reply, c.reply)
		}
	}
	if got := len(lan.openedHosts()); got != opened {
		t.Fatalf("a malformed request opened a stream: %v", lan.openedHosts()[opened:])
	}
	// No acceptable method: credentials are never asked for.
	conn, err := net.Dial("tcp4", proxy.ProxyAddress)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte{5, 1, 2})
	if answer, err := io.ReadAll(conn); err != nil || !bytes.Equal(answer, []byte{5, 0xff}) {
		t.Fatalf("answer %v %v", answer, err)
	}
}

func itoa(port uint16) string { return map[uint16]string{80: "80", 443: "443"}[port] }

func TestSOCKS5WithoutLANServesLeasesOnly(t *testing.T) {
	proxy := startLANProxy(t, nil, AccessRoute{MatchType: AccessMatchExact, Hostname: "app.tunnel.example.test"})
	if reply, _ := socksDial(t, proxy.ProxyAddress, socksDomain("app.tunnel.example.test", 443)); reply != 0 {
		t.Fatalf("temporary tunnel reply %d", reply)
	}
	if reply, _ := socksDial(t, proxy.ProxyAddress, socksDomain("example.org", 443)); reply != 2 {
		t.Fatalf("other host reply %d", reply)
	}
}

// Another OS user, or a peer that cannot be attributed, gets no answer at all: nothing is opened for them.
func TestSOCKS5IsClosedToOtherUsers(t *testing.T) {
	for reason, owner := range map[string]func(net.Conn) (uint32, error){
		refusalOtherUser:    func(net.Conn) (uint32, error) { return 502, nil },
		refusalLookupFailed: func(net.Conn) (uint32, error) { return 0, errors.New("no owner") },
	} {
		proxy := startPeerTestProxy(t, owner, 501)
		if reply, _ := socksDial(t, proxy.ProxyAddress, socksDomain("one.private.example.test", 443)); reply != -1 {
			t.Fatalf("%s: reply %d", reason, reply)
		}
		if got := proxy.Refusals()[reason]; got != 1 {
			t.Fatalf("%s: refusals %v", reason, proxy.Refusals())
		}
		if hosts := proxy.source.(*accessTestSource).hosts; len(hosts) != 0 {
			t.Fatalf("%s: opened %v", reason, hosts)
		}
	}
}

// Half a handshake, or none, is dropped after the header timeout and does not hold a connection slot.
func TestSilentConnectionsAreDroppedAtTheHeaderTimeout(t *testing.T) {
	proxy, err := StartAccessProxy(t.Context(), AccessProxyConfig{Source: &accessTestSource{}, HeaderTimeout: 100 * time.Millisecond, MaximumConnections: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	for _, sent := range [][]byte{nil, {5}, {5, 1, 0}, {5, 1, 0, 5, 1}} {
		conn, err := net.Dial("tcp4", proxy.ProxyAddress)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = conn.Write(sent)
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		if _, err := io.Copy(io.Discard, conn); errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("%v: still open", sent)
		}
		_ = conn.Close()
	}
}

func TestProxyCloseEndsSOCKSStreams(t *testing.T) {
	proxy := startLANProxy(t, &lanTestSource{})
	reply, conn := socksDial(t, proxy.ProxyAddress, socksDomain("example.org", 443))
	if reply != 0 {
		t.Fatalf("reply %d", reply)
	}
	if err := proxy.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(conn); errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("the stream outlived the proxy")
	}
}

// The address people put in other apps survives a restart, and a hostd that takes over gets the port from the one that
// drains, whose open streams go on.
func TestProxyKeepsItsAddress(t *testing.T) {
	file := filepath.Join(t.TempDir(), "proxy-address")
	start := func() *AccessProxy {
		t.Helper()
		proxy, err := StartAccessProxy(t.Context(), AccessProxyConfig{Source: &accessTestSource{}, LAN: &lanTestSource{}, AddressFile: file})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = proxy.Close() })
		return proxy
	}
	first := start()
	if got := SOCKSAddress(t.Context(), file); got != first.ProxyAddress {
		t.Fatalf("SOCKSAddress %q, want %q", got, first.ProxyAddress)
	}
	_, stream := socksDial(t, first.ProxyAddress, socksDomain("example.org", 443))
	time.AfterFunc(200*time.Millisecond, func() { _ = first.StopAccepting() })
	second := start()
	if second.ProxyAddress != first.ProxyAddress {
		t.Fatalf("address changed from %s to %s", first.ProxyAddress, second.ProxyAddress)
	}
	if _, err := stream.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(stream, make([]byte, 1)); err != nil {
		t.Fatalf("the draining proxy cut an open stream: %v", err)
	}
	_ = second.Close()
	if got := SOCKSAddress(t.Context(), file); got != "" {
		t.Fatalf("a stopped proxy is reported at %s", got)
	}
	for _, bad := range []string{"", "192.0.2.1:80", "127.0.0.1:0", "garbage"} {
		if err := os.WriteFile(file, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := SOCKSAddress(t.Context(), file); got != "" {
			t.Fatalf("%q accepted as %q", bad, got)
		}
	}
}

// After the hand-over the system setting is the new hostd's: the old one's shutdown must not remove it.
func TestAccessServiceHandsTheSettingOver(t *testing.T) {
	configurator := &accessConfiguratorStub{}
	service, err := NewAccessService(AccessServiceConfig{Proxy: AccessProxyConfig{Source: &accessTestSource{routes: []AccessRoute{{Hostname: "private.example.test"}}}}, Configurator: configurator, PollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	address := service.proxy.ProxyAddress
	if err := service.StopAccepting(t.Context()); err != nil {
		t.Fatal(err)
	}
	if conn, err := net.DialTimeout("tcp4", address, time.Second); err == nil {
		_ = conn.Close()
		t.Fatal("the port is still held")
	}
	if err := service.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, call := range configurator.snapshot() {
		if call == "remove" {
			t.Fatalf("calls %v", configurator.snapshot())
		}
	}
}
