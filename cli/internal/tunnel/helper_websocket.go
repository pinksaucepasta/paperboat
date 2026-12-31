package tunnel

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/wirejson"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	hostconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

const (
	websocketWriteTimeout     = 10 * time.Second
	terminalOutputQueueChunks = 64
	helperProtocolVersion     = "1.0"
	helperMaxFrame            = 256 << 10
	helperInputChunkBytes     = 32 << 10
	helperRequestTimeout      = 30 * time.Second
)

type helperFrame struct {
	Type        string          `json:"type"`
	RequestID   string          `json:"request_id"`
	Version     string          `json:"version"`
	OperationID string          `json:"operation_id,omitempty"`
	Capability  string          `json:"capability,omitempty"`
	DeadlineMS  uint32          `json:"deadline_ms,omitempty"`
	Payload     json.RawMessage `json:"payload,omitempty"`
	// SupportReference is this invocation's reference: the machine runs and reports the request under it.
	SupportReference string `json:"support_reference,omitempty"`
}

type helperRemoteError struct {
	Code      string                  `json:"code"`
	Retryable bool                    `json:"retryable"`
	Details   *helperReplayGapDetails `json:"details,omitempty"`
}

// LocalAPICode exposes authored terminal failures without remote prose.
func (e *helperRemoteError) LocalAPICode() string {
	if e != nil {
		if wire.StartRefusal(e.Code) {
			return e.Code
		}
		switch e.Code {
		case "environment_unavailable", "resource_limit", "exec_cwd_unavailable":
			return e.Code
		case "unavailable", "deadline_exceeded":
			// An authenticated terminal response proves the machine was reached.
			return "terminal_service_unavailable"
		}
	}
	return ""
}

// SupportReference returns only a validated reference supplied by the remote
// error details. The final CLI owner decides whether a pure remote operation
// failure may use it for correlation.
func (e *helperRemoteError) SupportReference() string {
	if e == nil || e.Code != "terminal_create_failed" || e.Details == nil || !supportref.Valid(e.Details.SupportReference) {
		return ""
	}
	return e.Details.SupportReference
}

type helperReplayGapDetails struct {
	RequestedSequence uint64 `json:"requested_sequence"`
	EarliestSequence  uint64 `json:"earliest_sequence"`
	LatestSequence    uint64 `json:"latest_sequence"`
	SupportReference  string `json:"support_reference,omitempty"`
}

func (e *helperRemoteError) Error() string {
	if e == nil {
		return "remote terminal operation failed"
	}
	switch e.Code {
	case "environment_unavailable":
		return "Managed environment variables could not be delivered on the target. Check ENV delivery and retry."
	case "resource_limit":
		return hostconfig.TerminalCeilingMessage()
	case "exec_cwd_unavailable":
		return "the working directory does not exist on the target or is outside its workspace"
	case "not_found_or_forbidden":
		return "terminal resource was not found or is not permitted"
	case "replay_gap":
		return "terminal output is no longer available"
	default:
		return "remote terminal operation failed"
	}
}

type helperOutput struct {
	byteCursor  bool
	checkpoint  bool // a screen checkpoint chunk: never held
	data        []byte
	endSequence uint64
}

type helperWrite struct {
	messageType helperMessageType
	data        []byte
	result      chan error
}

type helperMessageType byte

const (
	helperStructuredMessage helperMessageType = 1
	helperBinaryMessage     helperMessageType = 2
)

type helperMessageConnection interface {
	ReadMessage(context.Context) (helperMessageType, []byte, error)
	WriteMessage(context.Context, helperMessageType, []byte) error
	Close() error
}

// abortMessage ends a message connection whose peer may never read what is queued: native streams are reset (Abort),
// anything else is closed.
func abortMessage(message helperMessageConnection) error {
	if aborter, ok := message.(interface{ Abort() }); ok {
		aborter.Abort()
		return nil
	}
	return message.Close()
}

func (c *helperWebSocketConnection) ReadMessage(ctx context.Context) (helperMessageType, []byte, error) {
	c.ws.SetReadLimit(helperMaxFrame)
	messageType, data, err := c.ws.Read(ctx)
	if err != nil {
		return 0, nil, err
	}
	if messageType == websocket.MessageText {
		return helperStructuredMessage, data, nil
	}
	if messageType == websocket.MessageBinary {
		return helperBinaryMessage, data, nil
	}
	return 0, nil, errors.New("unsupported helper websocket message")
}

func (c *helperWebSocketConnection) WriteMessage(ctx context.Context, messageType helperMessageType, data []byte) error {
	writeCtx, cancel := context.WithTimeout(ctx, websocketWriteTimeout)
	defer cancel()
	websocketType := websocket.MessageText
	if messageType == helperBinaryMessage {
		websocketType = websocket.MessageBinary
	} else if messageType != helperStructuredMessage {
		return errors.New("invalid helper message type")
	}
	return c.ws.Write(writeCtx, websocketType, data)
}

func (c *helperWebSocketConnection) Close() error {
	return c.ws.Close(websocket.StatusNormalClosure, "")
}

