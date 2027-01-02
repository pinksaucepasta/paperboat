//go:build !js

package browserterminal

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

// pbReader collects a terminal's output, so a check can wait for what it shows.
type pbReader struct {
	terminal *Terminal
	shown    chan []byte
	all      strings.Builder
}

func readPB(terminal *Terminal) *pbReader {
	r := &pbReader{terminal: terminal, shown: make(chan []byte, 256)}
	go func() {
		defer close(r.shown)
		for {
			buffer := make([]byte, 4096)
			n, err := terminal.Read(buffer)
			if n > 0 {
				r.shown <- buffer[:n]
			}
			if err != nil {
				return
			}
		}
	}()
	return r
}

func (r *pbReader) wait(t *testing.T, ctx context.Context, want string) {
	t.Helper()
	for !strings.Contains(r.all.String(), want) {
		select {
		case <-ctx.Done():
			t.Fatalf("the terminal never showed %q: %q", want, r.all.String())
		case data, ok := <-r.shown:
			if !ok {
				_, err := r.terminal.Wait()
				t.Fatalf("the terminal ended (%v) without %q: %q", err, want, r.all.String())
			}
			r.all.Write(data)
		}
	}
}

// wireEdge stands for the edge between pb and a machine in this process: it passes on what neither side lets it read.
type wireEdge struct {
	server     *httptest.Server
	machine    string // the machine's own listener
	cutShakes  atomic.Int32
	deaf       atomic.Bool // what pb sends is lost, as on a network that died
	mu         sync.Mutex
	admissions map[string]drainTicket // by ticket subprotocol
	browsers   map[*websocket.Conn]string
}

func newWireEdge(t *testing.T, ctx context.Context, m *drainMachine, identity server.BrowserTerminalIdentity) *wireEdge {
	t.Helper()
	broadcast, runtimeServer, httpServer, address := m.endpoint(t, identity)
	e := &wireEdge{machine: address, admissions: map[string]drainTicket{}, browsers: map[*websocket.Conn]string{}}
	broadcast.SetPublisher(func(_ context.Context, sessionID string) (io.WriteCloser, error) {
		read, write := io.Pipe()
		go e.output(ctx, sessionID, read)
		return write, nil
	})
	e.server = httptest.NewTLSServer(http.HandlerFunc(e.bridge))
	t.Cleanup(func() {
		e.hangUp()
		e.server.Close()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Close()
		_ = runtimeServer.Shutdown(shutdown)
	})
	return e
}

func (e *wireEdge) output(ctx context.Context, sessionID string, records io.ReadCloser) {
	defer records.Close()
	for {
		var header [4]byte
		if _, err := io.ReadFull(records, header[:]); err != nil {
			return
		}
		message := make([]byte, 1+binary.BigEndian.Uint32(header[:]))
		message[0] = 1
		if _, err := io.ReadFull(records, message[1:]); err != nil {
			return
		}
		e.mu.Lock()
		var to []*websocket.Conn
		for browser, session := range e.browsers {
			if session == sessionID {
				to = append(to, browser)
			}
		}
		e.mu.Unlock()
		for _, browser := range to {
			_ = browser.Write(ctx, websocket.MessageBinary, message)
		}
	}
}

