package resume

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

// ID names one resumable stream. Zero means not resumable.
type ID [16]byte

const (
	DefaultParkTimeout = 15 * time.Second
	DefaultRingBytes   = 1 << 20
	DefaultAckBytes    = 64 << 10
	DefaultAckInterval = time.Second
	// maxReadBuffer bounds decoded bytes waiting for the application; the
	// stream reader stops reading (TCP/QUIC backpressure) above it.
	maxReadBuffer = 256 << 10
)

var (
	ErrInvalid       = errors.New("resume: invalid argument")
	ErrClosed        = errors.New("resume: closed")
	ErrNotResumable  = errors.New("resume: stream is not resumable")
	ErrStaleAttach   = errors.New("resume: stale attach sequence")
	ErrOffset        = errors.New("resume: peer offset outside the replay window")
	ErrWriteAfterFIN = errors.New("resume: write after CloseWrite")
)

// Options tunes a Conn. Zero fields take the defaults.
type Options struct {
	ParkTimeout time.Duration
	RingBytes   int
	AckBytes    int
	AckInterval time.Duration
}

func (o Options) withDefaults() Options {
	if o.ParkTimeout <= 0 {
		o.ParkTimeout = DefaultParkTimeout
	}
	if o.RingBytes <= 0 {
		o.RingBytes = DefaultRingBytes
	}
	if o.AckBytes <= 0 {
		o.AckBytes = DefaultAckBytes
	}
	if o.AckInterval <= 0 {
		o.AckInterval = DefaultAckInterval
	}
	return o
}

// Budget bounds resume state per process: ring bytes reserved by live Conns
// and the number of parked Conns. A nil *Budget is unlimited.
type Budget struct {
	mu        sync.Mutex
	maxBytes  int64
	maxParked int
	bytes     int64
	parked    int
}

func NewBudget(maxBytes int64, maxParked int) *Budget {
	return &Budget{maxBytes: maxBytes, maxParked: maxParked}
}

func (b *Budget) reserve(n int64) bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.bytes+n > b.maxBytes {
		return false
	}
	b.bytes += n
	return true
}

func (b *Budget) release(n int64) {
	if b == nil || n == 0 {
		return
	}
	b.mu.Lock()
	b.bytes -= n
	b.mu.Unlock()
}

func (b *Budget) park() bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.parked >= b.maxParked {
		return false
	}
	b.parked++
	return true
}

func (b *Budget) unpark() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.parked--
	b.mu.Unlock()
}

// Usage reports reserved ring bytes and parked Conns.
func (b *Budget) Usage() (bytes int64, parked int) {
	if b == nil {
		return 0, 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bytes, b.parked
}

// Conn is a framed, resumable wrapper around a carrier stream. Read, Write,
// CloseWrite and Close are safe for concurrent use (one reader and any number
// of writers). Errors on the carrier stream never reach the application while
// the Conn can still be resumed: the Conn parks for up to ParkTimeout waiting
// for Reattach, and closes only when that fails.
type Conn struct {
	id   ID
	opts Options
	bud  *Budget

	writeMu sync.Mutex // serializes frames written to the current stream

	mu       sync.Mutex
	cond     *sync.Cond
	stream   net.Conn
	gen      uint64 // bumped per attached stream; stale readers/writers compare it
	seq      uint64 // last accepted AttachSeq
	parked   bool
	parkHeld bool // holds one Budget parked slot
	closed   bool
	closeErr error
	timer    *time.Timer
	broken   chan struct{}
	done     chan struct{}

	resumable bool
	reserved  int64
	ring      []byte // written bytes not yet acked: offsets [base, written)
	base      uint64
	written   uint64
	finSent   bool

	rbuf       []byte
	received   uint64
	ackedSent  uint64
	peerFIN    bool
	peerClosed bool
	ackKick    chan struct{}
}

// New wraps stream. prebuffered holds raw stream bytes already read past the
// 101 (for example by a bufio.Reader); they are decoded before the stream and
// their application bytes count as received. If b has no room for the ring the
// Conn still frames (the peer expects frames) but is not resumable.
func New(id ID, stream net.Conn, prebuffered []byte, b *Budget, opts Options) (*Conn, error) {
	if id == (ID{}) || stream == nil {
		return nil, ErrInvalid
	}
	opts = opts.withDefaults()
	c := &Conn{
		id: id, opts: opts, bud: b, stream: stream, gen: 1,
		broken: make(chan struct{}), done: make(chan struct{}),
		ackKick: make(chan struct{}, 1),
	}
	c.cond = sync.NewCond(&c.mu)
	if b.reserve(int64(opts.RingBytes)) {
		c.resumable = true
		c.reserved = int64(opts.RingBytes)
	}
	var src io.Reader = stream
	if len(prebuffered) > 0 {
		src = io.MultiReader(bytes.NewReader(append([]byte(nil), prebuffered...)), stream)
	}
	go c.readLoop(src, 1, false)
	go c.ackLoop()
	return c, nil
}

func (c *Conn) ID() ID { return c.id }

// Resumable reports whether a broken stream can still be reattached.
func (c *Conn) Resumable() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.resumable && !c.closed
}

