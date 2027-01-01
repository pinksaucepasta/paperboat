//go:build linux

package appcore

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

// A device terminal is one attachment to a durable session on a machine. The session lives on the machine; this
// attachment reconnects after network changes and app backgrounding with the host's resume secret first (no new grant),
// then with a fresh descriptor, replaying only the output it missed — the same order as `pb terminal`
// (cli/cmd/pb/connect_run.go).
type terminal struct {
	core        *Core
	handle      string
	machineID   string
	machineName string
	sessionID   string
	sessionName string
	generation  uint64

	ctx    context.Context
	cancel context.CancelFunc
	kick   chan struct{} // reconnect now (network back, app foregrounded, user tapped)
	moved  atomic.Bool   // the kick is for a changed network
	wrote  chan struct{} // wakes the writer: input or a new size waits to go out

	stateMu     sync.Mutex // orders a link's "attached" with a drop's "reconnecting"
	redialMu    sync.Mutex // guards the two below, and a kick's Redial against the supervisor starting to dial
	redialing   bool       // the supervisor is dialing a new link
	redialAgain bool       // a kick came while it was: the link it makes may be on the old network

	mu           sync.Mutex
	conn         tunnel.Conn
	info         resolver.ConnectInfo
	cols         uint16
	rows         uint16
	lastSeq      atomic.Int64
	ended        bool
	queue        *resolver.TerminalInputQueue
	pending      []byte // input typed while no connection was attached
	pendingAt    time.Time
	unsentAt     time.Time // when keys typed during a gap were last dropped
	attached     bool      // a connection was linked before
	linked       bool      // conn has a current link: the writer may send to it
	sentCols     uint16    // the size the current link was last given
	sentRows     uint16
	wantFit      bool   // the person asked for this window's size: the next flush tells the host it is the active window
	visible      bool   // the terminal is on this phone's screen
	sentVisible  bool   // the current link was told
	epoch        uint64 // counts drops: a link made before the latest one is not current
	attachmentID string // InputAttachmentID, stable across redials so the host never runs input twice
	// closedBy is why the core closed this attachment (a workspace switch), shown on its final "closed" state.
	closedBy  atomic.Pointer[string]
	history   outputHistory
	shown     string // the state the app was last given, and its path when attached (refreshPath)
	shownPath string
}

const (
	resumeBudget     = 10 * time.Second // the host keeps a detached attachment resumable for about this long
	reconnectMaxWait = 30 * time.Second
	terminalReadSize = 32 << 10
	maxPendingInput  = 64 << 10
	pendingInputAge  = 3 * time.Second
	unsentShown      = 6 * time.Second
	unsentMessage    = "The last keys you typed were not sent. Check the screen before typing again."
	pathCheckEvery   = 2 * time.Second
)

// carrierOf is Core.carrier; tests replace it, as the engine's paths need a live peer network.
var carrierOf = (*Core).carrier

func (c *Core) terminalSessions(a arguments) (any, error) {
	machineID := a.str("machineId")
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	client, scope, err := c.scopedClient(s)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.lifetime, 30*time.Second)
	defer cancel()
	sessions, err := client.ListUserMachineTerminalSessions(ctx, machineID)
	if err != nil {
		return nil, apiFailure("Paperboat could not list this machine's terminals", err)
	}
	if err := c.stillCurrent(s, scope); err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(sessions))
	for _, session := range sessions {
		if session.State == "ended" || session.State == "closed" {
			continue
		}
		out = append(out, map[string]any{"id": session.ID, "name": session.Name, "named": session.Named, "createdAt": session.CreatedAt.UTC().Format(time.RFC3339)})
	}
	return map[string]any{"sessions": out}, nil
}

