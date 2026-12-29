package server

import (
	"context"
	"encoding/json"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/execprocess"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordingcontrol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	"time"
)

type execRequest struct {
	Action       string            `json:"action"`
	OperationID  string            `json:"operation_id"`
	Argv         []string          `json:"argv,omitempty"`
	CWD          string            `json:"cwd,omitempty"`
	Environment  map[string]string `json:"environment,omitempty"`
	TimeoutMS    uint32            `json:"timeout_ms,omitempty"`
	PTY          bool              `json:"pty,omitempty"`
	Columns      uint16            `json:"columns,omitempty"`
	Rows         uint16            `json:"rows,omitempty"`
	FromSequence uint64            `json:"from_sequence,omitempty"`
	Data         []byte            `json:"data,omitempty"`
	Signal       string            `json:"signal,omitempty"`
	// Record (start) is pb exec --record: record this run, if the team lets this person start recordings.
	Record bool `json:"record,omitempty"`
}

// ExecEnd is one finished execution a peer started. A standing-rule exec makes no control-plane request, so the host
// queues its end (outcome, exit code, duration) for the audit log, as it does an SSH session's (Teleport's session.end).
type ExecEnd struct {
	AccountID, EndpointID, OperationID string
	Offline                            bool
	Snapshot                           execprocess.Snapshot
}

// ExecEndRecorder queues an ExecEnd; it must not block for long.
type ExecEndRecorder func(ExecEnd)

func (d *Dispatcher) exec(ctx context.Context, authorization Authorization, payload json.RawMessage) operation.Outcome {
	if d.config.Exec == nil {
		return failure("capability_required")
	}
	var request execRequest
	if decodeStrict(payload, &request) != nil || request.OperationID == "" {
		return failure("invalid_request")
	}
	switch request.Action {
	case "start":
		accountID := authorization.AccountID
		if accountID == "" {
			accountID = authorization.UserID
		}
		caller := recordingCaller(authorization, accountID)
		caller.Exec = true
		ctx, refusal := d.execRecording(ctx, caller, request.Record)
		if refusal != "" {
			// A retried start of a run that already started replays it: the policy may have changed in between.
			if _, err := d.config.Exec.Get(request.OperationID); err != nil {
				return failure(refusal)
			}
		}
		execution, replay, err := d.config.Exec.Start(ctx, execprocess.Request{OperationID: request.OperationID, Argv: request.Argv, CWD: request.CWD, Environment: request.Environment, Timeout: time.Duration(request.TimeoutMS) * time.Millisecond, PTY: request.PTY, Dimensions: pty.Dimensions{Columns: request.Columns, Rows: request.Rows}})
		if err != nil {
			return execResult(nil, err)
		}
		if !replay && d.config.RecordExecEnd != nil {
			// Only the attachment that started it records the end; reattaches and replays name the same execution.
			end := ExecEnd{AccountID: accountID, EndpointID: authorization.ClientID, OperationID: request.OperationID, Offline: authorization.Offline}
			go func() {
				end.Snapshot, _ = execution.Wait(context.Background()) // an execution always ends (exit, timeout, linger, shutdown)
				d.config.RecordExecEnd(end)
			}()
		}
		return execAttachmentResult(ctx, execution, replay)
	case "attach":
		execution, err := d.config.Exec.Get(request.OperationID)
		if err != nil {
			return execResult(nil, err)
		}
		return execAttachmentResult(ctx, execution, true)
	case "status":
		execution, err := d.config.Exec.Get(request.OperationID)
		if err != nil {
			return execResult(nil, err)
		}
		return result(execution.Snapshot())
	case "input":
		execution, err := d.config.Exec.Get(request.OperationID)
		if err == nil {
			_, err = execution.Write(request.Data)
		}
		return execResult(struct{}{}, err)
	case "signal":
		execution, err := d.config.Exec.Get(request.OperationID)
		if err == nil {
			err = execution.Signal(pty.Signal(request.Signal))
		}
		return execResult(struct{}{}, err)
	case "resize":
		execution, err := d.config.Exec.Get(request.OperationID)
		if err == nil {
			err = execution.Resize(pty.Dimensions{Columns: request.Columns, Rows: request.Rows})
		}
		return execResult(struct{}{}, err)
	case "cancel":
		execution, err := d.config.Exec.Get(request.OperationID)
		if err == nil {
			cancelCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err = execution.Cancel(cancelCtx)
			cancel()
		}
		return execResult(struct{}{}, err)
	default:
		return failure("invalid_request")
	}
}

// execRecording asks the recording controller whether this run, or with --record this terminal, is recorded and carries
// its answer beside the start; a refused --record is the typed refusal of pb recordings start, and nothing starts.
func (d *Dispatcher) execRecording(ctx context.Context, caller recordingcontrol.Caller, manual bool) (context.Context, string) {
	if d.config.Recordings == nil {
		if manual {
			return ctx, recording.ErrorUnavailable
		}
		return ctx, ""
	}
	request, err := d.config.Recordings.ExecRecording(caller, manual)
	if err != nil {
		return ctx, recordingcontrol.Code(err)
	}
	return recordings.WithRequest(ctx, request), ""
}

func execAttachmentResult(ctx context.Context, execution execprocess.ExecutionService, replay bool) operation.Outcome {
	snapshot, err := execution.WaitStarted(ctx)
	if err != nil {
		return execResult(nil, err)
	}
	return result(struct {
		Snapshot execprocess.Snapshot `json:"snapshot"`
		Replay   bool                 `json:"replay"`
	}{snapshot, replay})
}
