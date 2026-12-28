package forward_test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	"github.com/pinksaucepasta/paperboat/edge/internal/quicforward"
	"github.com/pinksaucepasta/paperboat/edge/internal/runtime"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

// visitorIP is an address of this host that is not loopback: a holder takes no loopback visitor from a peer.
func visitorIP(t *testing.T) net.IP {
	t.Helper()
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addresses {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsGlobalUnicast() {
			return n.IP
		}
	}
	t.Fatal("this host has no IPv4 address but loopback")
	return nil
}

// serveQUIC gives n the HTTP/3 side of its public port as the edge runs it, on every address.
func serveQUIC(t *testing.T, n *node) {
	t.Helper()
	server, err := runtime.NewHTTP3Server((&net.UDPAddr{Port: int(n.port)}).String(), n.handler(), &tls.Config{Certificates: []tls.Certificate{n.cert}}, 32<<10)
	if err != nil {
		t.Fatal(err)
	}
	server.Admit, server.Datagrams = n.public.ServesHTTPS, n.mesh
	server.Forward = quicforward.Config{Mesh: n.mesh, ServerName: n.public.ServerName, Elsewhere: n.public.HTTP3Elsewhere}
	if err := server.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	n.mesh.SetQUICInjector(server)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	})
}

// quicVisitor is one QUIC connection of a visitor.
type quicVisitor struct {
	conn *quic.Conn
	http *http3.ClientConn
}

func quicSocket(t *testing.T) *quic.Transport {
	t.Helper()
	socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: visitorIP(t)})
	if err != nil {
		t.Fatal(err)
	}
	transport := &quic.Transport{Conn: socket}
	t.Cleanup(func() { _ = transport.Close(); _ = socket.Close() })
	return transport
}

func dialQUIC(t *testing.T, c trio, via *node, name string, version quic.Version, from *quic.Transport) (*quicVisitor, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := from.Dial(ctx, &net.UDPAddr{IP: visitorIP(t), Port: int(via.port)}, &tls.Config{RootCAs: c.holder.pool, ServerName: name, NextProtos: []string{http3.NextProtoH3}}, &quic.Config{Versions: []quic.Version{version}})
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { _ = conn.CloseWithError(0, "") })
	return &quicVisitor{conn: conn, http: (&http3.Transport{}).NewClientConn(conn)}, nil
}