func (c *Core) terminalOpen(a arguments) (any, error) {
	machineID, sessionID, name := a.str("machineId"), a.str("sessionId"), a.str("name")
	if machineID == "" {
		return nil, failure("invalid_request", "Choose a machine first.", nil)
	}
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	client, scope, err := c.scopedClient(s)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.lifetime, time.Duration(config.DefaultReadyTimeoutSeconds)*time.Second)
	defer cancel()
	machine, err := client.GetUserMachine(ctx, machineID)
	if err != nil {
		return nil, apiFailure("Paperboat could not find this machine", err)
	}
	if machine.PolicyOff("terminal") {
		return nil, failure("forbidden", "Your access rules do not allow terminals on "+machine.Alias+". Ask the workspace owner or an admin.", nil)
	}
	named := false
	if sessionID == "" {
		// A device is not a machine, so the create-and-connect shortcut (which names the source machine) does not
		// apply; create the session, then ask for its descriptor (resolver.connect with a session id).
		created, err := client.CreateUserMachineTerminalSession(ctx, machineID, name, uuid.NewString())
		if err != nil {
			return nil, apiFailure("Paperboat could not start a terminal on "+machine.Alias, err)
		}
		sessionID, name, named = created.ID, created.Name, created.Named
	}
	t := &terminal{core: c, handle: "t_" + uuid.NewString(), machineID: machine.ID, machineName: machine.Alias, sessionID: sessionID, sessionName: name, generation: uint64(max(machine.InstallationGeneration, 0)), kick: make(chan struct{}, 1), wrote: make(chan struct{}, 1), cols: 80, rows: 24, queue: resolver.NewTerminalInputQueue(256)}
	t.ctx, t.cancel = context.WithCancel(c.lifetime)
	c.mu.Lock()
	if c.session != s { // signed out while the terminal was being created
		c.mu.Unlock()
		t.cancel()
		return nil, failure("signed_out", "This phone signed out. Sign in again.", nil)
	}
	// A switch closes the terminals it finds after it changes the selection; one registered under the old selection
	// after that would be missed and keep running there. The session stays on the machine, listed in its workspace.
	if _, now := s.selected(); now != scope {
		c.mu.Unlock()
		t.cancel()
		return nil, failure("conflict", "The workspace changed while the terminal was opening. Open it again.", nil)
	}
	c.terminals[t.handle] = t
	c.mu.Unlock()
	go t.run(s)
	return map[string]any{"handle": t.handle, "sessionId": sessionID, "sessionName": name, "named": named, "platform": machine.Platform}, nil
}

func (c *Core) withTerminal(handle string, do func(*terminal) error) error {
	c.mu.Lock()
	t := c.terminals[handle]
	c.mu.Unlock()
	if t == nil {
		return failure("closed", "This terminal is closed. Open it again from the machine.", nil)
	}
	return do(t)
}

// TerminalWrite queues typed input for the terminal's writer, never sending on the caller's (UI) thread: a send can
// wait for the input queue's acks or for the supervisor's next link. Keys typed during a short reconnect are sent if
// the same session resumes within pendingInputAge; a fresh attach or a later one drops them (the prompt they were
// typed at may be gone). Its errors are encoded like Call's: Kotlin shows them as the core's sentences.
func (c *Core) TerminalWrite(handle string, data []byte) error {
	err := c.withTerminal(handle, func(t *terminal) error {
		t.mu.Lock()
		defer t.mu.Unlock()
		// One paste of any size goes to a live link; input piling up behind a slow or lost one is bounded.
		if len(t.pending)+len(data) > maxPendingInput && (len(t.pending) > 0 || !t.linked) {
			return failure("reconnecting", "The terminal is reconnecting; type again in a moment.", nil)
		}
		if len(t.pending) == 0 {
			t.pendingAt = time.Now()
		}
		t.pending = append(t.pending, data...)
		t.wake()
		return nil
	})
	if err != nil {
		return c.encode("terminal", err)
	}
	return nil
}

// TerminalResize records the view's grid; the writer gives it to the current link and link to each new one.
func (c *Core) TerminalResize(handle string, cols, rows int) error {
	if cols < 2 || rows < 2 || cols > 1000 || rows > 1000 {
		return nil
	}
	return c.withTerminal(handle, func(t *terminal) error {
		t.mu.Lock()
		t.cols, t.rows = uint16(cols), uint16(rows)
		t.mu.Unlock()
		t.wake()
		return nil
	})
}

// TerminalFit asks the host to size the terminal to this view: another window (the console in a browser) may hold the
// size, and the host gives it to the window that was last active. Typing does the same without this call.
func (c *Core) TerminalFit(handle string) error {
	return c.withTerminal(handle, func(t *terminal) error {
		t.mu.Lock()
		t.wantFit = true
		t.mu.Unlock()
		t.wake()
		return nil
	})
}

