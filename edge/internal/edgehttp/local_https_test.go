package edgehttp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/proxyprotocol"
)

// localProxy plays the server's HTTPS proxy on this machine: it reads the PROXY header, then speaks TLS and echoes lines.
// It returns its address and the client addresses it was told.
func localProxy(t *testing.T, config *tls.Config) (string, <-chan netip.AddrPort) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	clients := make(chan netip.AddrPort, 4)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				header := make([]byte, 28)
				if _, err := io.ReadFull(conn, header); err == io.EOF {
					return // dialed and closed again, as the test does itself
				} else if err != nil || !bytes.HasPrefix(header, []byte(proxyprotocol.Signature)) || header[13] != 0x11 {
					t.Errorf("no PROXY header for TCP over IPv4: %x %v", header, err)
					return
				}
				address, _ := netip.AddrFromSlice(header[16:20])
				clients <- netip.AddrPortFrom(address, uint16(header[24])<<8|uint16(header[25]))
				secure := tls.Server(conn, config)
				_, _ = io.Copy(secure, secure)
				_ = secure.CloseWrite()
			}()
		}
	}()
	return listener.Addr().String(), clients
}

func echo(t *testing.T, conn net.Conn, line string) error {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, line+"\n"); err != nil {
		return err
	}
	got, err := bufio.NewReader(conn).ReadString('\n')
	if err == nil && got != line+"\n" {
		t.Fatalf("echoed %q", got)
	}
	return err
}

// The names of the server on this machine reach its proxy still encrypted, with the visitor's address and without the
// control plane; every other name does not, and an open connection survives the listener until the drain ends.
func TestLocalNamesGoEncryptedToTheProxyOnThisMachine(t *testing.T) {
	const host = "app.boat.example.test"
	clientConfig, serverConfig, _, _, _ := task24Certificates(t, host)
	clientConfig.ServerName = host
	address, clients := localProxy(t, serverConfig)
	local, err := ParseLocalHTTPS(address + " api.boat.example.test " + host)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registry, err := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()
	public, err := NewPublicTCPListeners(PublicTCPListenerConfig{Local: local, Authority: &tlsAuthorityFixture{}, Routes: registry, ListenHost: "127.0.0.1", Interval: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := public.WrapTLSListener(raw, func(string) bool { return false }, nil)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := tls.Dial("tcp", raw.Addr().String(), clientConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := echo(t, conn, "hello"); err != nil {
		t.Fatal(err)
	}
	if got := <-clients; got.String() != conn.LocalAddr().String() {
		t.Fatalf("the proxy was told %s, the visitor is %s", got, conn.LocalAddr())
	}
	for _, other := range []string{"boat.example.test", "x.app.boat.example.test", "tunnel.preview.boat.example.test"} {
		config := clientConfig.Clone()
		config.ServerName = other
		if c, err := tls.Dial("tcp", raw.Addr().String(), config); err == nil {
			c.Close()
			t.Fatalf("%s was answered", other)
		}
	}
	select {
	case got := <-clients:
		t.Fatalf("another name reached the proxy from %s", got)
	default:
	}

	// The edge itself reaches its control plane without port 443, which it opens later.
	direct, err := local.Dial(t.Context(), "tcp", net.JoinHostPort(host, "443"))
	if err != nil {
		t.Fatal(err)
	}
	if got := direct.RemoteAddr().String(); got != address {
		t.Fatalf("the edge dialed %s, the proxy is at %s", got, address)
	}
	direct.Close()

	// An edge update closes the listener first; the open connection goes on.
	_ = listener.Close()
	if err := echo(t, conn, "after the listener"); err != nil {
		t.Fatalf("the open connection was cut with the listener: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	public.Drain(ctx)
	if ctx.Err() == nil {
		t.Fatal("the drain did not wait for the open connection")
	}
	if err := echo(t, conn, "after the drain"); err == nil {
		t.Fatal("the connection outlived the drain")
	}
}

func TestTheDrainEndsWithTheLastLocalConnection(t *testing.T) {
	const host = "app.boat.example.test"
	_, serverConfig, _, _, _ := task24Certificates(t, host)
	address, _ := localProxy(t, serverConfig)
	local, err := ParseLocalHTTPS(address + " " + host)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	close(closed)
	began := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	local.drain(ctx, closed)
	if ctx.Err() != nil || time.Since(began) > 5*time.Second {
		t.Fatal("a drain without open connections waited")
	}
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	if local.track(left) {
		t.Fatal("a stopped edge took another connection")
	}
}

func TestParseLocalHTTPSTakesOnlyLoopbackAndNames(t *testing.T) {
	if l, err := ParseLocalHTTPS(""); l != nil || err != nil || l.serves("app.example.test") {
		t.Fatalf("no rule: %v %v", l, err)
	}
	for _, bad := range []string{"127.0.0.1:7281", "192.0.2.1:443 app.example.test", "localhost:7281 app.example.test", "127.0.0.1:0 app.example.test", "127.0.0.1:7281 *.example.test", "127.0.0.1:7281 App.example.test"} {
		if _, err := ParseLocalHTTPS(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