type helperTerminalConn struct {
	message        helperMessageConnection
	target         *resolver.TerminalTarget
	runtimeVersion string

	checkpointActive   bool
	checkpointSequence uint64
	checkpointBytes    int
	readMu             sync.Mutex
	readSequence       uint64
	readLinear         bool
	current            *helperOutput
	out                chan helperOutput
	gap                *outputGap     // readMu, from the first Read on
	shown              []helperOutput // what Read gives before more of out; readMu
	done               chan struct{}
	inputWrites        chan helperWrite
	controlWrites      chan helperWrite
	detachWrites       chan helperWrite
	ackWrites          chan helperWrite

	pendingMu sync.Mutex
	responses map[string]chan helperFrame

	attachmentID              string
	attachmentLease           uint64 // which attach of attachmentID this link holds; its detach names it
	streamID                  uint32
	generation                uint64
	inputSeq                  atomic.Uint64
	resizeSeq                 atomic.Uint64
	ackLatest                 atomic.Uint64
	ackSent                   atomic.Uint64
	finalSequence             atomic.Uint64
	ackNotify                 chan struct{}
	ackMu                     sync.Mutex
	inputQueue                *resolver.TerminalInputQueue
	sendMu                    sync.Mutex // orders input on this link; held by one sender
	sentSequence              uint64     // last queued input sent on this link; sendMu
	closing                   atomic.Bool
	handedOver                atomic.Bool
	finishOnce                sync.Once
	exitCode                  int
	exitErr                   error
	initial                   []helperOutput
	initialOutput             initialHelperOutput
	compressionRawFrames      atomic.Uint64
	compressionZstdFrames     atomic.Uint64
	compressionDecodedBytes   atomic.Uint64
	compressionEncodedBytes   atomic.Uint64
	compressionDecodeNanos    atomic.Uint64
	compressionDecodeFailures atomic.Uint64
	lastMessage               atomic.Int64 // unix nanoseconds of the last message from the host
	stalled                   atomic.Bool
	hold                      helperHold
	stallAfter                time.Duration // helperStallAfter when the connection was made; read only by watchSilence
	linkState                 atomic.Pointer[func(stalled bool)]
	recordingState            recordingState
	describedState            describedState
}

func newHelperTerminalConn(message helperMessageConnection, target *resolver.TerminalTarget, queue int) *helperTerminalConn {
	if queue < 1 {
		queue = terminalOutputQueueChunks
	}
	if target != nil && target.InputQueue == nil {
		target.InputQueue = resolver.NewTerminalInputQueue(256)
	}
	var inputQueue *resolver.TerminalInputQueue
	if target != nil {
		inputQueue = target.InputQueue
	}
	return &helperTerminalConn{message: message, target: target, out: make(chan helperOutput, queue), done: make(chan struct{}), inputWrites: make(chan helperWrite, 64), controlWrites: make(chan helperWrite, 16), detachWrites: make(chan helperWrite, 1), ackWrites: make(chan helperWrite, 1), ackNotify: make(chan struct{}, 1), responses: make(map[string]chan helperFrame), inputQueue: inputQueue, stallAfter: helperStallAfter}
}

func newInitializedHelperTerminalConn(ctx context.Context, message helperMessageConnection, target *resolver.TerminalTarget, queue int) (*helperTerminalConn, error) {
	connection := newHelperTerminalConn(message, target, queue)
	if target != nil && target.Debug {
		healthCtx, cancelHealth := context.WithTimeout(ctx, 2*time.Second)
		frame, err := connection.requestSync(healthCtx, "health.v1", json.RawMessage(`{}`))
		cancelHealth()
		if err != nil {
			return nil, fmt.Errorf("query terminal runtime version: %w", err)
		}
		connection.runtimeVersion = helperResponseRuntimeVersion(frame)
		if connection.runtimeVersion == "" {
			return nil, errors.New("terminal runtime returned an invalid version")
		}
	}
	if err := connection.initialize(ctx); err != nil {
		return nil, err
	}
	return connection, nil
}

func (c *helperTerminalConn) TerminalRuntimeVersion() string { return c.runtimeVersion }

func helperCapabilities() []string {
	return []string{"terminal.v1", "health.v1", "exec.v1", "ssh.v1", "config.compare.v1", "recording.v1", terminaldetails.Capability}
}