func (e *wireEdge) bridge(w http.ResponseWriter, r *http.Request) {
	_, ticket, _ := strings.Cut(r.Header.Get("Sec-WebSocket-Protocol"), ",")
	e.mu.Lock()
	admission, ok := e.admissions[strings.TrimSpace(ticket)]
	delete(e.admissions, strings.TrimSpace(ticket))
	e.mu.Unlock()
	if !ok {
		http.Error(w, "no ticket", http.StatusUnauthorized)
		return
	}
	ctx := r.Context()
	machine, _, err := websocket.Dial(ctx, "ws://"+e.machine+"/v1/browser-terminal", &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + admission.Credential}}, Subprotocols: []string{websocketSubprotocol}, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		http.Error(w, "no machine", http.StatusBadGateway)
		return
	}
	defer machine.CloseNow()
	machine.SetReadLimit(websocketMessageMax)
	browser, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{websocketSubprotocol}, InsecureSkipVerify: true, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer browser.CloseNow()
	browser.SetReadLimit(websocketMessageMax)
	e.mu.Lock()
	e.browsers[browser] = admission.TerminalSessionID
	e.mu.Unlock()
	defer func() { e.mu.Lock(); delete(e.browsers, browser); e.mu.Unlock() }()
	cut := e.cutShakes.Add(-1) >= 0
	go func() {
		defer browser.CloseNow()
		for {
			_, record, err := machine.Read(ctx)
			if err != nil || browser.Write(ctx, websocket.MessageBinary, append([]byte{0}, record...)) != nil {
				return
			}
		}
	}()
	for {
		_, message, err := browser.Read(ctx)
		if err != nil || cut { // cut: the handshake began and gets no answer
			return
		}
		if !e.deaf.Load() && machine.Write(ctx, websocket.MessageBinary, message[1:]) != nil {
			return
		}
	}
}

// hangUp drops every connection as a lost network does.
func (e *wireEdge) hangUp() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for browser := range e.browsers {
		_ = browser.CloseNow()
	}
}

