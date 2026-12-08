package resume

import (
	"bytes"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

var testID = ID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}

func testOpts() Options {
	return Options{ParkTimeout: 5 * time.Second, AckBytes: 8 << 10, AckInterval: 20 * time.Millisecond}
}

func pair(t *testing.T, b *Budget, opts Options) (*Conn, *Conn) {
	t.Helper()
	x, y := net.Pipe()
	a, err := New(testID, x, nil, b, opts)
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(testID, y, nil, b, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(); _ = c.Close() })
	return a, c
}

func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timeout waiting for %s", what)
	}
}

// kill breaks the carrier under both Conns and reattaches them on a new pipe.
func kill(t *testing.T, a, b *Conn, killStream func(), seq uint64) {
	t.Helper()
	killStream()
	waitClosed(t, a.Broken(), "a broken")
	waitClosed(t, b.Broken(), "b broken")
	x, y := net.Pipe()
	ra, rb := a.Received(), b.Received()
	errs := make(chan error, 2)
	go func() { errs <- a.Reattach(x, rb, seq) }()
	go func() { errs <- b.Reattach(y, ra, seq) }()
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("reattach: %v", err)
		}
	}
}

func pattern(seed byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = seed + byte(i*7+i/251)
	}
	return out
}

func TestReplayBothDirectionsAcrossThreeKills(t *testing.T) {
	a, b := pair(t, nil, testOpts())
	const total = 3 << 20
	wantAB, wantBA := pattern(1, total), pattern(99, total)

	var wg sync.WaitGroup
	writer := func(c *Conn, data []byte) {
		defer wg.Done()
		for off := 0; off < len(data); {
			n := min(len(data)-off, 1+(off*13)%9000)
			if _, err := c.Write(data[off : off+n]); err != nil {
				t.Errorf("write: %v", err)
				return
			}
			off += n
			time.Sleep(200 * time.Microsecond) // keep writes running across the kills
		}
		if err := c.CloseWrite(); err != nil {
			t.Errorf("closewrite: %v", err)
		}
	}
	got := make([][]byte, 2)
	reader := func(i int, c *Conn) {
		defer wg.Done()
		data, err := io.ReadAll(c)
		if err != nil {
			t.Errorf("read: %v", err)
		}
		got[i] = data
	}
	wg.Add(4)
	go writer(a, wantAB)
	go writer(b, wantBA)
	go reader(0, b)
	go reader(1, a)

	for seq := uint64(1); seq <= 3; seq++ {
		time.Sleep(30 * time.Millisecond)
		a.mu.Lock()
		s := a.stream
		a.mu.Unlock()
		kill(t, a, b, func() { _ = s.Close() }, seq)
	}
	wg.Wait()
	if !bytes.Equal(got[0], wantAB) {
		t.Fatalf("a->b: got %d bytes, want %d", len(got[0]), len(wantAB))
	}
	if !bytes.Equal(got[1], wantBA) {
		t.Fatalf("b->a: got %d bytes, want %d", len(got[1]), len(wantBA))
	}
}

