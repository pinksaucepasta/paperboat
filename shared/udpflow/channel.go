package udpflow

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"maps"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/quic-go/quic-go"
)

// Handler takes one packet of a client. It must not block, and payload is only valid during the call.
type Handler func(client netip.AddrPort, payload []byte)

// DatagramConn is the part of a QUIC connection packets travel on.
type DatagramConn interface {
	SendDatagram([]byte) error
	ReceiveDatagram(context.Context) ([]byte, error)
}

// Stats counts a channel's packets. Dropped packets are counted by cause, never silently lost.
type Stats struct {
	SentPackets, SentBytes, ReceivedPackets, ReceivedBytes atomic.Uint64
	DroppedQueue, DroppedStale, DroppedSize                atomic.Uint64
}

// Channel carries the packets of one UDP route over one connection.
type Channel struct {
	id      ID
	handler Handler
	onSent  func(bytes int)
	queue   *queue
	mux     *Mux // nil: the packets travel on stream
	stream  io.ReadWriteCloser
	done    chan struct{}
	once    sync.Once
	stats   Stats
}

func (c *Channel) Stats() *Stats         { return &c.stats }
func (c *Channel) Done() <-chan struct{} { return c.done }

// Datagrams reports whether packets travel as datagrams; false is the slower ordered stream.
func (c *Channel) Datagrams() bool { return c.mux != nil }

func (c *Channel) closed() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

// Send queues a copy of one packet. It never blocks: what the connection cannot take is dropped and counted.
func (c *Channel) Send(client netip.AddrPort, payload []byte) {
	if c.closed() {
		return
	}
	if len(payload) > MaxPacket {
		c.stats.DroppedSize.Add(1)
		return
	}
	c.queue.push(queued{channel: c, client: client, payload: append([]byte(nil), payload...), at: time.Now()})
}

// Close ends the channel and its stream, which ends the other side's channel too.
func (c *Channel) Close() error {
	var err error
	c.once.Do(func() {
		close(c.done)
		if c.mux != nil {
			c.mux.remove(c)
		}
		err = c.stream.Close()
	})
	return err
}

func (c *Channel) sent(n int) {
	c.stats.SentPackets.Add(1)
	c.stats.SentBytes.Add(uint64(n))
	if c.onSent != nil {
		c.onSent(n)
	}
}

func (c *Channel) received(client netip.AddrPort, payload []byte) {
	c.stats.ReceivedPackets.Add(1)
	c.stats.ReceivedBytes.Add(uint64(len(payload)))
	c.handler(client, payload)
}

const (
	readyDatagrams byte = 'd'
	readyStream    byte = 's'
)

// ErrMode reports two ends that disagree on how packets travel.
var ErrMode = errors.New("the two ends disagree on UDP datagram support")

// Accept attaches the accepting end of a channel to its stream and tells the opener it may send. mux is nil when the
// connection has no datagrams. onSent, when set, hears each packet the connection took.
func Accept(stream io.ReadWriteCloser, mux *Mux, id ID, handler Handler, onSent func(int)) (*Channel, error) {
	c := newChannel(stream, mux, id, handler, onSent)
	mode := readyStream
	if mux != nil {
		mode = readyDatagrams
	}
	if _, err := stream.Write([]byte{mode}); err != nil {
		_ = c.Close()
		return nil, err
	}
	c.start()
	return c, nil
}

// Open attaches the opening end once the other end is ready. The caller bounds the wait with the stream's deadline.
func Open(stream io.ReadWriteCloser, mux *Mux, id ID, handler Handler, onSent func(int)) (*Channel, error) {
	// Attached before the ready byte is read: the other end may send as soon as it has written it.
	c := newChannel(stream, mux, id, handler, onSent)
	var mode [1]byte
	_, err := io.ReadFull(stream, mode[:])
	if err == nil && (mode[0] == readyDatagrams) != (mux != nil) {
		err = ErrMode
	}
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	c.start()
	return c, nil
}

func newChannel(stream io.ReadWriteCloser, mux *Mux, id ID, handler Handler, onSent func(int)) *Channel {
	c := &Channel{id: id, handler: handler, onSent: onSent, mux: mux, stream: stream, done: make(chan struct{})}
	if mux != nil {
		c.queue = mux.queue
		mux.add(c)
	} else {
		c.queue = newQueue()
	}
	return c
}

func (c *Channel) start() {
	go func() {
		defer safego.Report()
		defer c.Close()
		c.readStream()
	}()
	if c.mux == nil {
		go func() {
			defer safego.Report()
			defer c.Close()
			c.writeStream()
		}()
	}
}

// readStream reads packets when there are no datagrams. With datagrams the stream carries nothing: it only ends, and
// that ends the channel.
func (c *Channel) readStream() {
	var size [2]byte
	buffer := make([]byte, maxHeader+MaxPacket)
	for {
		if _, err := io.ReadFull(c.stream, size[:]); err != nil || c.mux != nil {
			return
		}
		n := int(binary.BigEndian.Uint16(size[:]))
		if n > len(buffer) {
			return
		}
		if _, err := io.ReadFull(c.stream, buffer[:n]); err != nil {
			return
		}
		f, err := parseFrame(buffer[:n])
		if err != nil || f.fragment || f.channel != c.id {
			return
		}
		c.received(f.client, f.payload)
	}
}