// TerminalVisible says whether the terminal is on the phone's screen: the machine calls nobody to one they look at.
func (c *Core) TerminalVisible(handle string, visible bool) error {
	return c.withTerminal(handle, func(t *terminal) error {
		t.mu.Lock()
		t.visible, t.sentVisible = visible, false
		t.mu.Unlock()
		t.wake()
		return nil
	})
}

// TerminalReconnectAll is called when the network comes back or the app returns to the foreground.
func (c *Core) TerminalReconnectAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.terminals {
		t.moved.Store(true)
		t.reconnectNow()
	}
}

func (c *Core) terminalClose(a arguments) (any, error) {
	c.mu.Lock()
	t := c.terminals[a.str("handle")]
	delete(c.terminals, a.str("handle"))
	c.mu.Unlock()
	if t != nil {
		t.stop()
	}
	return nil, nil
}

// terminalEnd ends the session on the machine (the shell exits), then detaches.
func (c *Core) terminalEnd(a arguments) (any, error) {
	handle := a.str("handle")
	var machineID, sessionID string
	if err := c.withTerminal(handle, func(t *terminal) error { machineID, sessionID = t.machineID, t.sessionID; return nil }); err != nil {
		return nil, err
	}
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	client, err := c.client(s)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.lifetime, 30*time.Second)
	defer cancel()
	if _, err := client.CloseUserMachineTerminalSession(ctx, machineID, sessionID); err != nil {
		return nil, apiFailure("Paperboat could not end this terminal", err)
	}
	return c.terminalClose(a)
}

// closeAllTerminals detaches every terminal (the sessions keep running on their machines). A message is shown on each
// one's final "closed" state; sign-out passes none.
func (c *Core) closeAllTerminals(message string) {
	c.mu.Lock()
	terminals := c.terminals
	c.terminals = map[string]*terminal{}
	c.mu.Unlock()
	for _, t := range terminals {
		if message != "" {
			t.closedBy.Store(&message)
		}
		t.stop()
	}
}

func (t *terminal) reconnectNow() {
	select {
	case t.kick <- struct{}{}:
	default:
	}
}