// initialize attaches the canonical terminal session with a create-or-get
// fast path: one create round trip both creates a fresh session and resolves
// an already-running one, so the common fresh-session startup needs two round
// trips (create, attach) instead of three (snapshot, create, attach).
func (c *helperTerminalConn) initialize(ctx context.Context) error {
	if c.target.Resume {
		return c.resume(ctx, c.target.ResumeSecret)
	}
	if c.target.Shared() || agentReads(c.target) {
		return c.initializeShared(ctx)
	}
	if c.target.SessionID == "" {
		return errors.New("canonical terminal descriptor is missing session ID")
	}
	cols, rows := c.target.Cols, c.target.Rows
	if cols == 0 {
		cols = 80
	}
	if rows == 0 {
		rows = 24
	}
	// The server-bound session ID remains unique across machine re-enrollment.
	// Terminal IDs such as "term-1" can be reused and collide with durable
	// helper history left by the previous machine identity.
	name := canonicalSessionName(c.target.SessionID)
	createPayload, _ := json.Marshal(map[string]any{"action": "create", "session_id": c.target.SessionID, "name": name, "cwd": c.target.CWD, "columns": cols, "rows": rows, "environment": c.target.Env, "existing_snapshot": true, "record": c.target.Record})
	frame, err := c.requestSync(ctx, "terminal.v1", createPayload)
	if err != nil {
		return err
	}
	if c.target.LaunchWarningSink != nil {
		var created struct {
			Result struct {
				LaunchWarnings   []string `json:"launch_warnings"`
				RecordingStarted bool     `json:"recording_started"`
			} `json:"result"`
		}
		if json.Unmarshal(frame.Payload, &created) == nil {
			notices := created.Result.LaunchWarnings
			if created.Result.RecordingStarted {
				notices = append(notices, resolver.TerminalRecordingFromHere)
			}
			if len(notices) > 0 {
				c.target.LaunchWarningSink(notices)
			}
		}
	}
	existingSession := helperResponseSessionExisting(frame)
	snapshotLatest := uint64(0)
	if existingSession {
		var state string
		state, _, snapshotLatest = helperResponseSessionState(frame)
		if c.target.RestartIfNotRunning && (state == "exited" || state == "closed") {
			restartPayload, _ := json.Marshal(map[string]any{"action": "restart", "session_id": c.target.SessionID, "record": c.target.Record})
			frame, err = c.requestSync(ctx, "terminal.v1", restartPayload)
			if err != nil {
				return fmt.Errorf("restart helper terminal session: %w", err)
			}
		}
	}
	c.generation = helperResponseGeneration(frame)
	fromSequence := uint64(max(0, c.target.AfterSequence))
	if existingSession && c.target.AfterSequence <= 0 && snapshotLatest > fromSequence {
		// A bounded raw byte tail is not a terminal snapshot: it can begin inside
		// an ANSI sequence or alternate-screen update and render as a blank pane.
		// An initial attach joins at the live boundary and requests a coherent
		// application redraw. Reconnects carry a committed sequence and replay all
		// retained output after that cursor.
		fromSequence = snapshotLatest
	}
	attach := func(sequence uint64, liveBoundary bool) (helperFrame, error) {
		payload, _ := json.Marshal(map[string]any{"action": "attach", "session_id": c.target.SessionID, "name": c.target.SessionName, "attachment_id": c.target.InputAttachmentID, "from_sequence": sequence, "at_live_boundary": liveBoundary})
		attachEnd := diagnostics.ReconnectStep(ctx, "attach")
		frame, err := c.requestSync(ctx, "terminal.v1", payload)
		attachEnd(err)
		return frame, err
	}
	frame, err = attach(fromSequence, existingSession && c.target.AfterSequence <= 0)
	for attempt := 0; err != nil; attempt++ {
		var remote *helperRemoteError
		if !errors.As(err, &remote) || remote.Code != "replay_gap" || remote.Details == nil || remote.Details.EarliestSequence > remote.Details.LatestSequence || attempt >= terminalprotocol.ReplayGapRejoins {
			if attempt > 0 {
				return fmt.Errorf("recover helper terminal replay gap: %w", err)
			}
			return fmt.Errorf("attach helper terminal session: %w", err)
		}
		// Once compaction has passed the committed cursor, a numeric retry can
		// race a high-output terminal and become stale again before it arrives.
		// Join at the helper's atomic live boundary; Read fills the gap or makes the loss explicit once.
		// The phone starts its screen over and loads the history itself.
		loadsHistory := c.target.OutputSink != nil
		if !loadsHistory && c.gap == nil {
			c.gap = &outputGap{helperReplayGapDetails: *remote.Details}
		}
		if loadsHistory && c.target.SequenceSink != nil {
			c.target.SequenceSink(int(remote.Details.LatestSequence))
		}
		if attempt == 0 && c.target.ReplayGapSink != nil {
			c.target.ReplayGapSink(remote.Details.RequestedSequence, remote.Details.EarliestSequence, remote.Details.LatestSequence)
		}
		if loadsHistory && attempt == 0 {
			c.initial = append(c.initial, helperOutput{data: []byte(terminalprotocol.ReplayGapMarker), endSequence: remote.Details.LatestSequence})
		}
		frame, err = attach(remote.Details.LatestSequence, true)
		switch { // the lost output may have switched any of them on or off
		case err != nil:
		case c.gap != nil:
			c.gap.modes, c.gap.LatestSequence = helperResponseTerminalModes(frame), remote.Details.LatestSequence
		default:
			c.initial = append(c.initial, helperOutput{data: []byte(terminalModesOff + helperResponseTerminalModes(frame))})
		}
	}
	return c.finishAttachment(frame, existingSession, snapshotLatest, fromSequence)
}