// TestPBJoinsASharedTerminal is pb's side with a real machine, on every system pb runs on: what a person sees when the
// connection is lost, at each point it can be.
func TestPBJoinsASharedTerminal(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	m := newDrainMachine(t, ctx, t.TempDir(), drainEdge{})
	// quiet hides a character from the echo of what is typed, so only the command's own output matches.
	quiet, pause, arguments := `\`, "sleep 1; ", []string{"-c", `while read -r line; do eval "$line"; done`}
	if runtime.GOOS == "windows" {
		quiet, pause, arguments = "^", "ping -n 2 127.0.0.1 >nul & ", []string{"/d", "/q"}
	}
	open := func(id string) {
		t.Helper()
		var err error
		m.created, err = m.sessions.Create(ctx, session.CreateRequest{ID: id, Name: id, Command: pty.Command{Path: m.shell, Args: arguments, CWD: m.root, Env: m.environment, Dimensions: pty.Dimensions{Columns: 80, Rows: 24}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	open("joined")
	edge := newWireEdge(t, ctx, m, m.terminalID)

	issued := 0
	joiner := func(e *wireEdge, role *string) *Joiner {
		return &Joiner{SessionID: m.created.ID, Origin: "https://console.example.test", Transport: e.server.Client().Transport,
			RoleNotice: func(viewOnly bool) string {
				return map[bool]string{true: "now watching", false: "now typing"}[viewOnly]
			},
			Ticket: func(_ context.Context, key string) (api.TerminalTicket, error) {
				secret := make([]byte, 32)
				_, _ = rand.Read(secret)
				ticket := terminalprotocol.BrowserTicketPrefix + base64.RawURLEncoding.EncodeToString(secret)
				issued++
				scope := map[string]string{"viewer": "terminal:view", "interactive": "terminal:control"}[*role]
				e.mu.Lock()
				e.admissions[ticket] = m.scopedTicket(t, issued, key, scope)
				e.mu.Unlock()
				root := accountRootKeyID(m.rootPublic)
				return api.TerminalTicket{StreamURL: "wss://" + e.server.Listener.Addr().String() + "/v1/browser-terminal", Subprotocols: []string{websocketSubprotocol, ticket},
					Role: *role, OwnerAccountID: drainAccount, MachineID: drainMachineID, RootKeyID: root, RootPublicKey: base64.RawURLEncoding.EncodeToString(m.rootPublic), RootFingerprint: root[4:]}, nil
			}}
	}
	role := "interactive"
	person := joiner(edge, &role)
	dial := func() (*Terminal, *pbReader) {
		t.Helper()
		terminal, err := person.Dial(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = terminal.Close() })
		return terminal, readPB(terminal)
	}
	say := func(terminal *Terminal, word string) {
		t.Helper()
		if _, err := terminal.Write([]byte("echo said-" + quiet + word + "\r")); err != nil {
			t.Fatal(err)
		}
	}
	// lose drops the connection and waits until pb knows.
	lose := func(terminal *Terminal) {
		t.Helper()
		edge.hangUp()
		if _, err := terminal.Wait(); !errors.Is(err, tunnel.ErrTransportLost) {
			t.Fatalf("a lost connection ended with %v", err)
		}
	}
	// shows waits for a notice on the screen as it is after it was drawn anew.
	shows := func(reader *pbReader, notice string) {
		t.Helper()
		reader.wait(t, ctx, "["+notice+"]")
		all := reader.all.String()
		if strings.Index(all, "["+notice+"]") < strings.LastIndex(all, "\x1bc") || !strings.HasPrefix(all, "\x1bc") {
			t.Fatalf("%q is not on the visible screen: %q", notice, all)
		}
	}

	edge.cutShakes.Store(1)
	if _, err := person.Dial(ctx); !errors.Is(err, tunnel.ErrTransportLost) || errors.As(err, new(Refusal)) {
		t.Fatalf("a connection lost in the handshake: %v", err)
	}
	terminal, seen := dial()
	say(terminal, "hello")
	seen.wait(t, ctx, "said-hello")
	// The output can arrive before the answer to the typing itself.
	for terminal.client.sent.Load() > terminal.client.answered.Load() {
		if ctx.Err() != nil {
			t.Fatal("the typing was never answered")
		}
		time.Sleep(5 * time.Millisecond)
	}

	lose(terminal)
	role = "viewer"
	terminal, seen = dial()
	shows(seen, "now watching")
	if all := seen.all.String(); strings.Contains(all, "What you typed") {
		t.Fatalf("typing that arrived is called lost: %q", all)
	}
	lose(terminal)
	role = "interactive"
	terminal, seen = dial()
	shows(seen, "now typing")

	say(terminal, "before")
	seen.wait(t, ctx, "said-before")
	// Output that was under way arrives after the lost typing: it is no answer to it.
	if _, err := terminal.Write([]byte(pause + "echo said-" + quiet + "later\r")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	edge.deaf.Store(true)
	say(terminal, "lost")
	seen.wait(t, ctx, "said-later")
	lose(terminal)
	edge.deaf.Store(false)
	terminal, seen = dial()
	shows(seen, inputUncertain)
	say(terminal, "after")
	seen.wait(t, ctx, "said-after")
	if strings.Contains(seen.all.String(), "said-lost") {
		t.Fatal("typing was sent again")
	}

	// Somebody between who shows the machine's identity but has not its key.
	_, other := mustKey(t)
	impostor := m.terminalID
	impostor.TLSCertificate = tls.Certificate{Certificate: m.terminalID.TLSCertificate.Certificate, PrivateKey: other}
	if _, err := joiner(newWireEdge(t, ctx, m, impostor), &role).Dial(ctx); !errors.Is(err, errOtherMachine) || errors.Is(err, tunnel.ErrTransportLost) {
		t.Fatalf("a machine without its key: %v", err)
	}

	if _, err := terminal.Write([]byte("exit 7\r")); err != nil {
		t.Fatal(err)
	}
	if code, err := terminal.Wait(); code != 7 || err != nil {
		t.Fatalf("the shell's end = %d, %v", code, err)
	}
}

func TestTypingDroppedWithItsConnectionIsKnown(t *testing.T) {
	q := newTerminalWriterQueue()
	if err := q.enqueue(terminalWrite{bytes: 1}); err != nil {
		t.Fatal(err)
	}
	q.close()
	if q.lostInput.Load() {
		t.Fatal("a resize is not typing")
	}
	q = newTerminalWriterQueue()
	if err := q.enqueue(terminalWrite{bytes: 1, input: true}); err != nil {
		t.Fatal(err)
	}
	q.close()
	if !q.lostInput.Load() {
		t.Fatal("dropped typing is not known")
	}
}
