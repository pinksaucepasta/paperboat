package tunnel

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

type ExecRequest struct {
	OperationID  string
	Argv         []string
	CWD          string
	Environment  map[string]string
	Timeout      time.Duration
	PTY          bool
	Columns      uint16
	Rows         uint16
	FromSequence uint64
	// InputOffset is the stdin byte offset of the first byte this connection will write: a reattaching sender resends
	// its journal from there and the execution drops what it already received.
	InputOffset uint64
	// Record asks the machine to record the run (pb exec --record).
	Record bool
}

type ExecResult struct {
	Code     int       `json:"code"`
	Signal   string    `json:"signal,omitempty"`
	ExitedAt time.Time `json:"exited_at"`
}

type ExecEvent struct {
	OperationID   string
	EventSequence uint64
	Stream        string
	Sequence      uint64
	Data          []byte
	State         string
	Result        *ExecResult
	ErrorCode     string
	// Warnings are launch notices from the target (for example
	// "environment_pending": managed ENV was not applied). The command ran.
	Warnings []string
	// Recording (started) names the run's recording while the machine records it.
	Recording *wire.State
}

type RemoteExecError struct {
	Code string
}

func (e *RemoteExecError) Error() string { return e.Code }

type ExecStartUncertainError struct {
	Cause error
}

func (e *ExecStartUncertainError) Error() string {
	return "remote execution start outcome is uncertain"
}
func (e *ExecStartUncertainError) Unwrap() error        { return e.Cause }
func (e *ExecStartUncertainError) LocalAPICode() string { return "exec_start_uncertain" }

// ExecNotStartedError is an exec open that failed before its start request was sent (no session, no admitted
// stream): the host cannot have started the command, so a caller may report "not started" instead of retrying it.
type ExecNotStartedError struct {
	Cause error
}

func (e *ExecNotStartedError) Error() string { return e.Cause.Error() }
func (e *ExecNotStartedError) Unwrap() error { return e.Cause }

type ExecConn interface {
	Conn
	Events() <-chan ExecEvent
	Cancel() error
	Signal(string) error
	CloseWrite() error
	Detach() error
}

type helperExecConn struct {
	message            helperMessageConnection
	target             *resolver.TerminalTarget
	request            ExecRequest
	streamID           uint32
	events             chan ExecEvent
	done               chan struct{}
	readLoopDone       chan struct{}
	inputOffset        atomic.Uint64 // stdin bytes written on this connection, on top of request.InputOffset
	resizeSeq          atomic.Uint64
	writeMu            sync.Mutex
	pendingMu          sync.Mutex
	pending            map[string]chan helperFrame
	readMu             sync.Mutex
	readPending        []byte
	lastOutputSequence uint64
	pendingEnd         *helperFrame
	finishOnce         sync.Once
	terminalSeen       atomic.Bool
	closeOnce          sync.Once
	closeErr           error
	exitCode           int
	exitErr            error
}

func (t *PeerTerminalTunnel) DialExec(ctx context.Context, info resolver.ConnectInfo, request ExecRequest) (ExecConn, error) {
	var requested atomic.Bool
	connection, err := t.dial(ctx, info, "exec", peerApplication{operationID: request.OperationID, helper: func(attachCtx context.Context, message helperMessageConnection, target *resolver.TerminalTarget) (Conn, error) {
		requested.Store(true) // from here the start request may reach the host
		exec := &helperExecConn{message: message, target: target, request: request, events: make(chan ExecEvent, 256), done: make(chan struct{}), pending: make(map[string]chan helperFrame)}
		if err := exec.initialize(attachCtx); err != nil {
			return nil, err
		}
		return exec, nil
	}})
	var refused *errNotAdmitted
	if err != nil && (!requested.Load() || errors.As(err, &refused)) {
		return nil, &ExecNotStartedError{Cause: err}
	}
	if err != nil {
		return nil, err
	}
	exec, ok := connection.(ExecConn)
	if !ok {
		_ = connection.Close()
		return nil, ErrPeerTerminalInvalid
	}
	return exec, nil
}