func (c *helperTerminalConn) finishAttachment(frame helperFrame, existingSession bool, snapshotLatest, fromSequence uint64) (err error) {
	var response struct {
		Result struct {
			ResumeSecret    []byte `json:"resume_secret"`
			AttachmentLease uint64 `json:"attachment_lease"`
			StreamID        uint32 `json:"stream_id"`
			AttachmentID    string `json:"attachment_id"`
			InputSequence   uint64 `json:"input_sequence"`
			Session         struct {
				Snapshot struct {
					Generation uint64      `json:"generation"`
					State      string      `json:"state"`
					Recording  *wire.State `json:"recording"`
				} `json:"snapshot"`
			} `json:"session"`
		} `json:"result"`
	}
	if json.Unmarshal(frame.Payload, &response) != nil || response.Result.StreamID == 0 || response.Result.AttachmentID == "" || response.Result.AttachmentLease == 0 {
		return errors.New("helper returned an invalid terminal attachment")
	}
	if existingSession && c.target.AfterSequence <= 0 {
		if modes := helperResponseTerminalModes(frame); modes != "" {
			c.initial = append([]helperOutput{{data: []byte(modes)}}, c.initial...)
		}
	}
	// --record never opens an unrecorded terminal; one whose shell already ended has ended its recording too.
	if snapshot := response.Result.Session.Snapshot; c.target.Record && recordingID(snapshot.Recording) == "" && snapshot.State != "exited" {
		return &helperRemoteError{Code: wire.ErrorUnavailable}
	}
	c.attachmentID = response.Result.AttachmentID
	c.attachmentLease = response.Result.AttachmentLease
	c.target.InputAttachmentID = response.Result.AttachmentID
	c.target.ResumeSecret = response.Result.ResumeSecret
	c.streamID = response.Result.StreamID
	c.inputSeq.Store(response.Result.InputSequence)
	c.sendMu.Lock() // a key queued through the link this one replaces waits for the resend
	defer c.sendMu.Unlock()
	defer func() {
		if err != nil {
			c.finish(1, err) // a sender waiting for this link must not wait for its write loop
		}
	}()
	decided, resend, unconfirmed := c.inputQueue.Reconcile(response.Result.InputSequence, c)
	c.sentSequence = response.Result.InputSequence
	for _, pending := range decided {
		diagnosticlog.TryInfo("terminal input reconciled without a result", "sequence", pending.Sequence)
	}
	if len(unconfirmed) > 0 && c.target.LaunchWarningSink != nil {
		c.target.LaunchWarningSink([]string{resolver.TerminalInputUnconfirmed})
	}
	if response.Result.Session.Snapshot.Generation != 0 {
		c.generation = response.Result.Session.Snapshot.Generation
	}
	c.recordingState.report(recordingID(response.Result.Session.Snapshot.Recording))
	if c.generation == 0 {
		return errors.New("helper terminal session has no generation")
	}
	diagnosticlog.TryInfo("peer terminal attachment initialized", "existing", existingSession, "snapshot_latest", snapshotLatest, "from_sequence", fromSequence, "initial_binary_frames", len(c.initialOutput.frames), "initial_binary_bytes", c.initialOutput.decoded)
	for _, data := range c.initialOutput.frames {
		output, decodeErr := c.decodeHelperBinary(data)
		if decodeErr != nil {
			return decodeErr
		}
		c.initial = append(c.initial, output)
	}
	c.initialOutput = initialHelperOutput{}
	// Input the host has not answered goes again, in order, before any new input:
	// it answers its last sequence from the journal and writes the later ones once.
	for _, pending := range resend {
		if err := c.message.WriteMessage(context.Background(), helperBinaryMessage, c.inputFrame(pending)); err != nil {
			return errors.Join(ErrTransportLost, err)
		}
		c.inputSeq.Store(pending.Sequence)
		c.sentSequence = pending.Sequence
	}
	go c.writeLoop()
	go c.readLoop()
	go c.ackLoop()
	return nil
}

func (c *helperTerminalConn) writeFrame(frame helperFrame) error {
	encoded, err := json.Marshal(frame)
	if err != nil || len(encoded) == 0 || len(encoded) > 64<<10 {
		return errors.New("helper structured frame is invalid")
	}
	queue := c.controlWrites
	if frame.Type == "detach" {
		queue = c.detachWrites
	}
	return c.queueWrite(queue, helperWrite{messageType: helperStructuredMessage, data: encoded, result: make(chan error, 1)})
}

func (c *helperTerminalConn) queueWrite(queue chan helperWrite, write helperWrite) error {
	select {
	case queue <- write:
	case <-c.done:
		return c.terminalError()
	}
	return c.writeOutcome(write.result)
}

// writeOutcome is a queued write's result. writeLoop answers a write before the link can end, so a result that is
// there wins over a closed link: a Resize that completed just before stream_end must not report EOF.
func (c *helperTerminalConn) writeOutcome(result <-chan error) error {
	select {
	case err := <-result:
		return err
	case <-c.done:
		select {
		case err := <-result:
			return err
		default:
			return c.terminalError()
		}
	}
}

func (c *helperTerminalConn) writeLoop() {
	defer safego.Report()
	for {
		write, ok := c.nextWrite()
		if !ok {
			return
		}
		err := c.message.WriteMessage(context.Background(), write.messageType, write.data)
		write.result <- err
		if err != nil {
			c.finish(1, errors.Join(ErrTransportLost, err))
			return
		}
	}
}