func (t *terminal) stop() {
	t.cancel()
	t.mu.Lock()
	conn := t.conn
	t.conn = nil
	t.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (t *terminal) state(state, message string) {
	t.mu.Lock()
	if state == "attached" && time.Since(t.unsentAt) < unsentShown {
		message = unsentMessage
	}
	t.mu.Unlock()
	fields := map[string]any{"handle": t.handle, "state": state}
	if message != "" {
		fields["message"] = message
	}
	path := ""
	if state == "attached" {
		if path = carrierOf(t.core, t.machineID); path != "" {
			fields["path"] = path
		}
	}
	t.mu.Lock()
	t.shown, t.shownPath = state, path
	t.mu.Unlock()
	t.core.emit("terminal", fields)
}

// refreshPath shows a new carrier under a live link. The engine starts every peer on the relay and moves the same
// flow to a direct path once its probes get through, seconds after the attach, so the path read at the attach stayed "Via relay" until the next reconnect.
func (t *terminal) refreshPath() {
	if t.core.background.Load() {
		return // nothing is on screen; the app is told on its return, by the next tick
	}
	t.whileLinked(func() {
		t.mu.Lock()
		shown, path := t.shown, t.shownPath
		t.mu.Unlock()
		if shown == "attached" && carrierOf(t.core, t.machineID) != path {
			t.state("attached", "")
		}
	})
}

// run attaches, pumps output to the native terminal and reattaches until the session ends or the user closes it.
// Each attachment runs under the reconnect supervisor desktop pb uses (supervised); run itself only starts over once
// the supervisor gives up, with a backoff that never ends, and after a refusal waits for the user's Reconnect.
func (t *terminal) run(s *session) {
	defer func() {
		if message := t.closedBy.Load(); message != nil && t.ctx.Err() != nil {
			t.state("closed", *message)
		}
	}()
	go t.writeLoop()
	t.state("connecting", "")
	first := true
	delay := time.Second
	for t.ctx.Err() == nil {
		raw, resumed, err := t.attach(t.ctx, s, first)
		if err != nil {
			if t.ctx.Err() != nil {
				return
			}
			if refused(err) {
				// No automatic retry can help; the user's Reconnect tries again (the loop must still be here for it).
				t.state("failed", t.core.shown("terminal", err).text())
				select {
				case <-t.ctx.Done():
					return
				case <-t.kick:
					t.moved.Store(false)
					t.state("reconnecting", "")
					continue
				}
			}
			t.state("reconnecting", t.core.shown("terminal", reconnectError(err)).text())
			if !t.wait(delay) {
				return
			}
			delay = min(2*delay, reconnectMaxWait)
			continue
		}
		first, delay = false, time.Second
		t.core.succeeded("terminal")
		epoch := t.currentEpoch()
		conn := t.supervised(s, raw)
		t.link(conn, resumed, epoch) // unless the supervisor dropped the link already
		ended, code := t.pump(conn)
		if ended {
			t.mu.Lock()
			t.ended = true
			t.mu.Unlock()
			t.state("ended", "The session ended (exit "+strconv.Itoa(code)+").")
			return
		}
		if t.ctx.Err() != nil {
			if t.closedBy.Load() == nil {
				t.state("closed", "")
			}
			return
		}
		t.dropped("The connection dropped.")
	}
}

// refused is an attach failure no retry can change.
func refused(err error) bool {
	var u *userError
	return errors.As(err, &u) && (u.code == "forbidden" || u.code == "not_found" || u.code == "signed_out")
}

// supervised puts an attachment under the reconnect supervisor of desktop pb (tunnel.ReconnectingConn, as
// cli/cmd/pb/connect_run.go does): a lost link is redialed at once (resume secret first, output from the cursor,
// input once by attachment id), a silent one is kept while a fresh one is probed, and a clean end of a link still
// silent is a lost link, not the session's end. Its states are the terminal's. After a refusal, or with its budget
// spent, it ends with the transport lost and run starts over.
func (t *terminal) supervised(s *session, raw tunnel.Conn) *tunnel.ReconnectingConn {
	return t.supervisedBy(raw, func(ctx context.Context) (tunnel.Conn, bool, error) {
		next, resumed, err := t.attach(ctx, s, false)
		if err == nil || !refused(err) {
			return next, resumed, err
		}
		var u *userError
		if errors.As(err, &u) && u.code != "signed_out" {
			// Like desktop pb (cmd/pb/terminal_sharing_command.go reconnectResolveError): a 403 or 404 ends the
			// terminal even while its link is silent, instead of after the transport gives up on it.
			return nil, false, tunnel.Revoked(err)
		}
		return nil, false, tunnel.StopReconnect(err)
	})
}

// described passes on what the session shows, live: its tab is named after it.
func (t *terminal) described(d terminaldetails.Session) {
	t.core.emit("terminal.details", map[string]any{"handle": t.handle, "title": d.Title, "folder": firstNonEmpty(d.CurrentDirectory, d.StartedIn), "running": d.ForegroundProcess, "status": d.Status})
}

// supervisedBy is supervised with its reattach given: the next link, whether the same attachment resumed, or why not.
func (t *terminal) supervisedBy(raw tunnel.Conn, reattach func(context.Context) (tunnel.Conn, bool, error)) *tunnel.ReconnectingConn {
	var supervisor atomic.Pointer[tunnel.ReconnectingConn]
	var resumed atomic.Bool
	t.redialMu.Lock()
	t.redialing, t.redialAgain = false, false
	t.redialMu.Unlock()
	reconnect := func(ctx context.Context) (tunnel.Conn, error) {
		next, wasResumed, err := reattach(ctx)
		if err != nil {
			return nil, err
		}
		resumed.Store(wasResumed)
		return next, nil
	}
	observe := func(event tunnel.ReconnectEvent) {
		conn := supervisor.Load()
		switch event {
		case tunnel.ReconnectStarted:
			t.redialMu.Lock()
			t.redialing = true
			t.redialMu.Unlock()
			message := ""
			if conn != nil && conn.ReconnectReason() == "the connection to the machine was lost" {
				message = "The connection dropped."
			}
			t.dropped(message)
		case tunnel.ReconnectStalled:
			// The link is called silent StallAfter after the machine was last heard; the app counts up from then.
			t.whileLinked(func() {
				t.mu.Lock()
				t.shown = "reconnecting"
				t.mu.Unlock()
				t.core.emit("terminal", map[string]any{"handle": t.handle, "state": "reconnecting", "message": "No reply from " +
					t.machineName + ".", "lastContact": time.Now().Add(-terminalprotocol.StallAfter).UnixMilli()})
			})
		case tunnel.ReconnectResumed:
			t.whileLinked(func() { t.state("attached", "") })
		case tunnel.ReconnectRecovered:
			if conn != nil {
				t.core.succeeded("terminal")
				t.link(conn, resumed.Load(), t.currentEpoch())
				t.redialMu.Lock()
				again := t.redialAgain
				t.redialing, t.redialAgain = false, false
				t.redialMu.Unlock()
				if again {
					go conn.Redial("network_changed") // the network moved while this link was being dialed, maybe on the old one
				}
			}
		}
	}
	conn := tunnel.NewObservedReconnectingConn(t.ctx, raw, tunnel.ReattachAttempts(1), time.Second, reconnect, nil, nil,
		tunnel.TelemetryContext{MachineID: t.machineID}, tunnel.WithReconnectObserver(observe), tunnel.WithDescription(t.described))
	supervisor.Store(conn)
	return conn
}

func (t *terminal) wait(delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-t.ctx.Done():
		return false
	case <-t.kick:
		t.moved.Store(false)
		return true
	case <-timer.C:
		return true
	}
}