// Received is the count of application bytes received from the peer. Send it
// to the peer as ResumeFrom when reattaching.
func (c *Conn) Received() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.received
}

// Broken is closed when the current stream fails and the Conn parks. After a
// Reattach a new channel is returned.
func (c *Conn) Broken() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.broken
}

// Done is closed when the Conn is closed for good.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Unacked returns the written bytes the peer has not acknowledged and the
// offset of the first one, for a handover preface.
func (c *Conn) Unacked() (from uint64, data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.base, append([]byte(nil), c.ring...)
}

// Read returns application bytes from the peer; io.EOF after the peer's FIN.
func (c *Conn) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.rbuf) == 0 && !c.peerFIN && !c.closed {
		c.cond.Wait()
	}
	if len(c.rbuf) == 0 {
		if c.peerFIN {
			return 0, io.EOF
		}
		return 0, c.closeErr
	}
	n := copy(p, c.rbuf)
	c.rbuf = c.rbuf[n:]
	if len(c.rbuf) == 0 {
		c.rbuf = nil
	}
	c.cond.Broadcast()
	return n, nil
}

// Write frames p onto the current stream. While parked it blocks until
// Reattach or close. A carrier error after the bytes entered the ring is not
// reported: the bytes are replayed on the next stream.
func (c *Conn) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		c.mu.Lock()
		for c.parked && !c.closed {
			c.cond.Wait()
		}
		c.mu.Unlock()

		c.writeMu.Lock()
		c.mu.Lock()
		if c.closed {
			err := c.closeErr
			c.mu.Unlock()
			c.writeMu.Unlock()
			return 0, err
		}
		if c.parked {
			c.mu.Unlock()
			c.writeMu.Unlock()
			continue
		}
		if c.finSent {
			c.mu.Unlock()
			c.writeMu.Unlock()
			return 0, ErrWriteAfterFIN
		}
		if c.peerClosed {
			c.mu.Unlock()
			c.writeMu.Unlock()
			return 0, io.ErrClosedPipe
		}
		if c.resumable {
			if len(c.ring)+len(p) > c.opts.RingBytes {
				c.poisonLocked()
			} else {
				c.ring = append(c.ring, p...)
			}
		}
		c.written += uint64(len(p))
		stream, gen, resumable := c.stream, c.gen, c.resumable
		c.mu.Unlock()

		_, err := stream.Write(appendDataFrames(make([]byte, 0, len(p)+dataHeader*(len(p)/MaxFrameData+1)), p))
		c.writeMu.Unlock()
		if err != nil {
			c.fail(gen)
			if !resumable {
				return 0, err
			}
		}
		return len(p), nil
	}
}

// CloseWrite sends FIN: the peer reads io.EOF after the bytes written so far,
// and a later stream error does not park once the peer has also finished.
func (c *Conn) CloseWrite() error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return c.closeErr
	}
	if c.finSent {
		c.mu.Unlock()
		return nil
	}
	c.finSent = true
	stream, gen, parked := c.stream, c.gen, c.parked
	c.mu.Unlock()
	if parked {
		return nil // Reattach replays the FIN
	}
	if _, err := stream.Write([]byte{FrameFIN}); err != nil {
		c.fail(gen)
	}
	return nil
}