func (c *helperTerminalConn) nextWrite() (helperWrite, bool) {
	for _, queue := range []chan helperWrite{c.inputWrites, c.controlWrites, c.detachWrites, c.ackWrites} {
		select {
		case write := <-queue:
			return write, true
		default:
		}
	}
	select {
	case write := <-c.inputWrites:
		return write, true
	case write := <-c.controlWrites:
		return write, true
	case write := <-c.detachWrites:
		return write, true
	case write := <-c.ackWrites:
		return write, true
	case <-c.done:
		return helperWrite{}, false
	}
}

// helperStallAfter is how long the host may send nothing before the terminal shows it is reconnecting: two missed
// heartbeats (one every 5 s). The link is kept and resumes on its own when the network returns, with its queued input,
// so a stall only changes what the user sees.
var helperStallAfter = terminalprotocol.StallAfter

func (c *helperTerminalConn) ObserveRecording(observer func(recordingID string)) {
	c.recordingState.observe(observer)
}

// ObserveDescription reports what the session shows: its title, folder and program, now and at every change.
func (c *helperTerminalConn) ObserveDescription(observer func(terminaldetails.Session)) {
	c.describedState.observe(observer)
}

// ObserveLinkState reports when the host goes silent (true) and when it is heard again (false).
func (c *helperTerminalConn) ObserveLinkState(observer func(stalled bool)) {
	c.linkState.Store(&observer)
}

func (c *helperTerminalConn) reportLinkState(stalled bool) {
	if c.stalled.Swap(stalled) != stalled {
		if observer := c.linkState.Load(); observer != nil {
			(*observer)(stalled)
		}
	}
}

func (c *helperTerminalConn) watchSilence() {
	defer safego.Report()
	interval := min(time.Second, c.stallAfter/4)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	previous := time.Now()
	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
			now := time.Now()
			c.checkSilence(now, previous, interval)
			previous = now
		}
	}
}

// checkSilence reports the host silent once nothing came from it for stallAfter. A tick far later than the ticker's
// interval means this process was not running (Android freezes an app in the background), so that time is left out of
// the silence, or switching apps would reconnect every terminal. Silence before and after it still counts.
func (c *helperTerminalConn) checkSilence(now, previousTick time.Time, interval time.Duration) {
	if away := now.Sub(previousTick) - interval; away > 2*interval {
		for { // forward only, never past now: readLoop may have stored a newer message meanwhile
			last := c.lastMessage.Load()
			next := max(last, min(last+int64(away), now.UnixNano()))
			if c.lastMessage.CompareAndSwap(last, next) {
				break
			}
		}
	}
	if now.Sub(time.Unix(0, c.lastMessage.Load())) > c.stallAfter {
		c.reportLinkState(true)
	}
}

func (c *helperTerminalConn) readLoop() {
	defer safego.Report()
	defer close(c.out)
	defer c.flushHold()
	c.lastMessage.Store(time.Now().UnixNano())
	go c.watchSilence()
	firstOutput := true
	for _, output := range c.initial {
		if firstOutput {
			diagnosticlog.TryInfo("peer terminal first output", "source", "initial", "bytes", len(output.data))
			firstOutput = false
		}
		if !c.routeOutput(output) {
			return
		}
	}
	for {
		messageType, data, err := c.message.ReadMessage(context.Background())
		if err != nil {
			if c.closing.Load() {
				c.finish(0, nil)
			} else {
				c.finish(1, errors.Join(ErrTransportLost, err))
			}
			return
		}
		c.lastMessage.Store(time.Now().UnixNano())
		c.reportLinkState(false)
		switch messageType {
		case helperStructuredMessage:
			frame, err := decodeHelperFrame(data)
			if err != nil {
				c.finish(1, errors.Join(ErrTransportLost, err))
				return
			}
			if frame.Type == "heartbeat" {
				_ = c.writeFrame(frame)
				continue
			}
			if frame.Type == "event" {
				if c.handleEvent(frame) {
					return
				}
				continue
			}
			c.pendingMu.Lock()
			response := c.responses[frame.RequestID]
			c.pendingMu.Unlock()
			if response != nil {
				response <- frame
			}
		case helperBinaryMessage:
			output, err := c.decodeHelperBinary(data)
			if err != nil {
				c.finish(1, errors.Join(ErrTransportLost, err))
				return
			}
			if firstOutput {
				diagnosticlog.TryInfo("peer terminal first output", "source", "live", "bytes", len(output.data))
				firstOutput = false
			}
			if !c.routeOutput(output) {
				return
			}
		default:
			c.finish(1, errors.Join(ErrTransportLost, errors.New("unsupported helper websocket message")))
			return
		}
	}
}

