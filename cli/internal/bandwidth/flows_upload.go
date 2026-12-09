package bandwidth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
)

// The flow log has its own small state file and its own POST: a flow bug can neither refuse the usage state nor
// hold back a billing report (L11 DESIGN B3, Fable review 7).
const flowStateName = "native-flows.json"
const maxFlowStateBytes = 2 << 20

// maxFlowBatches bounds one upload: the caps hold at most 2048 + 512 pending flows, ten batches of MaxFlows.
const maxFlowBatches = 16

// loadFlows restores the persisted flow log, whose open flows end host_restarted. A missing file is an empty log;
// an unreadable, oversized or corrupt one starts empty and is counted as dropped, never a reason to refuse to open.
func (r *Recorder) loadFlows() {
	info, err := os.Lstat(r.flowsPath)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("flow state is not a regular file")
	}
	var state flowState
	var body []byte
	var file *os.File
	if err == nil {
		file, err = os.Open(r.flowsPath)
	}
	if err == nil {
		body, err = io.ReadAll(io.LimitReader(file, maxFlowStateBytes+1))
		err = errors.Join(err, file.Close())
	}
	if err == nil && len(body) > maxFlowStateBytes {
		err = errors.New("flow state exceeds storage limit")
	}
	if err == nil {
		err = json.Unmarshal(body, &state)
	}
	if err != nil {
		diagnosticlog.TryWarn("native flow log state unreadable, starting empty", "stage", "diagnostic_storage")
		state = flowState{}
		state.Dropped = 1
	}
	r.flowsImport(state)
}

// persistFlows writes the flow log to its own file (0600, atomic). An over-cap log is not written: the last file
// stays and the in-memory log keeps uploading.
func (r *Recorder) persistFlows() error {
	value, err := json.Marshal(r.flowsExport())
	if err != nil {
		return err
	}
	if len(value) > maxFlowStateBytes {
		return errors.New("flow state exceeds storage limit")
	}
	return atomicfile.Write(r.flowsPath, value, atomicfile.CurrentOwnerOptions(0o600))
}

// closeFlows saves the flow log at shutdown. A failure is logged, never returned: the usage state decides shutdown.
func (r *Recorder) closeFlows() {
	if err := r.persistFlows(); err != nil {
		diagnosticlog.TryWarn("native flow log state not saved", "stage", "diagnostic_storage")
	}
}

// flowsDue reports whether the flush loop sends the flow log now: something changed, and this is the first send
// or batchInterval has passed since the last one that got through.
func (r *Recorder) flowsDue(now time.Time) bool {
	return r.flowsDirty() && (r.flowsSent.IsZero() || now.Sub(r.flowsSent) >= batchInterval)
}

// flushFlows uploads pending flows in batches of nativeflow.MaxFlows; each receipt drops what the server took or
// refused. A failed POST keeps everything for the next tick, like the usage report. Only the flush loop calls it.
func (r *Recorder) flushFlows(ctx context.Context, now time.Time) (err error) {
	defer func() { err = errors.Join(err, r.persistFlows()) }()
	for range maxFlowBatches {
		flows, dropped, token := r.flowsPending(nativeflow.MaxFlows)
		if len(flows) == 0 && dropped == 0 {
			break
		}
		receipt, err := r.sink.ReportNativeFlows(ctx, nativeflow.Batch{Flows: flows, Dropped: dropped})
		if err != nil {
			return recorderFailure{"control_request", err}
		}
		rejected := make([]int, 0, len(receipt.Rejected))
		for _, i := range receipt.Rejected {
			if i >= 0 && i < len(flows) {
				rejected = append(rejected, i)
			}
		}
		if len(rejected) > 0 {
			diagnosticlog.TryWarn("native flows refused by the server", "count", len(rejected))
		}
		r.flowsAck(token, rejected)
		if len(flows) == 0 {
			break // a dropped-only batch is sent once per upload
		}
	}
	r.flowsSent = now
	return nil
}

// uploadFlows runs one flow upload from the flush loop; a failure is logged once until an upload gets through.
func (r *Recorder) uploadFlows(ctx context.Context, now time.Time) {
	request, stop := context.WithTimeout(ctx, 5*time.Second)
	err := r.flushFlows(request, now)
	stop()
	if ctx.Err() != nil {
		return
	}
	if err != nil && !r.flowsFailing {
		diagnosticlog.TryWarn("native flow log upload failed", "stage", stageOf(err))
	}
	r.flowsFailing = err != nil
}

func stageOf(err error) string {
	var failure recorderFailure
	if errors.As(err, &failure) {
		return failure.stage
	}
	return "diagnostic_storage"
}

func flowStatePath(usagePath string) string {
	return filepath.Join(filepath.Dir(usagePath), flowStateName)
}
