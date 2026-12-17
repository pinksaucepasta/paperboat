//go:build linux

package mobile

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
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

// A device terminal is one attachment to a durable session on a machine. The session lives on the machine; this
// attachment reconnects after network changes and app backgrounding with the host's resume secret first (no new grant),
// then with a fresh descriptor, replaying only the output it missed — the same order as `pb terminal`
// (cli/cmd/pb/connect_run.go:654-690, resumeConnectInfo :1096).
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
	attached     bool   // a connection was linked before
	linked       bool   // conn has a current link: input may go to it without waiting
	attachmentID string // InputAttachmentID, stable across redials so the host never runs input twice
	// closedBy is why the core closed this attachment (a workspace switch), shown on its final "closed" state.
	closedBy atomic.Pointer[string]
}

const (
	resumeBudget     = 10 * time.Second // the host keeps a detached attachment resumable for about this long
	reconnectMaxWait = 30 * time.Second
	terminalReadSize = 32 << 10
	maxPendingInput  = 64 << 10
	pendingInputAge  = 3 * time.Second
)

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
		attached := 0
		if session.AttachedCount != nil {
			attached = *session.AttachedCount
		}
		row := map[string]any{"id": session.ID, "name": session.Name, "attached": attached, "createdAt": session.CreatedAt.UTC().Format(time.RFC3339)}
		if session.Title != "" {
			row["title"] = session.Title
		}
		out = append(out, row)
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
		return nil, failure("forbidden", "Your access rules do not allow terminals on "+machine.Alias+". Ask the workspace owner.", nil)
	}
	if sessionID == "" {
		// A device is not a machine, so the create-and-connect shortcut (which names the source machine) does not
		// apply; create the session, then ask for its descriptor (resolver.connect with a session id).
		created, err := client.CreateUserMachineTerminalSession(ctx, machineID, name, uuid.NewString())
		if err != nil {
			return nil, apiFailure("Paperboat could not start a terminal on "+machine.Alias, err)
		}
		sessionID, name = created.ID, created.Name
	}
	t := &terminal{core: c, handle: "t_" + uuid.NewString(), machineID: machine.ID, machineName: machine.Alias, sessionID: sessionID, sessionName: name, generation: uint64(max(machine.InstallationGeneration, 0)), kick: make(chan struct{}, 1), cols: 80, rows: 24, queue: resolver.NewTerminalInputQueue(256)}
	t.ctx, t.cancel = context.WithCancel(c.lifetime)
	c.mu.Lock()
	if c.session != s { // signed out while the terminal was being created
		c.mu.Unlock()
		t.cancel()
		return nil, failure("signed_out", "This device signed out. Sign in again.", nil)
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
	return map[string]any{"handle": t.handle, "sessionId": sessionID, "sessionName": name}, nil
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

// TerminalWrite sends typed input. Input written while reconnecting waits in the sequenced queue and is sent once.
// Its errors are encoded like Call's: Kotlin shows them as the core's sentences, never as an unexpected exception.
func (c *Core) TerminalWrite(handle string, data []byte) error {
	err := c.withTerminal(handle, func(t *terminal) error {
		t.mu.Lock()
		conn := t.conn
		if !t.linked {
			conn = nil // the supervisor is redialing: a write would wait for the next link on the caller's (UI) thread
		}
		t.mu.Unlock()
		if conn == nil {
			// Keys typed during a short reconnect wait here and are sent if the same session resumes within
			// pendingInputAge; a fresh attach or a later one drops them (the prompt they were typed at may be gone).
			t.mu.Lock()
			defer t.mu.Unlock()
			if len(t.pending)+len(data) > maxPendingInput {
				return failure("reconnecting", "The terminal is reconnecting; type again in a moment.", nil)
			}
			if len(t.pending) == 0 {
				t.pendingAt = time.Now()
			}
			t.pending = append(t.pending, data...)
			return nil
		}
		_, err := conn.Write(append([]byte(nil), data...))
		return err
	})
	if err != nil {
		return c.encode("terminal", err)
	}
	return nil
}

// TerminalResize forwards the view's grid. The size is remembered for the next attach.
func (c *Core) TerminalResize(handle string, cols, rows int) error {
	if cols < 2 || rows < 2 || cols > 1000 || rows > 1000 {
		return nil
	}
	return c.withTerminal(handle, func(t *terminal) error {
		t.mu.Lock()
		t.cols, t.rows = uint16(cols), uint16(rows)
		conn := t.conn
		if !t.linked {
			conn = nil // sent by link once the next link is up
		}
		t.mu.Unlock()
		if conn != nil {
			return conn.Resize(uint16(rows), uint16(cols))
		}
		return nil
	})
}

// TerminalReconnectAll is called when the network comes back or the app returns to the foreground.
func (c *Core) TerminalReconnectAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.terminals {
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
	fields := map[string]any{"handle": t.handle, "state": state}
	if message != "" {
		fields["message"] = message
	}
	if state == "attached" {
		if path := t.core.carrier(t.machineID); path != "" {
			fields["path"] = path
		}
	}
	t.core.emit("terminal", fields)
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
		conn := t.supervised(s, raw)
		t.link(conn, resumed)
		t.state("attached", "")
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
		t.state("reconnecting", "The connection dropped.")
	}
}

