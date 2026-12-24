package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

func (s *Server) startRequest(frame protocol.Frame, writer *lockedWriter, authorizer Authorizer, connectionCtx context.Context, conn Connection, terminalState *terminalConnectionState) {
	select {
	case s.sem <- struct{}{}:
	default:
		s.recordOperation("protocol", "rejected")
		// A busy host, not a ceiling: "unavailable" is retried by every client. resource_limit read as the 256-terminal
		// ceiling and ended the open (F21-164: 2 of 100 opens at 3/s while ~48 slow opens held the 32 slots).
		_ = writer.write(errorFrame(frame.RequestID, "unavailable", "operation concurrency limit reached", true))
		return
	}
	// Admission and wg.Add happen under s.mu with the stopped check, so Shutdown's wg.Wait never races an Add
	// (tailscale ssh/tailssh/tailssh.go attachSessionToConnIfNotShutdown).
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		<-s.sem
		diagnosticlog.TryInfo("request refused", "stage", "server_stopping", "capability", frame.Capability)
		_ = writer.write(errorFrame(frame.RequestID, "unavailable", "server is stopping", true))
		return
	}
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		// The slot is freed before the final frame: a client that sends its next request as soon as it
		// reads this response must not meet the limit with an operation that has already answered.
		var release sync.Once
		defer release.Do(func() { <-s.sem })
		respond := func(f protocol.Frame) error {
			release.Do(func() { <-s.sem })
			return writer.write(f)
		}
		deadline := time.Duration(frame.DeadlineMS) * time.Millisecond
		if deadline > s.config.MutationDeadline {
			deadline = s.config.MutationDeadline
		}
		operationParent := s.ctx
		if frame.Capability == "config.compare.v1" {
			operationParent = connectionCtx
		}
		opCtx, cancel := context.WithTimeout(supportref.WithContext(operationParent, frame.SupportReference), deadline)
		authorization, err := authorizer.Authorize(opCtx, frame)
		if err != nil {
			if reportAuthorizationFailure(opCtx, err) {
				diagnosticlog.TryInfo("request refused", "stage", "authorization_unavailable", "capability", frame.Capability)
				_ = respond(errorFrame(frame.RequestID, "unavailable", "authorization is temporarily unavailable", true))
			} else {
				_ = respond(errorFrame(frame.RequestID, "not_found_or_forbidden", "resource was not found or is not available", false))
			}
			cancel()
			return
		}
		if authorization.JournalBinding == "" {
			cancel()
			s.recordOperation("auth", "rejected")
			_ = respond(errorFrame(frame.RequestID, "not_found_or_forbidden", "resource was not found or is not available", false))
			return
		}
		journalOperationID := requestJournalOperationID(frame)
		activeKey := operationKey(authorization.JournalBinding, journalOperationID)
		owner, ok := s.registerOperation(activeKey, cancel)
		if !ok {
			cancel()
			diagnosticlog.TryInfo("request refused", "stage", "operation_registration_refused", "capability", frame.Capability)
			_ = respond(errorFrame(frame.RequestID, "unavailable", "server is stopping", true))
			return
		}
		defer func() {
			if owner {
				s.unregisterOperation(activeKey)
			}
			cancel()
		}()
		journalRequest, err := json.Marshal(struct {
			Binding    string          `json:"binding"`
			Capability string          `json:"capability"`
			Payload    json.RawMessage `json:"payload"`
		}{Binding: authorization.JournalBinding, Capability: frame.Capability, Payload: frame.Payload})
		if err != nil {
			_ = respond(errorFrame(frame.RequestID, "invalid_request", "invalid operation", false))
			return
		}
		execute := func(ctx context.Context) operation.Outcome {
			if handler, ok := s.config.Handler.(OperationHandler); ok {
				return handler.HandleOperation(ctx, authorization, frame.Capability, frame.OperationID, frame.Payload)
			}
			return s.config.Handler.Handle(ctx, authorization, frame.Capability, frame.Payload)
		}
		var outcome operation.Outcome
		var replay bool
		// Inspector results carry captured traffic, machine channel results file names, terminal details and history what a shell shows, and a resume attach its secret:
		// none is journaled. A file upload's stream belongs to its connection, so a replayed answer would name none.
		resuming := authorization.Resume != nil && !authorization.Resume.resumed.Load()
		if frame.Capability == "config.compare.v1" || frame.Capability == "inspector.v1" || frame.Capability == recording.Capability || frame.Capability == machinechannel.Capability || frame.Capability == terminaldetails.Capability || terminalCleanupRequest(frame) || terminalAction(frame) == "history" || browserStreamRequest(frame) || resuming {
			outcome = execute(opCtx)
		} else if repeatableTerminalRequest(frame) {
			outcome, replay, err = s.repeatable.Execute(opCtx, journalOperationID, journalRequest, execute)
		} else {
			outcome, replay, err = s.config.Journal.Execute(opCtx, journalOperationID, journalRequest, execute)
		}
		if err != nil {
			code := operationErrorCode(err)
			s.recordOperation(componentForCapability(frame.Capability), metricResult(code, false))
			_ = respond(errorFrame(frame.RequestID, code, operationErrorMessage(code), errors.Is(err, context.DeadlineExceeded)))
			return
		}
		if resuming {
			// A refused resume falls back to the grant path; this says which check refused it.
			diagnosticlog.TryInfo("terminal resume", "stage", "executed", "reason", outcome.ErrorCode)
		}
		if outcome.ErrorCode != "" {
			s.recordOperation(componentForCapability(frame.Capability), metricResult(outcome.ErrorCode, false))
			_ = respond(errorFrameWithDetails(frame.RequestID, outcome.ErrorCode, "operation failed", transientOutcome(outcome.ErrorCode), outcome.Result))
			return
		}
		stream, hasStream, streamErr := s.openStream(connectionCtx, authorization, frame, outcome, replay)
		if streamErr != nil {
			if resuming {
				errorreport.Current().ObserveFailure(connectionCtx, "paperboat-daemon", "sessions", "resume_stream_open", "terminal_resume_failed", streamErr)
			}
			reportStreamOpenFailure(connectionCtx, frame.Capability, streamErr)
			diagnosticlog.TryInfo("request refused", "stage", "output_stream_open_failed", "capability", frame.Capability)
			_ = respond(errorFrame(frame.RequestID, "unavailable", "output stream could not be opened", true))
			return
		}
		s.recordOperation(componentForCapability(frame.Capability), metricResult("", replay))
		var streamID uint32
		if hasStream {
			streamID, streamErr = terminalState.bind(authorization, frame, outcome)
			if streamErr != nil {
				reportStreamCloseFailure(connectionCtx, frame.Capability, stream.Close())
				_ = respond(errorFrame(frame.RequestID, "invalid_request", "terminal stream could not be bound", false))
				return
			}
			if upload, ok := stream.(*browserUpload); ok {
				terminalState.receive(streamID, upload)
			}
			var resumeSecret []byte
			if issued, ok := stream.(*terminalOutputStream); ok {
				resumeSecret, issued.resumeSecret = issued.resumeSecret, nil
			}
			outcome.Result, streamErr = addStreamID(outcome.Result, streamID, resumeSecret)
			if streamErr != nil {
				terminalState.remove(streamID)
				reportStreamCloseFailure(connectionCtx, frame.Capability, stream.Close())
				diagnosticlog.TryInfo("request refused", "stage", "terminal_stream_id_failed", "capability", frame.Capability)
				_ = respond(errorFrame(frame.RequestID, "unavailable", "terminal stream could not be opened", true))
				return
			}
		}
		responsePayload, _ := json.Marshal(struct {
			Result json.RawMessage `json:"result"`
			Replay bool            `json:"replay"`
		}{Result: outcome.Result, Replay: replay})
		if err := respond(protocol.Frame{Type: "response", RequestID: frame.RequestID, Version: protocol.ProtocolVersion, OperationID: frame.OperationID, Payload: responsePayload}); err != nil {
			if sessionID, ok := freshTerminalCreate(frame, outcome, replay); ok {
				s.closeUndeliveredCreate(sessionID, authorization)
			}
			if hasStream {
				terminalState.remove(streamID)
				reportStreamCloseFailure(connectionCtx, frame.Capability, stream.Close())
			}
			return
		}
		if hasStream {
			s.wg.Add(1)
			go s.stream(connectionCtx, writer, conn, stream, terminalState, streamID, frame.Capability)
		}
	}()
}