// Close sends CLOSE (best effort) and releases everything.
func (c *Conn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	stream, parked := c.stream, c.parked
	c.closeLocked(ErrClosed, false)
	c.mu.Unlock()
	if !parked && c.writeMu.TryLock() {
		if d, ok := stream.(interface{ SetWriteDeadline(time.Time) error }); ok {
			_ = d.SetWriteDeadline(time.Now().Add(time.Second))
		}
		_, _ = stream.Write([]byte{FrameClose})
		c.writeMu.Unlock()
	}
	_ = stream.Close()
	return nil
}

// Reattach continues the Conn on stream. peerReceived is the peer's
// Received() (its ResumeFrom); attachSeq must exceed every earlier one. The
// previous stream is closed. Bytes from peerReceived up to everything written
// are replayed under the write lock. On refusal for a poisoned, closed or
// out-of-window Conn the Conn is closed; a stale attachSeq leaves it alone.
// The caller closes stream when an error is returned.
func (c *Conn) Reattach(stream net.Conn, peerReceived uint64, attachSeq uint64) error {
	if stream == nil {
		return ErrInvalid
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	if attachSeq <= c.seq {
		c.mu.Unlock()
		return ErrStaleAttach
	}
	if !c.resumable {
		old := c.stream
		c.closeLocked(ErrNotResumable, false)
		c.mu.Unlock()
		_ = old.Close()
		return ErrNotResumable
	}
	if peerReceived < c.base || peerReceived > c.written {
		old := c.stream
		c.closeLocked(ErrOffset, false)
		c.mu.Unlock()
		_ = old.Close()
		return ErrOffset
	}
	// Invalidate the old stream first so a writer blocked on it returns and
	// releases the write lock.
	// parked (without a budget slot or timer) holds writers off the dead
	// stream until the replay below.
	old := c.stream
	c.seq = attachSeq
	c.gen++
	c.parked = true
	c.cond.Broadcast()
	c.mu.Unlock()
	_ = old.Close()

	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.mu.Lock()
	if c.closed || c.seq != attachSeq {
		err := c.closeErr
		if !c.closed {
			err = ErrStaleAttach
		}
		c.mu.Unlock()
		return err
	}
	if !c.resumable || peerReceived < c.base {
		// Poisoned or acked past peerReceived while the lock was released.
		c.closeLocked(ErrNotResumable, false)
		c.mu.Unlock()
		return ErrNotResumable
	}
	c.gen++
	gen := c.gen
	c.trimLocked(peerReceived)
	c.stream = stream
	if c.parked {
		c.parked = false
		if c.timer != nil {
			c.timer.Stop()
			c.timer = nil
		}
	}
	if c.parkHeld {
		c.parkHeld = false
		c.bud.unpark()
	}
	select {
	case <-c.broken:
		c.broken = make(chan struct{})
	default:
	}
	frames := appendOffsetFrame(nil, FrameStart, peerReceived)
	frames = appendDataFrames(frames, c.ring)
	if c.finSent {
		frames = append(frames, FrameFIN)
	}
	c.cond.Broadcast()
	c.mu.Unlock()

	go c.readLoop(stream, gen, true)
	if _, err := stream.Write(frames); err != nil {
		c.fail(gen)
		return err
	}
	return nil
}

func (c *Conn) readLoop(src io.Reader, gen uint64, needStart bool) {
	r := bufio.NewReaderSize(src, 32<<10)
	buf := make([]byte, MaxFrameData)
	var skip uint64
	for {
		f, err := ReadFrame(r, buf)
		if err != nil {
			if errors.Is(err, ErrBadFrame) || errors.Is(err, ErrFrameTooLarge) {
				c.fatal(gen, err)
				return
			}
			c.fail(gen)
			return
		}
		c.mu.Lock()
		if c.gen != gen || c.closed {
			c.mu.Unlock()
			return
		}
		if needStart {
			if f.Type != FrameStart || f.Offset > c.received {
				c.mu.Unlock()
				c.fatal(gen, ErrOffset)
				return
			}
			skip = c.received - f.Offset
			needStart = false
			c.mu.Unlock()
			continue
		}
		switch f.Type {
		case FrameData:
			data := f.Data
			if skip > 0 {
				drop := min(skip, uint64(len(data)))
				skip -= drop
				data = data[drop:]
			}
			if len(data) > 0 {
				c.rbuf = append(c.rbuf, data...)
				c.received += uint64(len(data))
				c.cond.Broadcast()
				if c.received-c.ackedSent >= uint64(c.opts.AckBytes) {
					select {
					case c.ackKick <- struct{}{}:
					default:
					}
				}
			}
			for len(c.rbuf) >= maxReadBuffer && c.gen == gen && !c.closed {
				c.cond.Wait()
			}
		case FrameAck:
			if f.Offset > c.written {
				c.mu.Unlock()
				c.fatal(gen, ErrOffset)
				return
			}
			c.trimLocked(f.Offset)
		case FrameFIN:
			c.peerFIN = true
			c.cond.Broadcast()
		case FrameClose:
			c.peerFIN, c.peerClosed = true, true
			c.cond.Broadcast()
		default:
			c.mu.Unlock()
			c.fatal(gen, ErrBadFrame)
			return
		}
		c.mu.Unlock()
	}
}

func (c *Conn) ackLoop() {
	t := time.NewTicker(c.opts.AckInterval)
	defer t.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-t.C:
		case <-c.ackKick:
		}
		c.writeMu.Lock()
		c.mu.Lock()
		if c.closed || c.parked || c.received == c.ackedSent {
			c.mu.Unlock()
			c.writeMu.Unlock()
			continue
		}
		recv, stream, gen := c.received, c.stream, c.gen
		c.ackedSent = recv
		c.mu.Unlock()
		_, err := stream.Write(appendOffsetFrame(nil, FrameAck, recv))
		c.writeMu.Unlock()
		if err != nil {
			c.fail(gen)
		}
	}
}

