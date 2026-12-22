package udpflow

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
)

// fakeConn is one end of a datagram connection with a maximum size; lose drops a datagram by its number.
type fakeConn struct {
	max   int
	peer  *fakeConn
	in    chan []byte
	lose  func(n int) bool
	count int
	block chan struct{}
}

func fakePair(max int) (*fakeConn, *fakeConn) {
	a, b := &fakeConn{max: max, in: make(chan []byte, 4096)}, &fakeConn{max: max, in: make(chan []byte, 4096)}
	a.peer, b.peer = b, a
	return a, b
}

func (c *fakeConn) SendDatagram(b []byte) error {
	if c.block != nil {
		<-c.block
	}
	if len(b) > c.max {
		return &quic.DatagramTooLargeError{MaxDatagramPayloadSize: int64(c.max)}
	}
	c.count++
	if c.lose != nil && c.lose(c.count) {
		return nil
	}
	c.peer.in <- bytes.Clone(b)
	return nil
}

func (c *fakeConn) ReceiveDatagram(ctx context.Context) ([]byte, error) {
	select {
	case b := <-c.in:
		return b, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type packet struct {
	client  netip.AddrPort
	payload []byte
}

func openPair(t *testing.T, left, right *Mux) (*Channel, *Channel, chan packet, chan packet) {
	t.Helper()
	a, b := net.Pipe()
	toA, toB := make(chan packet, 4096), make(chan packet, 4096)
	into := func(ch chan packet) Handler {
		return func(client netip.AddrPort, payload []byte) { ch <- packet{client, bytes.Clone(payload)} }
	}
	var accepted *Channel
	var wg sync.WaitGroup
	wg.Go(func() {
		c, err := Accept(b, right, ID{1}, into(toB), nil)
		if err != nil {
			t.Error(err)
		}
		accepted = c
	})
	opened, err := Open(a, left, ID{1}, into(toA), nil)
	if err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	t.Cleanup(func() { _ = opened.Close(); _ = accepted.Close() })
	return opened, accepted, toA, toB
}

func receive(t *testing.T, ch chan packet) packet {
	t.Helper()
	select {
	case p := <-ch:
		return p
	case <-time.After(5 * time.Second):
		t.Fatal("no packet")
		return packet{}
	}
}

func TestPacketsKeepTheirBoundariesAndClient(t *testing.T) {
	for _, mode := range []string{"datagrams", "stream"} {
		t.Run(mode, func(t *testing.T) {
			var left, right *Mux
			if mode == "datagrams" {
				a, b := fakePair(1200)
				left, right = NewMux(t.Context(), a), NewMux(t.Context(), b)
			}
			opened, accepted, toA, toB := openPair(t, left, right)
			if opened.Datagrams() != (mode == "datagrams") {
				t.Fatal("wrong mode")
			}
			for _, size := range []int{0, 1, 1150, 1173, 1174, 1182, 1183, 1200, 1472, 1500, 2360, 4096, MaxPacket} {
				for _, client := range []netip.AddrPort{addr("192.0.2.1:53"), addr("[2001:db8::1]:65535")} {
					payload := bytes.Repeat([]byte{byte(size), 7}, size/2+1)[:size]
					opened.Send(client, payload)
					if p := receive(t, toB); p.client != client || !bytes.Equal(p.payload, payload) {
						t.Fatalf("size %d: got %d bytes from %s", size, len(p.payload), p.client)
					}
					accepted.Send(client, payload)
					if p := receive(t, toA); p.client != client || !bytes.Equal(p.payload, payload) {
						t.Fatalf("size %d back: got %d bytes for %s", size, len(p.payload), p.client)
					}
				}
			}
			opened.Send(addr("192.0.2.1:53"), make([]byte, MaxPacket+1))
			if opened.Stats().DroppedSize.Load() != 1 {
				t.Fatal("an oversized packet was not counted")
			}
			// One end closes: the other ends too.
			_ = opened.Close()
			select {
			case <-accepted.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("the other end stayed open")
			}
		})
	}
}

func TestALostFragmentLosesOnlyItsPacket(t *testing.T) {
	a, b := fakePair(1200)
	a.lose = func(n int) bool { return n == 2 }
	opened, _, _, toB := openPair(t, NewMux(t.Context(), a), NewMux(t.Context(), b))
	client := addr("192.0.2.1:1")
	opened.Send(client, bytes.Repeat([]byte{1}, 3000))
	opened.Send(client, bytes.Repeat([]byte{2}, 3000))
	if p := receive(t, toB); len(p.payload) != 3000 || p.payload[0] != 2 {
		t.Fatalf("got %d bytes of packet %d", len(p.payload), p.payload[0])
	}
}

func TestUnfinishedPacketsAreBounded(t *testing.T) {
	var r reassembler
	for i := range 10 * maxPending {
		r.add(frame{client: addr("192.0.2.1:1"), fragment: true, packet: uint32(i), count: 2, payload: []byte{1}}, start)
	}
	if len(r.pending) > maxPending || len(r.order) > maxPending {
		t.Fatalf("%d pending, %d ordered", len(r.pending), len(r.order))
	}
	last := uint32(10*maxPending - 1)
	if whole, ok := r.add(frame{client: addr("192.0.2.1:1"), fragment: true, packet: last, index: 1, count: 2, payload: []byte{2}}, start); !ok || !bytes.Equal(whole, []byte{1, 2}) {
		t.Fatal("the newest packet was not kept")
	}
	r.add(frame{client: addr("192.0.2.1:1"), fragment: true, packet: 1 << 20, count: 2, payload: []byte{1}}, start.Add(2*pendingAfter))
	if len(r.pending) != 1 {
		t.Fatalf("%d pending after they expired", len(r.pending))
	}
}

// One client floods a blocked connection. Another client's few packets all arrive once it moves again.
func TestAFloodDropsOnlyItsOwnPackets(t *testing.T) {
	a, b := fakePair(1200)
	a.block = make(chan struct{})
	opened, _, _, toB := openPair(t, NewMux(t.Context(), a), NewMux(t.Context(), b))
	flood, quiet := addr("192.0.2.1:1"), addr("192.0.2.2:1")
	for range 5000 {
		opened.Send(flood, make([]byte, 1000))
	}
	for i := range 20 {
		opened.Send(quiet, []byte{byte(i)})
	}
	for range 2000 {
		opened.Send(flood, make([]byte, 1000))
	}
	close(a.block)
	for want := 0; want < 20; {
		p := receive(t, toB)
		if p.client == quiet {
			if int(p.payload[0]) != want {
				t.Fatalf("quiet client's packet %d arrived, want %d", p.payload[0], want)
			}
			want++
		}
	}
	if opened.Stats().DroppedQueue.Load() < 7000-queuePackets {
		t.Fatalf("only %d dropped", opened.Stats().DroppedQueue.Load())
	}
}

func TestManyClientsNeverGrowTheQueue(t *testing.T) {
	q := newQueue()
	c := &Channel{done: make(chan struct{})}
	for i := range 20000 {
		q.push(queued{channel: c, client: netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)}), 1), at: start})
	}
	if q.total != queuePackets {
		t.Fatalf("%d packets waiting", q.total)
	}
	if _, ok := q.pop(start.Add(2 * maxAge)); ok || q.total != 0 || len(q.clients) != 0 {
		t.Fatal("packets past their age were sent, or left behind")
	}
}

func FuzzParseFrame(f *testing.F) {
	f.Add(append(appendHeader(nil, ID{1}, addr("192.0.2.1:1"), true), 0, 0, 0, 1, 0, 2, 9))
	f.Add(append(appendHeader(nil, ID{1}, addr("[2001:db8::1]:1"), false), 9))
	f.Fuzz(func(t *testing.T, b []byte) {
		if p, err := parseFrame(b); err == nil && (!p.client.IsValid() || len(p.payload) > MaxPacket) {
			t.Fatalf("accepted %+v", p)
		}
	})
}

func TestOpenRefusesADifferentMode(t *testing.T) {
	a, b := net.Pipe()
	go func() { _, _ = b.Write([]byte{readyDatagrams}); _, _ = io.Copy(io.Discard, b) }()
	if _, err := Open(a, nil, ID{1}, nil, nil); err != ErrMode {
		t.Fatalf("got %v", err)
	}
}