func (v *quicVisitor) get(t *testing.T, name string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+name+"/", nil)
	response, err := v.http.RoundTrip(request)
	if err != nil {
		t.Fatalf("GET %s: %v", name, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// A visitor who reaches an edge that does not hold the name is served over HTTP/3 by the one that does, which ends the TLS and sees the
// visitor's own address. Go's ClientHello has post-quantum keys and needs two packets.
func TestForwardQUIC(t *testing.T) {
	c := newTrio(t)
	entry, holder := c.node(t, "edge-a"), c.node(t, "edge-b")
	holder.held.put(appName)
	cluster(entry, holder)
	serveQUIC(t, entry)
	serveQUIC(t, holder)
	eventually(t, "the holder to be known", func() bool { return holdersOf(entry, appName) == "edge-b" })
	for _, version := range []quic.Version{quic.Version1, quic.Version2} {
		from := quicSocket(t)
		v, err := dialQUIC(t, c, entry, appName, version, from)
		if err != nil {
			t.Fatalf("version %v: %v", version, err)
		}
		body := v.get(t, appName)
		if !strings.Contains(body, "holder=edge-b") || !strings.Contains(body, "remote="+from.Conn.LocalAddr().String()) || !strings.Contains(body, "attested=true") {
			t.Fatalf("version %v: %q", version, body)
		}
	}
	direct, err := dialQUIC(t, c, holder, appName, quic.Version1, quicSocket(t))
	if err != nil {
		t.Fatal(err)
	}
	if body := direct.get(t, appName); !strings.Contains(body, "attested=false") {
		t.Fatalf("a direct visitor: %q", body)
	}
	if entry.mesh.Stats().BytesOut == 0 || holder.hits.Load() != 3 {
		t.Fatalf("the holder served %d of 3 visitors", holder.hits.Load())
	}
}

// The visitor's address changes during the connection, and with it the connection ID: it stays the same connection.
func TestForwardQUICFollowsAMovedVisitor(t *testing.T) {
	c := newTrio(t)
	entry, holder := c.node(t, "edge-a"), c.node(t, "edge-b")
	holder.held.put(appName)
	cluster(entry, holder)
	serveQUIC(t, entry)
	serveQUIC(t, holder)
	eventually(t, "the holder to be known", func() bool { return holdersOf(entry, appName) == "edge-b" })
	first, second := quicSocket(t), quicSocket(t)
	v, err := dialQUIC(t, c, entry, appName, quic.Version1, first)
	if err != nil {
		t.Fatal(err)
	}
	v.get(t, appName)
	path, err := v.conn.AddPath(second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := path.Probe(ctx); err != nil {
		t.Fatalf("the new address: %v", err)
	}
	if err := path.Switch(); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if body := v.get(t, appName); !strings.Contains(body, "holder=edge-b") {
			t.Fatalf("after the move: %q", body)
		}
	}
	if got := v.conn.LocalAddr().String(); got != second.Conn.LocalAddr().String() {
		t.Fatalf("the visitor still uses %s", got)
	}
}

func TestForwardQUICRefusesAnUnknownNameAtOnce(t *testing.T) {
	c := newTrio(t)
	entry, holder := c.node(t, "edge-a"), c.node(t, "edge-b")
	holder.held.put(appName)
	cluster(entry, holder)
	serveQUIC(t, entry)
	serveQUIC(t, holder)
	eventually(t, "the holder to be known", func() bool { return holdersOf(entry, appName) == "edge-b" })
	started := time.Now()
	_, err := dialQUIC(t, c, entry, "app2.example.test", quic.Version1, quicSocket(t))
	var refused *quic.TransportError
	if !errors.As(err, &refused) || !refused.ErrorCode.IsCryptoError() || time.Since(started) > time.Second {
		t.Fatalf("after %v: %v", time.Since(started), err)
	}
}

// The holder serves the visitors of another customer's edge only for a workspace both serve, as the server tells the holder.
func TestForwardQUICBetweenOwnEdges(t *testing.T) {
	c := newTrio(t)
	entry, holder := c.ownNode(t, "own-a", nil), c.ownNode(t, "own-b", nil)
	const foreign = "app2.example.test"
	holder.held.put(appName, foreign)
	entry.src.setOwned("w1", appName, holder.id)
	entry.src.setOwned("w1", foreign, holder.id) // what a forged edge would believe
	holder.src.setOwned("w1", appName, holder.id)
	holder.src.setOwned("w2", foreign, holder.id)
	entry.src.setPeers(holder.shares("w1"))
	holder.src.setPeers(entry.shares("w1"))
	entry.start()
	holder.start()
	serveQUIC(t, entry)
	serveQUIC(t, holder)
	linked(t, entry, holder)
	eventually(t, "the holder to be known", func() bool { return holdersOf(entry, appName) == "own-b" })
	v, err := dialQUIC(t, c, entry, appName, quic.Version1, quicSocket(t))
	if err != nil {
		t.Fatal(err)
	}
	if body := v.get(t, appName); !strings.Contains(body, "holder=own-b") {
		t.Fatal(body)
	}
	if _, _, err := entry.mesh.ForwardQUIC(t.Context(), foreign, make([]byte, 16), make([]byte, 8), func(netip.AddrPort, []byte) {}); !errors.Is(err, forward.ErrUnavailable) || errors.Is(err, forward.ErrNoHolder) {
		t.Fatalf("a name of another workspace: %v", err)
	}
}
