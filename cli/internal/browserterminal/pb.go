//go:build !js

package browserterminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/terminalend"
)

const (
	// pbOutputLimit is how much received output waits for the local terminal before the connection stops taking more.
	pbOutputLimit = 1 << 20
	pbWriteChunk  = 32 << 10
	// pbLastOutputWait bounds the wait for output that is still on its way when the shell has exited.
	pbLastOutputWait = 2 * time.Second
	pbLeaveWait      = time.Second
)

// Refusal is why a shared terminal does not open or go on, in words for its person.
type Refusal string

func (r Refusal) Error() string { return string(r) }

const (
	errTerminalClosed = Refusal("The shared terminal has closed.")
	errTerminalLimit  = Refusal("The owner of this terminal's machine has reached the limit of open shared terminals. Try again later.")
	errOtherMachine   = Refusal("This is not the machine the terminal runs on: its identity did not verify, so nothing was sent.")
)

// What a person is told about their typing once the terminal is back.
const (
	inputNotSent   = "What you typed while disconnected was not sent."
	inputUncertain = "What you typed while disconnected may not have arrived."
)

// Joiner opens a terminal shared by email or with a code in pb: over the edge, encrypted to the machine, with the client
// the console uses. It may dial again after the connection was lost.
type Joiner struct {
	SessionID string
	Origin    string // the console's, which the ticket is bound to
	Transport http.RoundTripper
	// Ticket asks the server for a one-use ticket for the key of this attachment.
	Ticket func(ctx context.Context, keySHA256 string) (api.TerminalTicket, error)
	// RoleNotice words a role that changed since the terminal was last attached.
	RoleNotice func(viewOnly bool) string

	size atomic.Uint32 // of the local window, rows<<16 | columns; 0: not known
	mu   sync.Mutex
	last *Terminal // the latest that was attached
}

// attached makes t the latest attachment and returns what its person is told below the screen.
func (j *Joiner) attached(t *Terminal) string {
	j.mu.Lock()
	last := j.last
	j.last = t
	j.mu.Unlock()
	if last == nil || last == t {
		return ""
	}
	notice := ""
	if last.ViewOnly() != t.ViewOnly() && j.RoleNotice != nil {
		notice += "\r\n[" + j.RoleNotice(t.ViewOnly()) + "]"
	}
	if last.client.writes.lostInput.Load() {
		notice += "\r\n[" + inputNotSent + "]"
		// shortcut: output that was under way hides lost typing, until the machine says which input it took.
	} else if last.typed.Load() > max(last.shown.Load(), last.client.heard.Load()) {
		notice += "\r\n[" + inputUncertain + "]"
	}
	if notice != "" {
		notice += "\r\n"
	}
	return notice
}

func (j *Joiner) joined() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.last != nil
}

// Terminal is one attachment to the terminal; a tunnel.Conn.
type Terminal struct {
	client *client
	joiner *Joiner
	again  bool // the local terminal already shows an earlier screen

	typed, shown atomic.Int64 // unix nanos of the last input and the last output

	mu       sync.Mutex
	changed  *sync.Cond
	output   []byte // received, not read yet
	next     uint64 // the sequence after output
	fresh    uint64 // the sequence the last screen was taken at: what came before it needs no ack
	over     bool
	code     int
	err      error
	attached chan struct{}
	once     sync.Once
	done     chan struct{}
	stopped  chan struct{}
}

// Dial attaches; the terminal's screen is the first output. A failure that dialing again
// cannot mend is a tunnel.StopReconnect error.
func (j *Joiner) Dial(ctx context.Context) (*Terminal, error) {
	identity, err := newBrowserIdentity(time.Now())
	if err != nil {
		return nil, err
	}
	ticket, err := j.Ticket(ctx, identity.Fingerprint)
	if err != nil {
		zero(identity.PrivateKey)
		return nil, err
	}
	config, err := terminalConfig{URL: ticket.StreamURL, Subprotocols: ticket.Subprotocols, OwnerAccountID: ticket.OwnerAccountID, MachineID: ticket.MachineID,
		RootKeyID: ticket.RootKeyID, RootPublicKey: ticket.RootPublicKey, RootFingerprint: ticket.RootFingerprint, TerminalSessionID: j.SessionID, Role: ticket.Role}.validated()
	if err != nil {
		zero(identity.PrivateKey)
		return nil, fmt.Errorf("the server's answer for this terminal is not valid: %w", err)
	}
	t := &Terminal{joiner: j, again: j.joined(), attached: make(chan struct{}), done: make(chan struct{}), stopped: make(chan struct{})}
	t.changed = sync.NewCond(&t.mu)
	t.client = &client{identity: identity, config: config, writes: newTerminalWriterQueue(), page: noPage{}, event: t.event,
		dial: func(depth int) (*wsConn, error) { return openPBSocket(ctx, config, j.Origin, j.Transport, depth) }}
	go func() {
		defer close(t.stopped)
		t.client.run()
		t.finish(1, tunnel.ErrTransportLost)
	}()
	select {
	case <-t.attached:
	case <-t.done:
		if t.err == nil {
			return nil, tunnel.StopReconnect(errTerminalClosed)
		}
		if !errors.Is(t.err, tunnel.ErrTransportLost) {
			return nil, tunnel.StopReconnect(t.err)
		}
		return nil, t.err
	case <-ctx.Done():
		_ = t.Close()
		return nil, ctx.Err()
	}
	if size := j.size.Load(); size != 0 {
		_ = t.Resize(uint16(size>>16), uint16(size))
	}
	return t, nil
}