// Close/delete establish an idempotent state on an exact session ID. Caching a
// transient refusal permanently strands server retries in "closing". Keep the
// journal for operations whose effects cannot safely be repeated.
func terminalCleanupRequest(frame protocol.Frame) bool {
	action := terminalAction(frame)
	return action == "close" || action == "delete"
}

// A read or an attach may run again after a host runtime restart: the attach ends with its connection.
func repeatableTerminalRequest(frame protocol.Frame) bool {
	switch terminalAction(frame) {
	case "list", "get", "snapshot", "cursor", "attach", "replay":
		return true
	}
	return false
}

func terminalAction(frame protocol.Frame) string {
	var request struct {
		Action string `json:"action"`
	}
	if frame.Capability != "terminal.v1" || json.Unmarshal(frame.Payload, &request) != nil {
		return ""
	}
	return request.Action
}

func requestJournalOperationID(frame protocol.Frame) string {
	if frame.Capability != "exec.v1" || frame.RequestID == "" {
		return frame.OperationID
	}
	var request struct {
		Action string `json:"action"`
	}
	if json.Unmarshal(frame.Payload, &request) != nil || request.Action == "start" || request.Action == "" {
		return frame.OperationID
	}
	digest := sha256.Sum256([]byte(frame.OperationID + "\x00" + frame.RequestID))
	return "op_exec_control_" + hex.EncodeToString(digest[:16])
}