// pump copies output until the supervised stream ends; ended reports that the session itself finished.
func (t *terminal) pump(conn *tunnel.ReconnectingConn) (ended bool, code int) {
	buf := make([]byte, terminalReadSize)
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		paths := time.NewTicker(pathCheckEvery)
		defer paths.Stop()
		for {
			select {
			case <-paths.C:
				t.refreshPath()
			case <-t.kick:
				// The network changed under a live stream, or the user asked: redial now instead of waiting for the
				// old path to time out. The supervisor knows it closed the link itself, so this is never an exit.
				// While it is dialing there is no link to close; it redials again once that dial is done. Held across
				// Redial, the lock keeps the supervisor from starting a dial unseen in between.
				t.redialMu.Lock()
				why := "asked"
				if t.moved.Swap(false) {
					why = "network_changed"
				}
				if t.redialing || !conn.Redial(why) {
					t.redialAgain = true
				}
				t.redialMu.Unlock()
			case <-t.ctx.Done():
				_ = conn.Close()
				return
			case <-done:
				return
			}
		}
	}()
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			t.history.deliver(append([]byte(nil), buf[:n]...), t.show, t.replace)
		}
		if err != nil {
			break
		}
	}
	close(done)
	<-stopped // a path refresh still running must not show "attached" after the terminal ended
	t.mu.Lock()
	if t.conn == tunnel.Conn(conn) {
		t.conn, t.linked = nil, false
	}
	t.mu.Unlock()
	code, waitErr := conn.Wait()
	_ = conn.Close()
	if t.ctx.Err() != nil || errors.Is(waitErr, tunnel.ErrTransportLost) {
		return false, 0
	}
	return waitErr == nil, code
}

