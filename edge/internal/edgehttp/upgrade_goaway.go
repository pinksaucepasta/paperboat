package edgehttp

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// At the end of a drain the edge closes every upgraded stream it still bridges cleanly instead of cutting it
// (a browser saw WebSocket close 1006): a WebSocket gets a close frame 1001 "going away" toward the browser
// (unmasked, server to client) and toward the machine (masked, client to server), each at a frame boundary;
// any other upgraded stream is closed. Prior art: cloudflared closes its streams after its 30 s grace period.

const (
	wsCloseGoingAway = 1001
	wsGoingAwayText  = "going away"
	// upgradeCloseWait is how long a stream that was sent its close frame may take to end on its own before
	// its carrier stream is closed.
	upgradeCloseWait = 2 * time.Second
)

type upgradeRegistry struct {
	mu      sync.Mutex
	bodies  map[*dataCarrierRouteUpgradeBody]struct{}
	changed chan struct{}
}

var upgradedStreams = &upgradeRegistry{bodies: map[*dataCarrierRouteUpgradeBody]struct{}{}, changed: make(chan struct{})}

func (r *upgradeRegistry) add(b *dataCarrierRouteUpgradeBody) {
	r.mu.Lock()
	r.bodies[b] = struct{}{}
	r.mu.Unlock()
}

func (r *upgradeRegistry) remove(b *dataCarrierRouteUpgradeBody) {
	r.mu.Lock()
	delete(r.bodies, b)
	close(r.changed)
	r.changed = make(chan struct{})
	r.mu.Unlock()
}

func (r *upgradeRegistry) snapshot() ([]*dataCarrierRouteUpgradeBody, <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	bodies := make([]*dataCarrierRouteUpgradeBody, 0, len(r.bodies))
	for b := range r.bodies {
		bodies = append(bodies, b)
	}
	return bodies, r.changed
}

// CloseUpgradedStreams closes every upgraded stream this process bridges, WebSockets with close 1001 on both
// sides, and waits until they ended or ctx is done. It returns how many were still open at the end.
func CloseUpgradedStreams(ctx context.Context) int {
	bodies, _ := upgradedStreams.snapshot()
	for _, b := range bodies {
		b.goAway()
	}
	for {
		open, changed := upgradedStreams.snapshot()
		if len(open) == 0 {
			return 0
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return len(open)
		}
	}
}

func newUpgradeBody(response *http.Response, b *dataCarrierRouteUpgradeBody) *dataCarrierRouteUpgradeBody {
	b.websocket = strings.EqualFold(strings.TrimSpace(response.Header.Get("Upgrade")), "websocket")
	b.closed = make(chan struct{})
	upgradedStreams.add(b)
	return b
}

// goAway starts the clean close of this stream.
func (b *dataCarrierRouteUpgradeBody) goAway() {
	if b.goingAway.Swap(true) {
		return
	}
	if b.websocket {
		b.writeMu.Lock()
		if b.toMachine.atBoundary() {
			b.sendCloseLocked()
		}
		b.writeMu.Unlock()
	}
	go func() {
		wait := upgradeCloseWait
		if !b.websocket {
			wait = 0
		}
		select {
		case <-b.closed:
		case <-time.After(wait):
			// The read side is blocked on the machine: closing the carrier stream unblocks it, and Read then
			// gives the browser its close frame.
			_ = b.stream.Close()
		}
	}()
}

// sendCloseLocked writes the masked close frame 1001 to the machine once; later browser bytes are dropped.
func (b *dataCarrierRouteUpgradeBody) sendCloseLocked() {
	if b.closeSent {
		return
	}
	b.closeSent = true
	_, _ = b.stream.Write(wsCloseFrame(true))
}

// wsCloseFrame is a close frame 1001 "going away", masked when it goes client to server.
func wsCloseFrame(masked bool) []byte {
	payload := make([]byte, 2+len(wsGoingAwayText))
	binary.BigEndian.PutUint16(payload, wsCloseGoingAway)
	copy(payload[2:], wsGoingAwayText)
	frame := []byte{0x88, byte(len(payload))}
	if !masked {
		return append(frame, payload...)
	}
	frame[1] |= 0x80
	var key [4]byte
	_, _ = rand.Read(key[:])
	frame = append(frame, key[:]...)
	for i, c := range payload {
		frame = append(frame, c^key[i%4])
	}
	return frame
}