// ViewOnly is whether its person only watches; the machine takes no input from them either.
func (t *Terminal) ViewOnly() bool { return t.client.config.Role == "viewer" }

func (t *Terminal) event(kind string, values map[string]any) {
	switch kind {
	case "attached":
		screen, _ := values["screen"].([]byte)
		sequence, _ := strconv.ParseUint(values["screen_sequence"].(string), 10, 64)
		notice := t.joiner.attached(t)
		t.mu.Lock()
		t.output = nil // the screen shows it
		select {
		case <-t.attached:
			t.again = true
		default:
			close(t.attached)
		}
		if t.again {
			t.output = []byte("\x1bc") // drawn anew instead of below the screen before it
		}
		t.output = append(append(t.output, screen...), notice...)
		t.next, t.fresh = sequence, sequence
		t.changed.Broadcast()
		t.mu.Unlock()
	case "output":
		data, _ := values["data"].([]byte)
		next, _ := strconv.ParseUint(values["next_sequence"].(string), 10, 64)
		t.shown.Store(time.Now().UnixNano())
		t.mu.Lock()
		defer t.mu.Unlock()
		for len(t.output) >= pbOutputLimit && !t.over {
			t.changed.Wait()
		}
		t.output = append(t.output, data...)
		t.next = next
		t.changed.Broadcast()
	case "state":
		t.ended(values)
	}
}

// ended says what a connection's end means for the terminal: over for good, or lost and worth asking the server again.
func (t *Terminal) ended(values map[string]any) {
	lost := func(why string) { t.finish(1, fmt.Errorf("%s: %w", why, tunnel.ErrTransportLost)) }
	code, _ := values["code"].(string)
	switch values["state"] {
	case "connecting", "connected", "left":
		return
	case "closed":
		if exit, ok := values["exit_code"].(int); ok {
			final, _ := strconv.ParseUint(values["final_sequence"].(string), 10, 64)
			t.awaitOutput(final)
			t.finish(exit, nil)
			return
		}
		t.finish(1, errTerminalClosed)
		return
	}
	switch terminalend.Reason(code) {
	case terminalend.Limit:
		t.finish(1, errTerminalLimit)
	case terminalend.NoAccess, terminalend.Revoked:
		lost("access to the shared terminal changed")
	case terminalend.MachineUnavailable:
		lost("the machine of the shared terminal did not answer")
	default:
		if code == "machine_identity_unverified" && values["state"] == "denied" {
			t.finish(1, errOtherMachine)
			return
		}
		lost("the connection to the shared terminal was lost")
	}
}

// awaitOutput waits for the output before sequence final: it comes apart from the notice that the shell exited.
func (t *Terminal) awaitOutput(final uint64) {
	expired := false
	timer := time.AfterFunc(pbLastOutputWait, func() {
		t.mu.Lock()
		expired = true
		t.changed.Broadcast()
		t.mu.Unlock()
	})
	defer timer.Stop()
	t.mu.Lock()
	defer t.mu.Unlock()
	for t.next < final && !expired && !t.over {
		t.changed.Wait()
	}
}

func (t *Terminal) finish(code int, err error) {
	t.once.Do(func() {
		t.mu.Lock()
		t.over, t.code, t.err = true, code, err
		t.changed.Broadcast()
		t.mu.Unlock()
		close(t.done)
	})
}