// attach dials the session: first a resume with the held secret, then a fresh descriptor. resumed says which.
func (t *terminal) attach(ctx context.Context, s *session, first bool) (conn tunnel.Conn, resumed bool, err error) {
	t.mu.Lock()
	previous := t.info
	t.mu.Unlock()
	if !first && previous.Terminal != nil && previous.Terminal.Auth.ResourceID != "" && len(previous.Terminal.ResumeSecret) > 0 {
		target := *previous.Terminal
		target.Resume, target.Auth.Token = true, ""
		t.prepare(&target, false)
		resumeInfo := previous
		resumeInfo.Terminal = &target
		resumeCtx, cancel := context.WithTimeout(ctx, resumeBudget)
		conn, err := s.tunnel.Dial(resumeCtx, resumeInfo)
		cancel()
		if err == nil {
			t.remember(resumeInfo)
			return conn, true, nil
		}
	}
	client, err := t.core.client(s)
	if err != nil {
		return nil, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(config.DefaultReadyTimeoutSeconds)*time.Second)
	defer cancel()
	cfg := &config.Config{ServerURL: t.core.issuer}
	cfg.Connect.ReadyTimeoutSeconds, cfg.Connect.PollIntervalSeconds = config.DefaultReadyTimeoutSeconds, config.DefaultPollIntervalSeconds
	request := resolver.ConnectRequest{Machine: t.machineID, TerminalSessionID: t.sessionID}
	if t.generation > 0 {
		request.ResolvedMachine = &resolver.ResolvedMachine{ID: t.machineID, Name: t.machineName, State: "online", Generation: t.generation}
	}
	info, err := resolver.NewAPIResolver(client, cfg).Resolve(ctx, request)
	if err != nil {
		return nil, false, apiFailure("Paperboat could not reach the terminal on "+t.machineName, err)
	}
	if info.Terminal == nil {
		return nil, false, failure("server", "Paperboat did not return a terminal for "+t.machineName+". Try again.", nil)
	}
	t.prepare(info.Terminal, first)
	if first {
		t.reset()
	}
	conn, err = s.tunnel.Dial(ctx, info)
	if err != nil {
		return nil, false, unreachable(s, t.machineID, t.machineName, "It retries when the network is back.", err)
	}
	t.remember(info)
	return conn, false, nil
}

// remember keeps the descriptor of the attachment that connected, for the next resume.
func (t *terminal) remember(info resolver.ConnectInfo) {
	t.mu.Lock()
	t.info = info
	t.mu.Unlock()
}

// link makes conn the terminal's link and shows it attached, unless the link was dropped after epoch was read (a late
// link must not override a newer drop). Keys typed during a short reconnect are kept if the same session resumed
// within pendingInputAge; a fresh attach after a drop drops them. The very first attach is where they were typed for.
func (t *terminal) link(conn tunnel.Conn, resumed bool, epoch uint64) {
	t.stateMu.Lock()
	defer t.stateMu.Unlock()
	t.mu.Lock()
	if t.epoch != epoch {
		t.mu.Unlock()
		return
	}
	if t.attached && !resumed || time.Since(t.pendingAt) > pendingInputAge {
		if len(t.pending) > 0 {
			t.unsentAt = time.Now()
			time.AfterFunc(unsentShown, func() {
				t.whileLinked(func() { t.state("attached", "") })
			})
		}
		t.pending = nil
	}
	t.attached = true
	t.conn, t.linked = conn, true
	t.sentCols, t.sentRows, t.sentVisible = 0, 0, false
	t.mu.Unlock()
	t.wake()
	t.state("attached", "")
	if pager, ok := conn.(historyPager); ok {
		go t.history.load(t.ctx, pager, t.replace)
	}
}

func (t *terminal) show(data []byte)    { t.core.platform.TerminalOutput(t.handle, data) }
func (t *terminal) replace(data []byte) { t.core.platform.TerminalHistory(t.handle, data) }

// reset starts the app's terminal over; its history is loaded again.
func (t *terminal) reset() {
	t.history.reset()
	t.core.platform.TerminalReset(t.handle)
}

// dropped marks the link lost: input waits for the next one, and a link made before now is not linked any more.
func (t *terminal) dropped(message string) {
	t.stateMu.Lock()
	defer t.stateMu.Unlock()
	t.mu.Lock()
	t.epoch++
	t.linked = false
	t.mu.Unlock()
	t.state("reconnecting", message)
}

// whileLinked shows a link-state change (reported on its own goroutine) only while the link is the terminal's, in
// order with links and drops: a stall cleared after a drop must not show attached.
func (t *terminal) whileLinked(show func()) {
	t.stateMu.Lock()
	defer t.stateMu.Unlock()
	t.mu.Lock()
	linked := t.linked
	t.mu.Unlock()
	if linked {
		show()
	}
}

func (t *terminal) currentEpoch() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.epoch
}

func (t *terminal) wake() {
	select {
	case t.wrote <- struct{}{}:
	default:
	}
}

