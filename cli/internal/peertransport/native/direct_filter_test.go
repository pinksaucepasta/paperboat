package native_test

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"sync/atomic"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/mesh"
	"tailscale.com/types/key"
	"tailscale.com/wgengine/magicsock"
)

// directFilter controls the native tests' underlay: it can drop direct UDP, hold back WireGuard handshakes and keep
// DERP to discovery and control only.
type directFilter struct {
	blockHandshakes atomic.Bool
	enabled         atomic.Bool
	writes          atomic.Uint64
	directData      atomic.Uint64
	derpData        atomic.Uint64
	allowDERP       atomic.Bool
	dropped         atomic.Uint64
}

// Retain real authenticated discovery/control while making DERP data unavailable unless allowDERP is set.
type controlOnlyCarrier struct {
	magicsock.DERPCarrier
	filter *directFilter
}

func (c controlOnlyCarrier) Send(k key.NodePublic, p []byte) error {
	if c.filter.blockHandshakes.Load() && len(p) >= 4 && binary.LittleEndian.Uint32(p) == 1 {
		return nil
	}
	if c.filter.allowDERP.Load() || mesh.IsMeowPacket(p) {
		var counter *atomic.Uint64
		if len(p) >= 4 && binary.LittleEndian.Uint32(p) == 4 {
			counter = &c.filter.derpData
		}
		_, err := countedWrite(counter, len(p), func() (int, error) { return len(p), c.DERPCarrier.Send(k, p) })
		return err
	}
	return nil
}
func (c controlOnlyCarrier) SendControl(k key.NodePublic, p []byte) error {
	return c.DERPCarrier.(magicsock.DERPControlSender).SendControl(k, p)
}
func (f *directFilter) wrapCarrier(c magicsock.DERPCarrier) magicsock.DERPCarrier {
	return controlOnlyCarrier{c, f}
}

func (f *directFilter) ListenPacket(ctx context.Context, network, address string) (net.PacketConn, error) {
	pc, err := (&net.ListenConfig{}).ListenPacket(ctx, network, address)
	if err != nil {
		return nil, err
	}
	udp, ok := pc.(*net.UDPConn)
	if !ok {
		_ = pc.Close()
		return nil, net.ErrClosed
	}
	return &filteredPacketConn{UDPConn: udp, filter: f}, nil
}

type filteredPacketConn struct {
	*net.UDPConn
	filter *directFilter
}

func (c *filteredPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	port := 0
	if udp, ok := addr.(*net.UDPAddr); ok {
		port = udp.Port
	}
	return c.write(p, uint16(port), func() (int, error) { return c.UDPConn.WriteTo(p, addr) })
}

func (c *filteredPacketConn) WriteToUDPAddrPort(p []byte, addr netip.AddrPort) (int, error) {
	return c.write(p, addr.Port(), func() (int, error) { return c.UDPConn.WriteToUDPAddrPort(p, addr) })
}

func (c *filteredPacketConn) write(p []byte, port uint16, write func() (int, error)) (int, error) {
	if !c.filter.enabled.Load() {
		c.filter.dropped.Add(1)
		return len(p), nil
	}
	c.filter.writes.Add(1)
	var counter *atomic.Uint64
	if len(p) >= 4 && binary.LittleEndian.Uint32(p) == 4 {
		counter = &c.filter.directData
	}
	return countedWrite(counter, len(p), write)
}

// countedWrite counts p before it leaves. Counting after the syscall races the
// test: the peer can answer and the check run before the sending goroutine is
// scheduled again (seen: echo received 60us before the server's count). A
// failed or short write takes its count back.
func countedWrite(counter *atomic.Uint64, want int, write func() (int, error)) (int, error) {
	if counter == nil {
		return write()
	}
	counter.Add(1)
	n, err := write()
	if err != nil || n != want {
		counter.Add(^uint64(0))
	}
	return n, err
}
