package forward_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	"github.com/pinksaucepasta/paperboat/edge/internal/runtime"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

var udpPort = nodemesh.EntryPort{Entry: "eu", Port: 20123}

var udpVisitor = netip.MustParseAddrPort("192.0.2.9:5000")

// echoUDP is a holder that sends every packet back.
type echoUDP struct {
	mu        sync.Mutex
	trusted   []netip.AddrPort
	datagrams atomic.Int64
	refuse    error
}

func (e *echoUDP) InjectUDP(stream io.ReadWriteCloser, mux *udpflow.Mux, id udpflow.ID, _ nodemesh.EntryPort, trusted []netip.AddrPort, accept func() error) error {
	if e.refuse != nil {
		return e.refuse
	}
	if err := accept(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.trusted = trusted
	if mux != nil {
		e.datagrams.Add(1)
	}
	var channel atomic.Pointer[udpflow.Channel]
	opened, err := udpflow.Accept(stream, mux, id, func(client netip.AddrPort, payload []byte) {
		if c := channel.Load(); c != nil {
			c.Send(client, payload)
		}
	}, nil)
	channel.Store(opened)
	return err
}

// serveHTTP3 gives n an HTTP/3 server on the UDP side of its public port, as the edge runs it.
func serveHTTP3(t *testing.T, n *node) {
	t.Helper()
	server, err := runtime.NewHTTP3Server(net.JoinHostPort("127.0.0.1", strconv.Itoa(int(n.port))), http.NotFoundHandler(), nodemesh.ServerTLS(n.link, "h3", func() nodemesh.PeerSet { return nodemesh.PeerSet{} }), 32<<10)
	if err != nil {
		t.Fatal(err)
	}
	server.Admit = func(string) bool { return false } // a peer must not depend on the visitors' name gate
	server.Datagrams = n.mesh
	if err := server.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
}

func udpPair(t *testing.T) (entry, holder *node, echo *echoUDP) {
	t.Helper()
	c := newTrio(t)
	entry, holder, echo = c.node(t, "edge-a"), c.node(t, "edge-b"), &echoUDP{}
	holder.held.put(nodemesh.UDPKey(udpPort))
	holder.cfg = func(cfg *forward.Config) { cfg.UDPInjector = echo }
	cluster(entry, holder)
	eventually(t, "the holder to be known", func() bool { return len(entry.mesh.UDPPorts()) == 1 })
	return entry, holder, echo
}

// roundTrip sends payload until it comes back over a new channel.
func roundTrip(t *testing.T, entry *node, payload []byte, trusted ...netip.AddrPort) *udpflow.Channel {
	t.Helper()
	back := make(chan []byte, 64)
	channel, err := entry.mesh.ForwardUDP(t.Context(), udpPort, trusted, func(client netip.AddrPort, p []byte) {
		if client == udpVisitor {
			back <- bytes.Clone(p)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = channel.Close() })
	eventually(t, "the packet to come back", func() bool {
		channel.Send(udpVisitor, payload)
		select {
		case got := <-back:
			if !bytes.Equal(got, payload) {
				t.Fatalf("%d bytes came back changed", len(got))
			}
			return true
		case <-time.After(100 * time.Millisecond):
			return false
		}
	})
	return channel
}

func TestForwardUDPAsDatagrams(t *testing.T) {
	entry, holder, echo := udpPair(t)
	serveHTTP3(t, holder)
	// A packet of a normal internet MTU passes whole although the datagrams between the edges are smaller.
	channel := roundTrip(t, entry, bytes.Repeat([]byte("p"), 1472), udpVisitor)
	if !channel.Datagrams() || echo.datagrams.Load() != 1 {
		t.Fatal("the packets between the edges did not travel as datagrams")
	}
	echo.mu.Lock()
	trusted := echo.trusted
	echo.mu.Unlock()
	if len(trusted) != 1 || trusted[0] != udpVisitor {
		t.Fatalf("the holder was told the proven clients %v", trusted)
	}
	// A second port shares the connection; losing the link ends every channel.
	second := roundTrip(t, entry, []byte("second"))
	entry.dropLinks()
	for _, c := range []*udpflow.Channel{channel, second} {
		select {
		case <-c.Done():
		case <-time.After(10 * time.Second):
			t.Fatal("a channel outlived its link")
		}
	}
}

func TestForwardUDPFallsBackToTheStreamWhereUDPIsBlocked(t *testing.T) {
	entry, _, echo := udpPair(t) // nobody answers UDP on the holder's port
	if channel := roundTrip(t, entry, bytes.Repeat([]byte("p"), 1472)); channel.Datagrams() || echo.datagrams.Load() != 0 {
		t.Fatal("datagrams without a UDP path")
	}
	// The next port does not wait for the same timeout again.
	started := time.Now()
	roundTrip(t, entry, []byte("next"))
	if waited := time.Since(started); waited > 400*time.Millisecond {
		t.Fatalf("the second channel took %v", waited)
	}
}

func TestForwardUDPRefusals(t *testing.T) {
	entry, holder, echo := udpPair(t)
	echo.refuse = errors.New("no tunnel")
	if _, err := entry.mesh.ForwardUDP(t.Context(), udpPort, nil, func(netip.AddrPort, []byte) {}); err == nil {
		t.Fatal("a refused channel opened")
	}
	holder.held.drop(nodemesh.UDPKey(udpPort))
	eventually(t, "the holder to be forgotten", func() bool { return len(entry.mesh.UDPPorts()) == 0 })
	if _, err := entry.mesh.ForwardUDP(t.Context(), udpPort, nil, nil); !errors.Is(err, forward.ErrNoHolder) {
		t.Fatalf("without a holder: %v", err)
	}
}

// Only a peer of the directory may open the datagram connection: another certificate is refused in the handshake.
func TestForwardUDPRefusesAnUnknownNodesDatagrams(t *testing.T) {
	c := newTrio(t)
	entry, holder := c.node(t, "edge-a"), c.node(t, "edge-b")
	cluster(entry, holder)
	serveHTTP3(t, holder)
	eventually(t, "the link", func() bool { return entry.mesh.LiveLink("edge-b") != nil })
	stranger, _ := linkCertificate(t)
	if err := entry.mesh.DialDatagrams(t.Context(), "edge-b", nil); err != nil {
		t.Fatalf("a peer was refused: %v", err)
	}
	if err := entry.mesh.DialDatagrams(t.Context(), "edge-b", &stranger); err == nil {
		t.Fatal("a certificate outside the directory was accepted")
	}
}