func (c *helperTerminalConn) handleEvent(frame helperFrame) bool {
	var event struct {
		Event        string `json:"event"`
		SessionID    string `json:"session_id"`
		StreamID     uint32 `json:"stream_id"`
		Sequence     uint64 `json:"sequence"`
		Status       string `json:"status"`
		BytesWritten int    `json:"bytes_written"`
		ErrorCode    string `json:"error_code,omitempty"`
		// The host's cut for a lone Ctrl-C (helper_hold.go).
		InterruptThrough   uint64      `json:"interrupt_through"`
		InterruptDiscarded bool        `json:"interrupt_discarded"`
		Recording          *wire.State `json:"recording"`
		Title              string      `json:"title"`
		StartedIn          string      `json:"started_in"`
		CurrentDirectory   string      `json:"current_directory"`
		ForegroundProcess  string      `json:"foreground_process"`

		ProgramStatus *terminaldetails.Status `json:"program_status"`

		State         string `json:"state"`
		FinalSequence uint64 `json:"final_sequence"`
		Exit          *struct {
			Code   int    `json:"code"`
			Signal string `json:"signal"`
		} `json:"exit"`
	}
	if json.Unmarshal(frame.Payload, &event) != nil {
		c.finish(1, errors.Join(ErrTransportLost, errors.New("invalid helper terminal event")))
		return true
	}
	if event.Event == "terminal_input_result" {
		if event.StreamID == 0 || event.StreamID != c.streamID || event.Sequence == 0 || event.Status == "" {
			c.finish(1, errors.Join(ErrTransportLost, errors.New("invalid helper terminal input result")))
			return true
		}
		c.inputQueue.Complete(event.Sequence)
		if event.Status != "accepted" {
			diagnosticlog.TryInfo("terminal input not accepted", "sequence", event.Sequence, "status", event.Status, "code", event.ErrorCode)
		}
		c.resolveHold(event.Sequence, event.InterruptThrough, event.Status == "accepted" && event.InterruptDiscarded)
		return false
	}
	if event.Event == "terminal_handed_over" {
		if c.target == nil || event.SessionID != c.target.SessionID {
			c.finish(1, errors.Join(ErrTransportLost, errors.New("invalid helper terminal event")))
			return true
		}
		// The attachment is the newer link's now: Close must not detach it.
		c.handedOver.Store(true)
		c.finish(1, ErrHandedOver)
		return true
	}
	if event.Event == wire.EventRecording {
		c.recordingState.report(recordingID(event.Recording))
		return false
	}
	if event.Event == "participants" {
		c.describedState.report(event.Title, event.StartedIn, event.CurrentDirectory, event.ForegroundProcess, event.ProgramStatus)
		return false
	}
	if event.Event != "terminal_stream_end" {
		// Newer hosts add events (for example a browser's notices); ignore what this
		// client does not use instead of ending the terminal.
		return false
	}
	if c.target == nil || event.SessionID != c.target.SessionID {
		c.finish(1, errors.Join(ErrTransportLost, errors.New("invalid helper terminal event")))
		return true
	}
	c.finalSequence.Store(event.FinalSequence)
	c.flushAck()
	code := 0
	if event.Exit != nil {
		code = terminalprotocol.ExitCode(event.Exit.Code, event.Exit.Signal)
	}
	c.finish(code, nil)
	return true
}

func (c *helperTerminalConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	if len(p) == 0 {
		return 0, nil
	}
	if c.current != nil { // a cut that came while this chunk was half painted drops its rest too
		if kept, ok := c.skipDropped(*c.current); ok {
			c.current = &kept
		} else {
			c.current = nil
		}
	}
	for c.current == nil {
		var output helperOutput
		ok := len(c.shown) > 0
		if ok {
			output, c.shown = c.shown[0], c.shown[1:]
		} else if output, ok = <-c.out; ok && c.gap != nil {
			c.shown = c.closeGap(output)
			continue
		}
		if !ok {
			if sequence := c.finalSequence.Swap(0); sequence > 0 && c.target.SequenceSink != nil {
				c.target.SequenceSink(int(sequence))
			}
			return 0, io.EOF
		}
		if output, ok = c.skipDropped(output); !ok {
			continue
		}
		c.current = &output
	}
	start := uint64(0)
	if c.current.endSequence >= uint64(len(c.current.data)) {
		start = c.current.endSequence - uint64(len(c.current.data))
	}
	n := copy(p, c.current.data)
	c.readLinear = c.current.byteCursor
	c.readSequence = 0
	if c.readLinear {
		c.readSequence = start + uint64(n)
	} else if n == len(c.current.data) {
		c.readSequence = c.current.endSequence
	}
	if diagnostics.TerminalHopsEnabled() && c.target != nil {
		diagnostics.TerminalHop("client_helper_read", c.target.SessionID, start, start+uint64(n), time.Now())
	}
	c.current.data = c.current.data[n:]
	if len(c.current.data) == 0 {
		sequence := c.current.endSequence
		c.current = nil
		if sequence > 0 {
			c.queueAck(sequence)
		}
	}
	return n, nil
}

func (c *helperTerminalConn) queueAck(sequence uint64) {
	if c.target.SequenceSink != nil {
		c.target.SequenceSink(int(sequence))
	}
	for {
		current := c.ackLatest.Load()
		if sequence <= current || c.ackLatest.CompareAndSwap(current, sequence) {
			break
		}
	}
	select {
	case c.ackNotify <- struct{}{}:
	default:
	}
}