func (c *helperExecConn) initialize(ctx context.Context) error {
	if c.request.OperationID == "" || len(c.request.Argv) == 0 || c.request.Timeout < 0 || c.request.Timeout > 24*time.Hour {
		return errors.New("invalid remote execution request")
	}
	action := "start"
	if c.request.FromSequence > 0 {
		action = "attach"
	}
	fields := map[string]any{
		"action": action, "operation_id": c.request.OperationID, "argv": c.request.Argv, "cwd": c.request.CWD,
		"environment": c.request.Environment, "timeout_ms": c.request.Timeout.Milliseconds(), "pty": c.request.PTY,
		"columns": c.request.Columns, "rows": c.request.Rows, "from_sequence": c.request.FromSequence,
	}
	if c.request.Record && action == "start" {
		fields["record"] = true
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	initial := initialHelperOutput{}
	frame, err := helperRequestSyncOperation(ctx, c.message, "exec.v1", c.request.OperationID, payload, &initial)
	if err != nil {
		return err
	}
	var response struct {
		Result struct {
			StreamID uint32 `json:"stream_id"`
			Snapshot struct {
				OperationID string      `json:"operation_id"`
				State       string      `json:"state"`
				Result      *ExecResult `json:"result"`
				ErrorCode   string      `json:"error_code"`
				Recording   *wire.State `json:"recording"`
			} `json:"snapshot"`
			LaunchWarnings []string `json:"launch_warnings"`
		} `json:"result"`
	}
	if json.Unmarshal(frame.Payload, &response) != nil || response.Result.StreamID == 0 || response.Result.Snapshot.OperationID != c.request.OperationID {
		return errors.New("helper returned an invalid execution attachment")
	}
	c.message = &initialOutputConnection{helperMessageConnection: c.message, frames: initial.frames}
	c.streamID = response.Result.StreamID
	started := ExecEvent{OperationID: c.request.OperationID, State: "started", Warnings: response.Result.LaunchWarnings}
	if snapshot := response.Result.Snapshot.Recording; snapshot != nil && snapshot.Valid() {
		started.Recording = snapshot
	}
	c.emit(started)
	c.readLoopDone = make(chan struct{})
	go c.readLoop()
	return nil
}

func helperRequestSyncOperation(ctx context.Context, message helperMessageConnection, capability, operationID string, payload json.RawMessage, initial *initialHelperOutput) (helperFrame, error) {
	requestID := helperID("request")
	frame := helperFrame{Type: "request", RequestID: requestID, Version: helperProtocolVersion, OperationID: operationID, Capability: capability, DeadlineMS: uint32(helperRequestTimeout / time.Millisecond), Payload: payload, SupportReference: supportref.FromContext(ctx)}
	if err := writeHelperFrame(ctx, message, frame); err != nil {
		// A stream refused before this write (its admission resolved first) never carried the request either.
		if err = native.TypedAdmissionRefusal(err); errors.Is(err, tailnet.ErrAdmission) {
			return helperFrame{}, &errNotAdmitted{cause: err}
		}
		return helperFrame{}, err
	}
	response, err := awaitHelperResponse(ctx, message, requestID, initial)
	var refused *errNotAdmitted
	if errors.As(err, &refused) {
		// The host refused the stream before reading the request (P-25): definitely not started. Wrapped as uncertain,
		// the code lookups (errors.As LocalAPICode, execStartUncertain) found the inner marker and retried for 40 s.
		return helperFrame{}, err
	}
	if err != nil {
		return helperFrame{}, &ExecStartUncertainError{Cause: err}
	}
	if response.RequestID != requestID {
		return helperFrame{}, errors.New("helper returned an unrelated execution response")
	}
	if response.Type == "error" {
		return helperFrame{}, decodeHelperError(response)
	}
	if response.Type != "response" {
		return helperFrame{}, errors.New("helper returned an invalid execution response")
	}
	return response, nil
}

func (c *helperExecConn) readLoop() {
	defer safego.Report()
	if c.readLoopDone != nil {
		defer close(c.readLoopDone)
	}
	defer close(c.events)
	for {
		kind, data, err := c.message.ReadMessage(context.Background())
		if err != nil {
			if c.terminalSeen.Load() {
				return
			}
			c.finish(1, errors.Join(ErrTransportLost, err))
			return
		}
		switch kind {
		case helperBinaryMessage:
			frame, decodeErr := protocol.DecodeTerminalOutput(data)
			if decodeErr != nil || frame.StreamID != c.streamID || len(frame.Data) < 9 || frame.Data[0] != 1 {
				c.finish(1, errors.Join(ErrTransportLost, errors.New("invalid execution output frame")))
				return
			}
			eventSequence := binary.BigEndian.Uint64(frame.Data[1:9])
			stream := "stdout"
			if frame.Channel == protocol.Stderr {
				stream = "stderr"
			}
			c.emit(ExecEvent{OperationID: c.request.OperationID, EventSequence: eventSequence, Stream: stream, Sequence: frame.StartSequence, Data: append([]byte(nil), frame.Data[9:]...)})
			if eventSequence > c.lastOutputSequence {
				c.lastOutputSequence = eventSequence
			}
			if c.pendingEnd != nil {
				pending := *c.pendingEnd
				if c.handleEnd(pending) {
					return
				}
			}
		case helperStructuredMessage:
			frame, decodeErr := decodeHelperFrame(data)
			if decodeErr != nil {
				c.finish(1, errors.Join(ErrTransportLost, decodeErr))
				return
			}
			if frame.Type == "heartbeat" {
				_ = writeHelperFrame(context.Background(), c.message, frame)
				continue
			}
			if frame.Type == "event" {
				if c.handleEnd(frame) {
					return
				}
				continue
			}
			if frame.Type == "error" && frame.RequestID == "stream" {
				remoteErr := decodeHelperError(frame)
				code := "exec_result_unavailable"
				var remote *helperRemoteError
				if errors.As(remoteErr, &remote) && remote.Code != "replay_gap" {
					code = remote.Code
				}
				c.emit(ExecEvent{OperationID: c.request.OperationID, State: "failed", ErrorCode: code})
				c.finish(1, &RemoteExecError{Code: code})
				return
			}
			c.pendingMu.Lock()
			response := c.pending[frame.RequestID]
			c.pendingMu.Unlock()
			if response != nil {
				response <- frame
			}
		}
	}
}

func (c *helperExecConn) handleEnd(frame helperFrame) bool {
	var event struct {
		Event              string      `json:"event"`
		OperationID        string      `json:"operation_id"`
		State              string      `json:"state"`
		Result             *ExecResult `json:"result"`
		ErrorCode          string      `json:"error_code"`
		Sequence           uint64      `json:"sequence"`
		LastOutputSequence uint64      `json:"last_output_sequence"`
	}
	if json.Unmarshal(frame.Payload, &event) != nil || event.Event != "exec_stream_end" || event.OperationID != c.request.OperationID {
		c.finish(1, errors.Join(ErrTransportLost, errors.New("invalid execution terminal event")))
		return true
	}
	if event.LastOutputSequence > c.lastOutputSequence {
		pending := frame
		c.pendingEnd = &pending
		return false
	}
	c.pendingEnd = nil
	c.terminalSeen.Store(true)
	c.emit(ExecEvent{OperationID: event.OperationID, EventSequence: event.Sequence, State: event.State, Result: event.Result, ErrorCode: event.ErrorCode})
	code := 0
	if event.Result != nil {
		code = terminalprotocol.ExitCode(event.Result.Code, event.Result.Signal)
	}
	if event.State == "failed" || event.State == "canceled" {
		c.finish(code, &RemoteExecError{Code: firstNonEmptyExec(event.ErrorCode, event.State)})
	} else {
		c.finish(code, nil)
	}
	return true
}

func (c *helperExecConn) emit(event ExecEvent) {
	select {
	case c.events <- event:
	case <-c.done:
	}
}

func (c *helperExecConn) control(action string, values map[string]any) error {
	requestID, frame, err := c.controlFrame(action, values)
	if err != nil {
		return err
	}
	response := make(chan helperFrame, 1)
	c.pendingMu.Lock()
	c.pending[requestID] = response
	c.pendingMu.Unlock()
	defer func() {
		c.pendingMu.Lock()
		delete(c.pending, requestID)
		c.pendingMu.Unlock()
	}()
	if err := c.writeControl(context.Background(), frame); err != nil {
		return err
	}
	return c.controlOutcome(action, response)
}

// controlOutcome waits for the helper's answer to a control request. An answer that was really received wins over a
// closed connection or the timeout: the read loop answers and may finish right after, so both are ready and a random
// pick would report a delivered control as failed or uncertain.
func (c *helperExecConn) controlOutcome(action string, response <-chan helperFrame) error {
	answer := func(frame helperFrame) error {
		if frame.Type == "error" {
			return decodeHelperError(frame)
		}
		return nil
	}
	select {
	case frame := <-response:
		return answer(frame)
	case <-c.done:
		if frame, ok := readyFrame(response); ok {
			return answer(frame)
		}
		if action == "cancel" && c.terminalSeen.Load() {
			if c.exitErr == nil {
				return nil
			}
			if remote, ok := c.exitErr.(*RemoteExecError); ok && (remote.Code == "exec_canceled" || remote.Code == "exec_timeout") {
				return nil
			}
		}
		return c.waitError()
	case <-time.After(helperRequestTimeout):
		if frame, ok := readyFrame(response); ok {
			return answer(frame)
		}
		return errors.New("helper execution control outcome is uncertain")
	}
}

// readyFrame is an answer that has already arrived, without waiting.
func readyFrame(response <-chan helperFrame) (helperFrame, bool) {
	select {
	case frame := <-response:
		return frame, true
	default:
		return helperFrame{}, false
	}
}

func (c *helperExecConn) controlFrame(action string, values map[string]any) (string, helperFrame, error) {
	values["action"], values["operation_id"] = action, c.request.OperationID
	payload, err := json.Marshal(values)
	if err != nil {
		return "", helperFrame{}, err
	}
	requestID := helperID("request")
	frame := helperFrame{Type: "request", RequestID: requestID, Version: helperProtocolVersion, OperationID: c.request.OperationID, Capability: "exec.v1", DeadlineMS: uint32(helperRequestTimeout / time.Millisecond), Payload: payload}
	return requestID, frame, nil
}

func (c *helperExecConn) writeControl(ctx context.Context, frame helperFrame) error {
	c.writeMu.Lock()
	err := writeHelperFrame(ctx, c.message, frame)
	c.writeMu.Unlock()
	return err
}

func (c *helperExecConn) Events() <-chan ExecEvent { return c.events }

func (c *helperExecConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	for len(c.readPending) == 0 {
		event, ok := <-c.events
		if !ok {
			return 0, io.EOF
		}
		c.readPending = append(c.readPending, event.Data...)
	}
	n := copy(p, c.readPending)
	c.readPending = c.readPending[n:]
	return n, nil
}

// ExecInputChunkBytes is the most stdin one exec input frame carries (the frame limit).
const ExecInputChunkBytes = protocol.MaxTerminalInputBytes

// Write sends p in frames of up to ExecInputChunkBytes, each zstd-compressed when that pays (as output is). The
// frames are not acknowledged: QUIC flow control bounds what is in flight.
func (c *helperExecConn) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		size := min(len(p), ExecInputChunkBytes)
		c.writeMu.Lock()
		// The frame sequence is the stdin byte offset of the chunk + 1 (the host drops what it already received).
		sequence := c.request.InputOffset + c.inputOffset.Load() + 1
		message, err := protocol.EncodeTerminalInputAdaptive(protocol.TerminalInputFrame{StreamID: c.streamID, Sequence: sequence, Data: p[:size]}, nil)
		if err == nil {
			err = c.message.WriteMessage(context.Background(), helperBinaryMessage, message)
		}
		if err == nil {
			c.inputOffset.Add(uint64(size))
		}
		c.writeMu.Unlock()
		if err != nil {
			return written, err
		}
		written += size
		p = p[size:]
	}
	return written, nil
}