func TestPrebufferedBytesCountAsReceived(t *testing.T) {
	x, y := net.Pipe()
	var pre []byte
	pre = appendDataFrames(pre, []byte("hello "))
	a, err := New(testID, x, pre, nil, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	go func() { _, _ = y.Write(appendDataFrames(nil, []byte("world"))) }()
	buf := make([]byte, 11)
	if _, err := io.ReadFull(a, buf); err != nil || string(buf) != "hello world" {
		t.Fatalf("read %q %v", buf, err)
	}
	if a.Received() != 11 {
		t.Fatalf("received = %d", a.Received())
	}
	_ = y.Close()
}

func TestOverflowPoisonsAndReattachCloses(t *testing.T) {
	opts := testOpts()
	opts.RingBytes = 4 << 10
	budget := NewBudget(1<<20, 10)
	a, b := pair(t, budget, opts)
	go func() { _, _ = io.Copy(io.Discard, b) }()
	if _, err := a.Write(make([]byte, 8<<10)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if a.Resumable() {
		t.Fatal("overflowed conn still resumable")
	}
	if used, _ := budget.Usage(); used != int64(opts.RingBytes) {
		t.Fatalf("budget bytes after poison = %d, want only b's ring", used)
	}
	x, y := net.Pipe()
	defer x.Close()
	defer y.Close()
	if err := a.Reattach(x, 0, 1); !errors.Is(err, ErrNotResumable) {
		t.Fatalf("reattach poisoned = %v", err)
	}
	waitClosed(t, a.Done(), "poisoned conn closed")
}

func TestPoisonedStreamErrorClosesInsteadOfParking(t *testing.T) {
	opts := testOpts()
	opts.RingBytes = 1 << 10
	a, b := pair(t, nil, opts)
	go func() { _, _ = io.Copy(io.Discard, b) }()
	_, _ = a.Write(make([]byte, 2<<10))
	a.mu.Lock()
	s := a.stream
	a.mu.Unlock()
	_ = s.Close()
	waitClosed(t, a.Done(), "closed")
	if _, err := a.Write([]byte("x")); err == nil {
		t.Fatal("write after close succeeded")
	}
}

func TestParkTimeoutClosesAppSide(t *testing.T) {
	opts := testOpts()
	opts.ParkTimeout = 100 * time.Millisecond
	budget := NewBudget(1<<20, 10)
	a, _ := pair(t, budget, opts)
	a.mu.Lock()
	s := a.stream
	a.mu.Unlock()
	start := time.Now()
	_ = s.Close()
	waitClosed(t, a.Broken(), "broken")
	select {
	case <-a.Done():
		t.Fatal("closed before park timeout")
	default:
	}
	readErr := make(chan error, 1)
	go func() { _, err := a.Read(make([]byte, 1)); readErr <- err }()
	waitClosed(t, a.Done(), "park timeout")
	if time.Since(start) < opts.ParkTimeout {
		t.Fatalf("closed after %v", time.Since(start))
	}
	if err := <-readErr; err == nil || err == io.EOF {
		t.Fatalf("read after park timeout = %v", err)
	}
	if _, parked := budget.Usage(); parked > 1 { // the peer may still be parked
		t.Fatalf("parked slots leaked: %d", parked)
	}
}

func TestStaleAttachSeqRefused(t *testing.T) {
	a, b := pair(t, nil, testOpts())
	a.mu.Lock()
	s := a.stream
	a.mu.Unlock()
	kill(t, a, b, func() { _ = s.Close() }, 5)
	x, y := net.Pipe()
	defer x.Close()
	defer y.Close()
	for _, seq := range []uint64{5, 4, 0} {
		if err := a.Reattach(x, b.Received(), seq); !errors.Is(err, ErrStaleAttach) {
			t.Fatalf("seq %d: %v", seq, err)
		}
	}
	select {
	case <-a.Done():
		t.Fatal("stale attach closed the conn")
	default:
	}
	go func() { _, _ = a.Write([]byte("still alive")) }()
	buf := make([]byte, 11)
	if _, err := io.ReadFull(b, buf); err != nil || string(buf) != "still alive" {
		t.Fatalf("after stale attach: %q %v", buf, err)
	}
}

func TestOffsetOutsideWindowCloses(t *testing.T) {
	a, _ := pair(t, nil, testOpts())
	x, y := net.Pipe()
	defer x.Close()
	defer y.Close()
	if err := a.Reattach(x, 10, 1); !errors.Is(err, ErrOffset) {
		t.Fatalf("future offset: %v", err)
	}
	waitClosed(t, a.Done(), "closed")
}

func TestFINThenStreamErrorDoesNotPark(t *testing.T) {
	budget := NewBudget(1<<20, 10)
	a, b := pair(t, budget, testOpts())
	done := make(chan []byte, 2)
	go func() { d, _ := io.ReadAll(b); done <- d }()
	go func() { d, _ := io.ReadAll(a); done <- d }()
	_, _ = a.Write([]byte("bye"))
	_ = a.CloseWrite()
	_ = b.CloseWrite()
	<-done
	<-done
	a.mu.Lock()
	s := a.stream
	a.mu.Unlock()
	_ = s.Close()
	waitClosed(t, a.Done(), "a closed without park")
	waitClosed(t, b.Done(), "b closed without park")
	if _, parked := budget.Usage(); parked != 0 {
		t.Fatalf("parked = %d after clean FIN", parked)
	}
	if used, _ := budget.Usage(); used != 0 {
		t.Fatalf("budget bytes leaked: %d", used)
	}
}

func TestCloseIsTerminalForPeer(t *testing.T) {
	a, b := pair(t, nil, testOpts())
	_ = a.Close()
	if _, err := io.ReadAll(b); err != nil {
		t.Fatalf("peer read after close: %v", err)
	}
	waitClosed(t, b.Done(), "peer closed")
}

func TestBudgetExhaustionGivesPassthrough(t *testing.T) {
	opts := testOpts()
	budget := NewBudget(int64(DefaultRingBytes), 10) // room for one ring
	a, b := pair(t, budget, opts)
	if !a.Resumable() || b.Resumable() {
		t.Fatalf("resumable a=%v b=%v, want true/false", a.Resumable(), b.Resumable())
	}
	go func() { _, _ = a.Write([]byte("framed")) }()
	buf := make([]byte, 6)
	if _, err := io.ReadFull(b, buf); err != nil || string(buf) != "framed" {
		t.Fatalf("passthrough read %q %v", buf, err)
	}
	b.mu.Lock()
	s := b.stream
	b.mu.Unlock()
	_ = s.Close()
	waitClosed(t, b.Done(), "passthrough closes on stream error")

	parkBudget := NewBudget(1<<30, 0)
	c, _ := pair(t, parkBudget, opts)
	c.mu.Lock()
	s = c.stream
	c.mu.Unlock()
	_ = s.Close()
	waitClosed(t, c.Done(), "no parked slot closes")
}

func TestUnackedReportsRing(t *testing.T) {
	opts := testOpts()
	opts.AckInterval = time.Hour
	opts.AckBytes = 1 << 30
	a, b := pair(t, nil, opts)
	go func() { _, _ = io.Copy(io.Discard, b) }()
	_, _ = a.Write([]byte("abc"))
	from, data := a.Unacked()
	if from != 0 || string(data) != "abc" {
		t.Fatalf("unacked = %d %q", from, data)
	}
}

func TestNewRejectsZeroID(t *testing.T) {
	x, y := net.Pipe()
	defer x.Close()
	defer y.Close()
	if _, err := New(ID{}, x, nil, nil, Options{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("zero id: %v", err)
	}
}

func TestReadFrameRejectsOversizedAndZero(t *testing.T) {
	buf := make([]byte, MaxFrameData)
	if _, err := ReadFrame(bytes.NewReader([]byte{FrameData, 0, 1, 0, 0}), buf); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversized: %v", err)
	}
	if _, err := ReadFrame(bytes.NewReader([]byte{FrameData, 0, 0, 0, 0}), buf); !errors.Is(err, ErrBadFrame) {
		t.Fatalf("zero: %v", err)
	}
	if _, err := ReadFrame(bytes.NewReader([]byte{9}), buf); !errors.Is(err, ErrBadFrame) {
		t.Fatalf("unknown type: %v", err)
	}
	if _, err := ReadFrame(bytes.NewReader([]byte{FrameAck, 1}), buf); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated: %v", err)
	}
}

func FuzzReadFrame(f *testing.F) {
	f.Add(appendDataFrames(nil, []byte("hi")))
	f.Add(appendOffsetFrame(nil, FrameAck, 42))
	f.Add([]byte{FrameData, 0xff, 0xff, 0xff, 0xff})
	f.Add([]byte{FrameFIN, FrameClose, FrameStart})
	f.Fuzz(func(t *testing.T, in []byte) {
		buf := make([]byte, MaxFrameData)
		r := bytes.NewReader(in)
		for {
			fr, err := ReadFrame(r, buf)
			if err != nil {
				return
			}
			if len(fr.Data) > MaxFrameData || (fr.Type == FrameData && len(fr.Data) == 0) {
				t.Fatalf("bad frame accepted: type %d len %d", fr.Type, len(fr.Data))
			}
		}
	})
}