// wsFrames follows WebSocket frame boundaries in one direction of a bridged stream.
type wsFrames struct {
	header    []byte
	remaining uint64
}

func (f *wsFrames) atBoundary() bool { return len(f.header) == 0 && f.remaining == 0 }

// wsHeaderSize is the full header size once enough of it is known, else 0.
func wsHeaderSize(h []byte) int {
	if len(h) < 2 {
		return 0
	}
	size := 2
	switch h[1] & 0x7f {
	case 126:
		size += 2
	case 127:
		size += 8
	}
	if h[1]&0x80 != 0 {
		size += 4
	}
	return size
}

func wsPayloadSize(h []byte) uint64 {
	switch n := h[1] & 0x7f; n {
	case 126:
		return uint64(binary.BigEndian.Uint16(h[2:4]))
	case 127:
		return binary.BigEndian.Uint64(h[2:10])
	default:
		return uint64(n)
	}
}

// feed consumes p and returns how many of its bytes reach the next frame boundary when stop is set (then the
// rest is not consumed), or len(p).
func (f *wsFrames) feed(p []byte, stop bool) int {
	used := 0
	for used < len(p) {
		if stop && f.atBoundary() {
			return used
		}
		if f.remaining > 0 {
			n := uint64(len(p) - used)
			if n > f.remaining {
				n = f.remaining
			}
			f.remaining -= n
			used += int(n)
			continue
		}
		f.header = append(f.header, p[used])
		used++
		if size := wsHeaderSize(f.header); size != 0 && len(f.header) == size {
			f.remaining = wsPayloadSize(f.header)
			f.header = f.header[:0]
		}
	}
	return used
}

// upgradeBodyState is the clean-close state of a dataCarrierRouteUpgradeBody.
type upgradeBodyState struct {
	websocket bool
	goingAway atomic.Bool
	closed    chan struct{}
	// writeMu guards toMachine and closeSent (Write and goAway).
	writeMu   sync.Mutex
	toMachine wsFrames
	closeSent bool
	// toBrowser and injected belong to the Read goroutine.
	toBrowser wsFrames
	injected  bool
}

func (b *dataCarrierRouteUpgradeBody) readUpgrade(payload []byte) (int, error) {
	if b.goingAway.Load() && b.websocket && b.toBrowser.atBoundary() {
		if b.injected {
			return 0, io.EOF
		}
		b.injected = true
		return copy(payload, wsCloseFrame(false)), nil
	}
	if b.goingAway.Load() && b.websocket {
		// Read no further than the frame in flight, so the close frame follows at its boundary.
		if len(b.toBrowser.header) != 0 {
			payload = payload[:min(len(payload), 1)]
		} else if b.toBrowser.remaining < uint64(len(payload)) {
			payload = payload[:b.toBrowser.remaining]
		}
	}
	n, err := b.reader.Read(payload)
	if b.websocket {
		b.toBrowser.feed(payload[:n], false)
		if err != nil && b.goingAway.Load() && b.toBrowser.atBoundary() && !b.injected {
			b.injected = true
			return n + copy(payload[n:], wsCloseFrame(false)), nil
		}
	}
	return n, err
}

func (b *dataCarrierRouteUpgradeBody) writeUpgrade(payload []byte) (int, error) {
	if !b.websocket {
		return b.stream.Write(payload)
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	if b.closeSent {
		return len(payload), nil
	}
	if !b.goingAway.Load() {
		n, err := b.stream.Write(payload)
		b.toMachine.feed(payload[:n], false)
		return n, err
	}
	probe := b.toMachine
	probe.header = append([]byte(nil), b.toMachine.header...)
	upTo := probe.feed(payload, true)
	n, err := b.stream.Write(payload[:upTo])
	b.toMachine.feed(payload[:n], false)
	if err != nil {
		return n, err
	}
	if b.toMachine.atBoundary() {
		b.sendCloseLocked()
	}
	return len(payload), nil
}