func (c *helperTerminalConn) ackLoop() {
	defer safego.Report()
	const (
		ackDebounce = 5 * time.Millisecond
		ackBytes    = 64 << 10
	)
	for {
		select {
		case <-c.ackNotify:
			latest := c.ackLatest.Load()
			if latest-c.ackSent.Load() < ackBytes {
				timer := time.NewTimer(ackDebounce)
				select {
				case <-timer.C:
				case <-c.done:
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					c.flushAck()
					return
				}
			}
			c.flushAck()
		case <-c.done:
			c.flushAck()
			return
		}
	}
}

func (c *helperTerminalConn) flushAck() {
	c.ackMu.Lock()
	defer c.ackMu.Unlock()
	latest := c.ackLatest.Load()
	if latest > c.ackSent.Load() && c.sendAck(latest) == nil {
		c.ackSent.Store(latest)
	}
}

func (c *helperTerminalConn) sendAck(sequence uint64) error {
	message := make([]byte, 13)
	message[0] = 3
	binary.BigEndian.PutUint32(message[1:5], c.streamID)
	binary.BigEndian.PutUint64(message[5:13], sequence)
	return c.queueWrite(c.ackWrites, helperWrite{messageType: helperBinaryMessage, data: message, result: make(chan error, 1)})
}

func (c *helperTerminalConn) Write(p []byte) (int, error) {
	if c.target.ViewOnly() {
		return 0, ErrTerminalViewOnly
	}
	if len(p) == 0 {
		return 0, nil
	}
	if c.streamID == 0 {
		return 0, errors.New("terminal input frame is invalid")
	}
	if c.inputQueue == nil {
		c.inputQueue = resolver.NewTerminalInputQueue(256)
	}
	// Every chunk is queued first: what is not answered before a transport loss
	// is sent again by the next attachment, so nothing typed is lost.
	chunks, err := c.enqueueInput(p, c.inputQueue.EnqueueWait)
	if err != nil {
		return 0, err
	}
	owner := c.inputQueue.Owner(c)
	sent, err := owner.SendPending()
	if owner != c {
		// The newer link sends it, now or with its own successor's resend.
		sent, err = chunks[len(chunks)-1].Sequence, nil
	}
	written := 0
	for _, chunk := range chunks {
		if chunk.Sequence <= sent {
			written += len(chunk.Data)
		}
	}
	if err != nil && written < len(p) {
		return written, err
	}
	if written < len(p) {
		return written, resolver.ErrTerminalInputQueueFull
	}
	return written, nil
}

// enqueueInput queues p in records of at most helperInputChunkBytes; it fails only when none could be queued.
func (c *helperTerminalConn) enqueueInput(p []byte, enqueue func(<-chan struct{}, []byte) (uint64, error)) (chunks []resolver.TerminalInput, err error) {
	for rest := p; len(rest) > 0; {
		size := min(len(rest), helperInputChunkBytes)
		// Ctrl-C goes in a record of its own: the host delivers a lone interrupt ahead of input the program has not
		// read (a paste into a flood), however stdin reads joined it to the bytes before it.
		if at := bytes.IndexByte(rest[:size], 0x03); at == 0 {
			size = 1
		} else if at > 0 {
			size = at
		}
		sequence, queueErr := enqueue(c.done, rest[:size])
		if queueErr != nil {
			if len(chunks) == 0 {
				return nil, queueErr
			}
			break
		}
		chunks = append(chunks, resolver.TerminalInput{Sequence: sequence, Data: rest[:size]})
		rest = rest[size:]
	}
	return chunks, nil
}

// SendPending implements resolver.TerminalInputSender.
func (c *helperTerminalConn) SendPending() (uint64, error) {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	for _, input := range c.inputQueue.After(c.sentSequence) {
		c.inputSeq.Store(input.Sequence)
		if len(input.Data) == 1 && input.Data[0] == 0x03 {
			c.startHold(input.Sequence) // output is held from here until the host answers this key
		}
		if err := c.queueWrite(c.inputWrites, helperWrite{messageType: helperBinaryMessage, data: c.inputFrame(input), result: make(chan error, 1)}); err != nil {
			return c.sentSequence, err
		}
		c.sentSequence = input.Sequence
	}
	return c.sentSequence, nil
}

// inputFrame is one sequenced terminal input message.
func (c *helperTerminalConn) inputFrame(input resolver.TerminalInput) []byte {
	message := make([]byte, 13+len(input.Data))
	message[0] = 1
	binary.BigEndian.PutUint32(message[1:5], c.streamID)
	binary.BigEndian.PutUint64(message[5:13], input.Sequence)
	copy(message[13:], input.Data)
	return message
}

func (c *helperTerminalConn) Resize(rows, cols uint16) error {
	if c.target.ViewOnly() {
		return ErrTerminalViewOnly
	}
	if rows == 0 || cols == 0 {
		return nil
	}
	message := make([]byte, 17)
	message[0] = 4
	binary.BigEndian.PutUint32(message[1:5], c.streamID)
	binary.BigEndian.PutUint16(message[5:7], cols)
	binary.BigEndian.PutUint16(message[7:9], rows)
	binary.BigEndian.PutUint64(message[9:17], c.resizeSeq.Add(1))
	err := c.queueWrite(c.controlWrites, helperWrite{messageType: helperBinaryMessage, data: message, result: make(chan error, 1)})
	return err
}