func (c *Conn) trimLocked(off uint64) {
	if off <= c.base {
		return
	}
	n := off - c.base
	if !c.resumable {
		c.base = off
		return
	}
	if n > uint64(len(c.ring)) {
		n = uint64(len(c.ring))
	}
	c.ring = c.ring[n:]
	c.base += n
	if len(c.ring) == 0 {
		c.ring = nil
	} else if cap(c.ring) > 2*c.opts.RingBytes {
		c.ring = append([]byte(nil), c.ring...)
	}
}

// poisonLocked makes the Conn non-resumable for good: the ring could not hold
// the unacked bytes, so a replay would lose data.
func (c *Conn) poisonLocked() {
	c.resumable = false
	c.ring = nil
	c.base = c.written
	c.bud.release(c.reserved)
	c.reserved = 0
}

// fail handles an error on the stream of generation gen: park, or close when
// resume is impossible or both sides finished cleanly.
func (c *Conn) fail(gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != gen || c.closed || c.parked {
		return
	}
	stream := c.stream
	if !c.resumable || c.peerClosed || (c.peerFIN && c.finSent) {
		c.closeLocked(io.ErrClosedPipe, true)
		return
	}
	if !c.bud.park() {
		c.closeLocked(ErrNotResumable, true)
		return
	}
	c.parkHeld = true
	c.parked = true
	_ = stream.Close()
	close(c.broken)
	c.timer = time.AfterFunc(c.opts.ParkTimeout, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.parked && c.gen == gen && !c.closed {
			c.closeLocked(ErrClosed, true)
		}
	})
	c.cond.Broadcast()
}

// fatal closes the Conn after a protocol violation by the peer.
func (c *Conn) fatal(gen uint64, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != gen || c.closed {
		return
	}
	c.closeLocked(err, true)
}

func (c *Conn) closeLocked(err error, closeStream bool) {
	c.closed = true
	c.closeErr = err
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	if c.parkHeld {
		c.parkHeld = false
		c.bud.unpark()
	}
	c.bud.release(c.reserved)
	c.reserved = 0
	c.resumable = false
	c.ring = nil
	close(c.done)
	if closeStream {
		_ = c.stream.Close()
	}
	c.cond.Broadcast()
}