func (c *helperExecConn) CloseWrite() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	// EOF belongs to the ordered input stream. An independent control request
	// can arrive before buffered stdin on another QUIC stream.
	frame, err := protocol.EncodeTerminalEOF(protocol.TerminalEOFFrame{
		StreamID: c.streamID, Sequence: c.request.InputOffset + c.inputOffset.Load() + 1,
	}, nil)
	if err != nil {
		return err
	}
	return c.message.WriteMessage(ctx, helperBinaryMessage, frame)
}
func (c *helperExecConn) Cancel() error { return c.control("cancel", map[string]any{}) }
func (c *helperExecConn) Signal(signal string) error {
	return c.control("signal", map[string]any{"signal": signal})
}
func (c *helperExecConn) Resize(rows, cols uint16) error {
	if rows == 0 || cols == 0 {
		return nil
	}
	message := make([]byte, 17)
	message[0] = 4
	binary.BigEndian.PutUint32(message[1:5], c.streamID)
	binary.BigEndian.PutUint16(message[5:7], cols)
	binary.BigEndian.PutUint16(message[7:9], rows)
	binary.BigEndian.PutUint64(message[9:17], c.resizeSeq.Add(1))
	c.writeMu.Lock()
	err := c.message.WriteMessage(context.Background(), helperBinaryMessage, message)
	c.writeMu.Unlock()
	return err
}
func (c *helperExecConn) Close() error {
	c.closeOnce.Do(func() {
		// Finish first so a full event queue cannot prevent carrier shutdown.
		c.finish(1, ErrTransportLost)
		cancelCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		var closeOnce sync.Once
		var closeErr error
		closeMessage := func() { closeOnce.Do(func() { closeErr = c.message.Close() }) }
		callbackDone := make(chan struct{})
		stop := context.AfterFunc(cancelCtx, func() { defer close(callbackDone); closeMessage() })
		var frameErr error
		if !c.terminalSeen.Load() {
			var frame helperFrame
			_, frame, frameErr = c.controlFrame("cancel", map[string]any{})
			if frameErr == nil {
				frameErr = c.writeControl(cancelCtx, frame)
			}
		}
		if !stop() {
			<-callbackDone
		}
		closeMessage()
		c.closeErr = errors.Join(frameErr, closeErr)
		if c.readLoopDone != nil {
			<-c.readLoopDone
		}
	})
	return c.closeErr
}
func (c *helperExecConn) Detach() error {
	c.closeOnce.Do(func() {
		c.finish(1, ErrTransportLost)
		c.closeErr = abortMessage(c.message)
		if c.readLoopDone != nil {
			<-c.readLoopDone
		}
	})
	return c.closeErr
}
func (c *helperExecConn) Wait() (int, error) {
	<-c.done
	return c.exitCode, c.exitErr
}
func (c *helperExecConn) finish(code int, err error) {
	c.finishOnce.Do(func() {
		c.exitCode, c.exitErr = code, err
		close(c.done)
	})
}
func (c *helperExecConn) waitError() error {
	if c.exitErr != nil {
		return c.exitErr
	}
	return io.EOF
}

func firstNonEmptyExec(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return "remote execution failed"
}