func (s *Server) stream(ctx context.Context, writer *lockedWriter, conn Connection, stream OutputStream, state *terminalConnectionState, streamID uint32, capability string) {
	defer safego.Report()
	defer s.wg.Done()
	defer state.remove(streamID)
	var streamFailure error
	failureStage := "delivery"
	defer func() {
		if closeErr := stream.Close(); closeErr != nil {
			if streamFailure == nil {
				streamFailure = closeErr
				failureStage = "lifecycle"
			} else {
				streamFailure = errors.Join(streamFailure, closeErr)
			}
		}
		reportStreamFailure(ctx, capability, failureStage, streamFailure)
	}()
	for {
		frame, err := stream.Next(ctx)
		if err != nil {
			var streamEvent *StreamEvent
			if errors.As(err, &streamEvent) {
				if writeErr := writer.write(protocol.Frame{Type: "event", RequestID: "stream", Version: protocol.ProtocolVersion, Capability: capability, Payload: streamEvent.Payload}); writeErr != nil {
					streamFailure = writeErr
					return
				}
				continue
			}
			var streamEnd *StreamEnd
			if errors.As(err, &streamEnd) {
				if capability == "config.compare.v1" {
					streamEnd.Payload, _ = addStreamID(streamEnd.Payload, streamID, nil)
				}
				_ = writer.write(protocol.Frame{Type: "event", RequestID: "stream", Version: protocol.ProtocolVersion, Capability: capability, Payload: streamEnd.Payload})
				return
			}
			var streamError *StreamError
			if errors.As(err, &streamError) {
				if streamError.Cause != nil {
					streamFailure = err
				}
				_ = writer.write(errorFrameWithDetails("stream", streamError.Code, "output stream closed", false, streamError.Details))
				if closer, ok := conn.(ProtocolCloser); ok {
					_ = closer.CloseProtocol(streamError.CloseCode, streamError.Code)
				} else {
					_ = conn.Close()
				}
				return
			}
			streamFailure = err
			if ctx.Err() == nil && !errors.Is(err, ErrStreamClosed) {
				_ = conn.Close()
			}
			return
		}
		started := time.Now()
		writeErr := writer.writeTerminalOutput(streamID, frame)
		if frame.Release != nil {
			frame.Release()
		}
		if writeErr != nil {
			streamFailure = writeErr
			_ = conn.Close()
			return
		}
		if metrics, ok := s.config.Metrics.(terminalMetricRecorder); ok {
			metrics.RecordTerminalStage("pty_to_socket", time.Since(started), len(frame.Data))
		}
	}
}

type helloPayload struct {
	MinVersion   string   `json:"min_version"`
	MaxVersion   string   `json:"max_version"`
	Capabilities []string `json:"capabilities"`
}

func (p helloPayload) validate() error {
	if p.MinVersion == "" || p.MaxVersion == "" || len(p.Capabilities) > 64 {
		return ErrHandshakeRequired
	}
	seen := make(map[string]bool, len(p.Capabilities))
	for _, capability := range p.Capabilities {
		if seen[capability] {
			return ErrHandshakeRequired
		}
		seen[capability] = true
	}
	return nil
}

func (s *Server) recordOperation(component, result string) {
	if s.config.Metrics != nil {
		_ = s.config.Metrics.Record("paperboat_runtime_operations_total", 1, map[string]string{"component": component, "result": result})
	}
}

func componentForCapability(capability string) string {
	switch capability {
	case "terminal.v1":
		return "session"
	case "update.tuf.v1":
		return "update"
	default:
		return "protocol"
	}
}

func metricResult(code string, replay bool) string {
	if replay {
		return "replayed"
	}
	switch code {
	case "":
		return "ok"
	case "operation_id_conflict", "input_id_conflict":
		return "conflict"
	case "operation_canceled":
		return "canceled"
	case "deadline_exceeded":
		return "deadline"
	case "unavailable", "operation_uncertain", "storage_unavailable", "resource_limit":
		return "unavailable"
	default:
		return "rejected"
	}
}

// transientOutcome marks failures with no authoritative cause, such as a session owner restarting during an
// update activation, so a reconnecting client keeps retrying instead of ending the terminal (mosh and
// EternalTerminal retry until the server answers).
func transientOutcome(code string) bool {
	switch code {
	case "unavailable", "terminal_create_failed", "update_in_progress", "deadline_exceeded":
		return true
	}
	return false
}