// refused is an attach failure no retry can change.
func refused(err error) bool {
	var u *userError
	return errors.As(err, &u) && (u.code == "forbidden" || u.code == "not_found" || u.code == "signed_out")
}

// supervised puts an attachment under the reconnect supervisor of desktop pb (tunnel.ReconnectingConn, as
// cli/cmd/pb/connect_run.go:653 does): a lost link is redialed at once (resume secret first, output from the cursor,
// input once by attachment id), a silent one is kept while a fresh one is probed, and a clean end of a link still
// silent is a lost link, not the session's end. Its states are the terminal's. After a refusal, or with its budget
// spent, it ends with the transport lost and run starts over.
func (t *terminal) supervised(s *session, raw tunnel.Conn) *tunnel.ReconnectingConn {
	var supervisor atomic.Pointer[tunnel.ReconnectingConn]
	var resumed atomic.Bool
	reconnect := func(ctx context.Context) (tunnel.Conn, error) {
		next, wasResumed, err := t.attach(ctx, s, false)
		if err != nil {
			if !refused(err) {
				return nil, err
			}
			var u *userError
			if errors.As(err, &u) && u.code != "signed_out" {
				// Like desktop pb (cmd/pb/terminal_sharing_command.go reconnectResolveError): a 403 or 404 ends the
				// terminal even while its link is silent, instead of after the transport gives up on it.
				return nil, tunnel.Revoked(err)
			}
			return nil, tunnel.StopReconnect(err)
		}
		resumed.Store(wasResumed)
		return next, nil
	}
	observe := func(event tunnel.ReconnectEvent) {
		conn := supervisor.Load()
		switch event {
		case tunnel.ReconnectStarted:
			t.mu.Lock()
			t.linked = false
			t.mu.Unlock()
			message := ""
			if conn != nil && conn.ReconnectReason() == "the connection to the machine was lost" {
				message = "The connection dropped."
			}
			t.state("reconnecting", message)
		case tunnel.ReconnectStalled:
			// The link is called silent StallAfter after the machine was last heard; the app counts up from then,
			// as mosh shows "Last contact Ns ago" (~/ref/mosh/src/frontend/terminaloverlay.cc).
			t.core.emit("terminal", map[string]any{"handle": t.handle, "state": "reconnecting",
				"message": "No reply from " + t.machineName + ".", "lastContact": time.Now().Add(-terminalprotocol.StallAfter).UnixMilli()})
		case tunnel.ReconnectResumed:
			t.state("attached", "")
		case tunnel.ReconnectRecovered:
			if conn != nil {
				t.core.succeeded("terminal")
				go func() { // the observer runs on the supervisor, which link writes through
					t.link(conn, resumed.Load())
					t.state("attached", "")
				}()
			}
		}
	}
	conn := tunnel.NewObservedReconnectingConn(t.ctx, raw, tunnel.ReattachAttempts(1), time.Second, reconnect, nil, nil,
		tunnel.TelemetryContext{MachineID: t.machineID}, tunnel.WithReconnectObserver(observe))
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
		return true
	case <-timer.C:
		return true
	}
}

// pump copies output until the supervised stream ends; ended reports that the session itself finished.
func (t *terminal) pump(conn *tunnel.ReconnectingConn) (ended bool, code int) {
	buf := make([]byte, terminalReadSize)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-t.kick:
				// The network changed under a live stream, or the user asked: redial now instead of waiting for the
				// old path to time out. The supervisor knows it closed the link itself, so this is never an exit.
				conn.Redial()
			case <-t.ctx.Done():
				_ = conn.Close()
				return
			case <-done:
				return
			}
		}
	}()
	defer close(done)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			t.core.platform.TerminalOutput(t.handle, append([]byte(nil), buf[:n]...))
		}
		if err != nil {
			break
		}
	}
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
		t.core.platform.TerminalReset(t.handle)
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

// link makes conn the terminal's input path once what was typed while there was none has gone out, in order: keys
// typed during a short reconnect are sent if the same session resumed within pendingInputAge; a fresh attach after a
// drop drops them (the prompt they were typed at may be gone). The very first attach is where they were typed for.
func (t *terminal) link(conn tunnel.Conn, resumed bool) {
	t.mu.Lock()
	cols, rows := t.cols, t.rows
	if t.attached && !resumed || time.Since(t.pendingAt) > pendingInputAge {
		t.pending = nil
	}
	t.attached = true
	t.mu.Unlock()
	_ = conn.Resize(rows, cols)
	for {
		t.mu.Lock()
		pending := t.pending
		t.pending = nil
		if len(pending) == 0 {
			t.conn, t.linked = conn, true
			t.mu.Unlock()
			return
		}
		t.mu.Unlock()
		_, _ = conn.Write(pending)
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
		t.core.platform.TerminalReset(t.handle)
	}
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