// Activate says this window is in use: the host gives the PTY the size of the window that was last active (the
// browser sends it on focus, hostruntime/session/window_size.go; typing counts the same way).
func (c *helperTerminalConn) Activate() error {
	if c.target.ViewOnly() {
		return ErrTerminalViewOnly
	}
	message, err := protocol.EncodeTerminalActivity(protocol.TerminalActivityFrame{StreamID: c.streamID}, nil)
	if err != nil {
		return err
	}
	return c.queueWrite(c.controlWrites, helperWrite{messageType: helperBinaryMessage, data: message, result: make(chan error, 1)})
}

// Show says whether this window is on screen: what a program finished counts as seen there.
func (c *helperTerminalConn) Show(visible bool) error {
	message, err := protocol.EncodeTerminalVisible(protocol.TerminalVisibleFrame{StreamID: c.streamID, Visible: visible}, nil)
	if err != nil {
		return err
	}
	return c.queueWrite(c.controlWrites, helperWrite{messageType: helperBinaryMessage, data: message, result: make(chan error, 1)})
}

func (c *helperTerminalConn) CloseWrite() error { return ErrInputEOFUnsupported }

func (c *helperTerminalConn) Close() error {
	if c.closing.Swap(true) {
		return nil
	}
	if !c.handedOver.Load() {
		payload, _ := json.Marshal(map[string]any{"session_id": c.target.SessionID, "attachment_id": c.attachmentID, "attachment_lease": c.attachmentLease})
		_ = c.writeFrame(helperFrame{Type: "detach", RequestID: helperID("request"), Version: helperProtocolVersion, Payload: payload})
	}
	return c.message.Close()
}

func (c *helperTerminalConn) Wait() (int, error) {
	<-c.done
	return c.exitCode, c.exitErr
}

func (c *helperTerminalConn) finish(code int, err error) {
	c.finishOnce.Do(func() {
		c.exitCode, c.exitErr = code, err
		close(c.done)
	})
}

func (c *helperTerminalConn) terminalError() error {
	if c.exitErr != nil {
		return c.exitErr
	}
	return io.EOF
}

func writeHelperFrame(ctx context.Context, message helperMessageConnection, frame helperFrame) error {
	encoded, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	if len(encoded) == 0 || len(encoded) > 64<<10 {
		return errors.New("helper structured frame is invalid")
	}
	return message.WriteMessage(ctx, helperStructuredMessage, encoded)
}

func readHelperStructured(ctx context.Context, message helperMessageConnection) (helperFrame, error) {
	messageType, data, err := message.ReadMessage(ctx)
	if err != nil {
		return helperFrame{}, err
	}
	if messageType != helperStructuredMessage {
		return helperFrame{}, errors.New("helper returned binary data before terminal attachment")
	}
	return decodeHelperFrame(data)
}

func decodeHelperFrame(data []byte) (helperFrame, error) {
	if len(data) == 0 || len(data) > 64<<10 {
		return helperFrame{}, errors.New("helper structured frame is truncated")
	}
	// The helper's frames are answers, not authorization claims: a field a newer helper adds is ignored (AGENTS.md).
	var frame helperFrame
	if err := wirejson.Decode(data, &frame); errors.Is(err, wirejson.ErrTrailingData) {
		return helperFrame{}, errors.New("helper structured frame has trailing data")
	} else if err != nil {
		return helperFrame{}, err
	}
	if !protocol.CompatibleVersion(frame.Version) || frame.Type == "" || frame.RequestID == "" {
		return helperFrame{}, errors.New("helper structured frame is invalid")
	}
	return frame, nil
}

func decodeHelperError(frame helperFrame) error {
	var remote helperRemoteError
	if json.Unmarshal(frame.Payload, &remote) != nil || remote.Code == "" {
		return errors.New("helper returned an invalid error")
	}
	return &remote
}

func helperID(noun string) string {
	return noun + "_" + uuid.NewString()
}

func deadlineRemaining(ctx context.Context) time.Duration {
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining > 0 {
			return remaining
		}
		return time.Millisecond
	}
	return helperRequestTimeout
}

func canonicalSessionName(value string) string {
	if value == "" {
		return "paperboat"
	}
	result := make([]byte, 0, min(len(value), 64))
	for i := 0; i < len(value) && len(result) < 64; i++ {
		char := value[i]
		if char >= 'A' && char <= 'Z' {
			char += 'a' - 'A'
		}
		if char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || char == '-' || char == '_' {
			result = append(result, char)
		} else {
			result = append(result, '-')
		}
	}
	if len(result) == 0 || result[0] == '-' {
		return "paperboat"
	}
	return string(result)
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

var _ Conn = (*helperTerminalConn)(nil)
var _ InputHalfCloser = (*helperTerminalConn)(nil)

type helperWebSocketConnection struct{ ws *websocket.Conn }