func (t *Terminal) Read(p []byte) (int, error) {
	t.mu.Lock()
	for len(t.output) == 0 && !t.over {
		t.changed.Wait()
	}
	if len(t.output) == 0 {
		t.mu.Unlock()
		return 0, io.EOF
	}
	n := copy(p, t.output)
	t.output = t.output[n:]
	if len(t.output) == 0 {
		t.output = nil
	}
	var shown uint64
	if left := uint64(len(t.output)); left < t.next-t.fresh {
		shown = t.next - left
	}
	t.changed.Broadcast()
	t.mu.Unlock()
	if shown != 0 {
		_ = t.client.sendAck(shown) // a connection that ended needs none
	}
	return n, nil
}

func (t *Terminal) Write(p []byte) (int, error) {
	if t.ViewOnly() {
		return len(p), nil // typed just as the role changed: it stays here
	}
	sent := 0
	for sent < len(p) {
		chunk := p[sent:min(len(p), sent+pbWriteChunk)]
		err := t.client.sendInput(chunk)
		if err == nil {
			sent += len(chunk)
			t.typed.Store(time.Now().UnixNano())
			continue
		}
		if errors.Is(err, errWriteQueueFull) {
			select {
			case <-t.client.writes.room:
				continue
			case <-t.done:
			}
		}
		if sent == 0 {
			return 0, tunnel.ErrInputNotSent
		}
		return sent, tunnel.ErrTransportLost
	}
	return sent, nil
}

func (t *Terminal) Resize(rows, cols uint16) error {
	t.joiner.size.Store(uint32(rows)<<16 | uint32(cols))
	if t.ViewOnly() {
		return nil
	}
	err := t.client.sendResize(cols, rows)
	if errors.Is(err, net.ErrClosed) {
		return nil // the next attachment starts with it
	}
	return err
}

func (t *Terminal) Wait() (int, error) {
	<-t.done
	return t.code, t.err
}

func (t *Terminal) Close() error {
	t.client.leave()
	select {
	case <-t.stopped:
	case <-time.After(pbLeaveWait):
	}
	t.finish(1, tunnel.ErrTransportLost)
	return nil
}

// noPage: pb asks its connection for the terminal alone.
type noPage struct{}

func (noPage) deliverFileResponse(protocol.Frame) bool             { return false }
func (noPage) deliverCallResponse(protocol.Frame) bool             { return false }
func (noPage) deliverUploadEvent(protocol.Frame) bool              { return false }
func (noPage) takeMachineFrame(protocol.TerminalOutputFrame) error { return nil }
func (noPage) replayContinues() bool                               { return false }
func (noPage) replayOffset(start uint64) uint64                    { return start }
func (noPage) closeFileRequests()                                  {}

// pbSocket is pb's WebSocket.
type pbSocket struct {
	conn   *websocket.Conn
	closed atomic.Bool
}

func openPBSocket(ctx context.Context, config terminalConfig, origin string, transport http.RoundTripper, depth int) (*wsConn, error) {
	ws, err := newWSConn(config.Subprotocols, depth)
	if err != nil {
		return nil, err
	}
	dialCtx, cancel := context.WithTimeout(ctx, attachSetupTimeout)
	defer cancel()
	conn, _, err := websocket.Dial(dialCtx, config.URL, &websocket.DialOptions{
		HTTPClient:      &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		HTTPHeader:      http.Header{"Origin": {origin}},
		Subprotocols:    config.Subprotocols,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(websocketMessageMax)
	ws.socket, ws.waits = &pbSocket{conn: conn}, true
	ws.open()
	go func() {
		defer conn.CloseNow()
		for {
			kind, message, err := conn.Read(context.Background())
			if err != nil {
				var closed websocket.CloseError
				if errors.As(err, &closed) {
					ws.finish(closeFailure(int(closed.Code), closed.Reason, true))
				} else {
					ws.finish(io.EOF)
				}
				return
			}
			if kind != websocket.MessageBinary || len(message) == 0 {
				ws.fail(errors.New("terminal transport must use binary WebSocket messages"))
				return
			}
			ws.receive(message[0], len(message), func(data []byte) bool { return copy(data, message[1:]) == len(data) })
		}
	}()
	return ws, nil
}

func (s *pbSocket) state() socketState {
	if s.closed.Load() {
		return socketClosing
	}
	return socketOpen
}

func (s *pbSocket) protocol() string { return s.conn.Subprotocol() }
func (s *pbSocket) buffered() int    { return 0 } // send waits for the network itself
func (s *pbSocket) release()         {}

func (s *pbSocket) send(message []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), websocketWriteWait)
	defer cancel()
	return s.conn.Write(ctx, websocket.MessageBinary, message)
}

func (s *pbSocket) close(code int, reason string) {
	if !s.closed.Swap(true) {
		go func() { _ = s.conn.Close(websocket.StatusCode(code), reason) }() // it waits for the edge's answer
	}
}