// writeLoop sends input and size changes in order, off the callers' threads, until the terminal is closed.
func (t *terminal) writeLoop() {
	for {
		select {
		case <-t.ctx.Done():
			return
		case <-t.wrote:
			t.flush()
		}
	}
}

// flush gives the current link the latest size and the queued input. A send that waits for the next link carries its
// input to it, as desktop pb's supervisor does.
func (t *terminal) flush() {
	for {
		t.mu.Lock()
		conn := t.conn
		if !t.linked || conn == nil {
			t.mu.Unlock()
			return
		}
		cols, rows := t.cols, t.rows
		resize := cols != t.sentCols || rows != t.sentRows
		t.sentCols, t.sentRows = cols, rows
		pending := t.pending
		t.pending = nil
		fit := t.wantFit
		t.wantFit = false
		show, visible := !t.sentVisible, t.visible
		t.sentVisible = true
		t.mu.Unlock()
		if show {
			if window, ok := conn.(interface{ Show(bool) error }); ok {
				_ = window.Show(visible)
			}
		}
		if resize {
			_ = conn.Resize(rows, cols)
		}
		if fit {
			if active, ok := conn.(interface{ Activate() error }); ok {
				_ = active.Activate()
			}
		}
		if len(pending) == 0 && !resize {
			return
		}
		if len(pending) > 0 {
			_, _ = conn.Write(pending)
		}
	}
}

// prepare fills the attach parameters: the whole history on the first attach, only what was missed afterwards.
func (t *terminal) prepare(target *resolver.TerminalTarget, first bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	target.RestartIfNotRunning = false
	target.ReplayHistory = first
	target.AfterSequence = int(t.lastSeq.Load())
	target.SequenceSink = func(sequence int) { t.lastSeq.Store(int64(sequence)) }
	target.ReplayGapSink = func(requested, earliest, latest uint64) {
		// Output the device never saw is gone from the host's history: start the screen over from what remains.
		t.reset()
	}
	target.OutputSink = t.history.mark
	target.Env = map[string]string{"TERM": "xterm-256color", "COLORTERM": "truecolor"}
	target.Cols, target.Rows = t.cols, t.rows
	target.InputQueue = t.queue
	if t.attachmentID != "" {
		target.InputAttachmentID = t.attachmentID
	}
	if target.InputAttachmentID == "" {
		target.InputAttachmentID = "app_" + uuid.NewString()
	}
	t.attachmentID = target.InputAttachmentID
}

// reconnectError is an attach failure as a sentence that names the step, for the reconnecting overlay.
func reconnectError(err error) error {
	var u *userError
	if errors.As(err, &u) {
		return err
	}
	return apiFailure("Paperboat could not reach the terminal", err)
}

// terminalTheme and terminalSetTheme read and change the account's default terminal theme (console Account page). A
// phone's own choice stays in the app.
func (c *Core) terminalTheme(arguments) (any, error) {
	client, ctx, cancel, _, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	id, err := client.TerminalTheme(ctx)
	if err != nil {
		return nil, remoteFailure("Paperboat could not read your terminal theme", err)
	}
	return map[string]any{"id": id}, nil
}

func (c *Core) terminalSetTheme(a arguments) (any, error) {
	client, ctx, cancel, _, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	id := a.str("id")
	if err := client.SetTerminalTheme(ctx, id); err != nil {
		return nil, remoteFailure("Paperboat could not save your terminal theme", err)
	}
	return map[string]any{"id": id}, nil
}

// accountHideEmail and accountSetHideEmail read and change "Hide my email" of the account (console Account page).
func (c *Core) accountHideEmail(arguments) (any, error) {
	client, ctx, cancel, _, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	me, err := client.Me(ctx)
	if err != nil {
		return nil, remoteFailure("Paperboat could not read your account", err)
	}
	return map[string]any{"on": me.HideEmail}, nil
}

func (c *Core) accountSetHideEmail(a arguments) (any, error) {
	on, ok := a["on"].(bool)
	if !ok {
		return nil, failure("invalid_request", "Say whether your email is hidden.", nil)
	}
	client, ctx, cancel, _, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	if err := client.SetHideEmail(ctx, on); err != nil {
		return nil, remoteFailure("Paperboat could not save whether your email is hidden", err)
	}
	return map[string]any{"on": on}, nil
}