func (c *Channel) writeStream() {
	buffer := make([]byte, 0, 2+maxHeader+MaxPacket)
	for {
		p, ok := c.queue.pop(time.Now())
		if !ok {
			select {
			case <-c.queue.wake:
				continue
			case <-c.done:
				return
			}
		}
		buffer = appendHeader(buffer[:2], c.id, p.client, false)
		buffer = append(buffer, p.payload...)
		binary.BigEndian.PutUint16(buffer, uint16(len(buffer)-2))
		if _, err := c.stream.Write(buffer); err != nil {
			return
		}
		c.sent(len(p.payload))
	}
}

// Mux shares one connection's datagrams between its channels.
type Mux struct {
	conn     DatagramConn
	queue    *queue // to send
	arrived  *queue // for the handlers
	packet   uint32
	mu       sync.RWMutex
	channels map[ID]*Channel
	ended    bool
	// Unknown counts datagrams for no open channel (a route that just stopped).
	Unknown atomic.Uint64
}

// NewMux starts the packet loops of one connection; they end with ctx or the connection. Nothing else may use the
// connection's datagrams.
func NewMux(ctx context.Context, conn DatagramConn) *Mux {
	m := &Mux{conn: conn, queue: newQueue(), arrived: newQueue(), channels: map[ID]*Channel{}}
	go func() { defer safego.Report(); m.receive(ctx) }()
	go func() { defer safego.Report(); m.deliver(ctx) }()
	go func() { defer safego.Report(); m.send(ctx) }()
	return m
}

func (m *Mux) add(c *Channel) {
	m.mu.Lock()
	m.channels[c.id] = c
	m.mu.Unlock()
}

func (m *Mux) remove(c *Channel) {
	m.mu.Lock()
	if m.channels[c.id] == c {
		delete(m.channels, c.id)
	}
	m.mu.Unlock()
}

// close ends the channels with their connection: a channel's stream may run over another one.
func (m *Mux) close() {
	m.mu.Lock()
	m.ended = true
	channels := slices.Collect(maps.Values(m.channels))
	m.mu.Unlock()
	for _, c := range channels {
		_ = c.Close()
	}
}

// Ended reports whether the connection is gone.
func (m *Mux) Ended() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.ended
}

// receive empties the connection's own queue at once: that one is short and drops whatever comes next, a quiet client's
// packet as soon as a flood's. The packets wait for their handler in a fair queue instead.
func (m *Mux) receive(ctx context.Context) {
	var parts reassembler
	for {
		b, err := m.conn.ReceiveDatagram(ctx)
		if err != nil {
			m.close()
			return
		}
		f, err := parseFrame(b)
		if err != nil {
			m.Unknown.Add(1)
			continue
		}
		m.mu.RLock()
		c := m.channels[f.channel]
		m.mu.RUnlock()
		if c == nil {
			m.Unknown.Add(1)
			continue
		}
		if f.fragment {
			whole, ok := parts.add(f, time.Now())
			if !ok {
				continue
			}
			f.payload = whole
		}
		m.arrived.push(queued{channel: c, client: f.client, payload: f.payload, at: time.Now()})
	}
}

func (m *Mux) deliver(ctx context.Context) {
	for {
		p, ok := m.arrived.pop(time.Now())
		if !ok {
			select {
			case <-m.arrived.wake:
				continue
			case <-ctx.Done():
				return
			}
		}
		p.channel.received(p.client, p.payload)
	}
}

func (m *Mux) send(ctx context.Context) {
	buffer := make([]byte, 0, maxHeader+fragmentSize+MaxPacket)
	for {
		p, ok := m.queue.pop(time.Now())
		if !ok {
			select {
			case <-m.queue.wake:
				continue
			case <-ctx.Done():
				return
			}
		}
		// SendDatagram waits while the connection is congested; the queue behind it stays bounded and drops.
		if err := m.write(buffer, p); err != nil {
			var tooLarge *quic.DatagramTooLargeError
			if errors.As(err, &tooLarge) {
				p.channel.stats.DroppedSize.Add(1)
				continue
			}
			return
		}
		p.channel.sent(len(p.payload))
	}
}

// write sends a packet as one datagram when the path allows it now, else as fragments. A lost fragment loses the
// packet, so nothing is split that fits.
func (m *Mux) write(buffer []byte, p queued) error {
	err := m.conn.SendDatagram(append(appendHeader(buffer, p.channel.id, p.client, false), p.payload...))
	var tooLarge *quic.DatagramTooLargeError
	if !errors.As(err, &tooLarge) {
		return err
	}
	header := appendHeader(buffer, p.channel.id, p.client, true)
	size := int(tooLarge.MaxDatagramPayloadSize) - len(header) - fragmentSize
	if size <= 0 || len(p.payload) > size*maxFragments {
		return err
	}
	count := (len(p.payload) + size - 1) / size
	m.packet++
	for i := range count {
		b := binary.BigEndian.AppendUint32(header, m.packet)
		b = append(b, byte(i), byte(count))
		b = append(b, p.payload[i*size:min((i+1)*size, len(p.payload))]...)
		if err := m.conn.SendDatagram(b); err != nil {
			return err
		}
	}
	return nil
}
