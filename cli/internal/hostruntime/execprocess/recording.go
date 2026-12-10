package execprocess

import (
	"context"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

type recordingContextKey struct{}

// WithRecording asks the owner to record the command this context starts, as the recording controller decided. It
// travels beside the Request, never in it: a start is idempotent on its request, and a replayed start records nothing.
func WithRecording(ctx context.Context, request *recordings.StartRequest) context.Context {
	if request == nil {
		return ctx
	}
	return context.WithValue(ctx, recordingContextKey{}, request)
}

func RecordingRequest(ctx context.Context) *recordings.StartRequest {
	request, _ := ctx.Value(recordingContextKey{}).(*recordings.StartRequest)
	return request
}

// startRecording opens a new execution's recording before its process starts, so it holds the first output.
func (e *Execution) startRecording(request recordings.StartRequest) error {
	service := e.manager.config.Recordings
	if service == nil {
		return recordings.ErrStopped
	}
	r, err := service.StartExec(recordings.Exec{OperationID: e.request.OperationID, Argv: e.request.Argv, CWD: e.request.CWD,
		PTY: e.request.PTY, Columns: e.request.Dimensions.Columns, Rows: e.request.Dimensions.Rows}, request)
	if err != nil {
		diagnosticlog.TryWarn("an exec recording could not start", "trigger", request.Trigger)
		return err
	}
	e.recording.Store(r)
	return nil
}

func (e *Execution) recordingState() *recordings.State {
	if r := e.recording.Load(); r != nil {
		state := r.State()
		return &state
	}
	return nil
}

// endRecording closes the recording with how the command ended; it runs before the end is visible to anyone.
func (e *Execution) endRecording(state State, result Result, code string) {
	r := e.recording.Load()
	if r == nil {
		return
	}
	exitCode := result.Code
	marker, exit := "exited "+strconv.Itoa(result.Code), &exitCode
	switch {
	case code == "exec_timeout":
		marker = "timed out"
	case state == StateSignaled:
		marker = "killed " + result.Signal
	case state == StateCanceled:
		marker = "canceled"
	case state == StateFailed:
		marker, exit = "failed", nil
	}
	r.End(time.Now(), marker, exit)
}

// StopRecording ends a running command's recording (its team stopped recording); the command goes on.
func (m *Manager) StopRecording(operationID string) error {
	if m.config.Recordings == nil {
		return ErrNotFound
	}
	_, err := m.config.Recordings.StopExec(operationID, wire.ReasonPolicy)
	return err
}

func (m *RemoteManager) StopRecording(operationID string) error {
	_, err := m.invokeBounded("stop_recording", remoteRequest{OperationID: operationID})
	return err
}
