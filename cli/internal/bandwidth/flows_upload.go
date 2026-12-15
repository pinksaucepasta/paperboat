package bandwidth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
)

// The flow log has its own small state file and its own POST: a flow bug can neither refuse the usage state nor
// hold back a billing report (L11 DESIGN B3, Fable review 7).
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
		// Starts empty: the flows it held are lost (counted as dropped).
		r.flowsReport.Fail(context.Background(), "diagnostic_storage", err)
		state = flowState{}
		state.Dropped = 1
	}
	r.flowsImport(state)
}

// persistFlows writes the flow log to its own file (0600, atomic) when it changed since the last write: a failing
// upload retries every tick and must not rewrite an unchanged file each time. An over-cap log is not written: the
// last file stays and the in-memory log keeps uploading.
func (r *Recorder) persistFlows() error {
	value, err := json.Marshal(r.flowsExport())
	if err != nil {
		return err
	}
	if bytes.Equal(value, r.flowsSaved) {
		return nil
	}
	if len(value) > maxFlowStateBytes {
		return errors.New("flow state exceeds storage limit")
	}
	if err := atomicfile.Write(r.flowsPath, value, atomicfile.CurrentOwnerOptions(0o600)); err != nil {
		return err
	}
	r.flowsSaved = value
	return nil
}

// closeFlows saves the flow log at shutdown. A failure is logged, never returned: the usage state decides shutdown.
func (r *Recorder) closeFlows() {
	if err := r.persistFlows(); err != nil {
		r.flowsReport.Fail(context.Background(), "diagnostic_storage", err)
	}
}

// flowsDue reports whether the flush loop sends the flow log now: the back-off after a failed upload (retryWait) has
// passed, something changed, and this is the first send or batchInterval has passed since the last one that got through.
func (r *Recorder) flowsDue(now time.Time) bool {
	return !now.Before(r.flowsRetryAt) && r.flowsDirty() && (r.flowsSent.IsZero() || now.Sub(r.flowsSent) >= batchInterval)
}

// flushFlows uploads pending flows and saves what is left. The upload counts as sent only when the save also worked,
// so a failed save is tried again on the next tick. Only the flush loop calls it.
func (r *Recorder) flushFlows(ctx context.Context, now time.Time) error {
	err := r.sendFlows(ctx)
	if err != nil {
		r.flowsFailures++
		r.flowsRetryAt = time.Now().Add(retryWait(err, r.flowsFailures)) // from the answer, not the tick: the uploads before it took time
	} else {
		r.flowsFailures, r.flowsRetryAt = 0, time.Time{}
	}
	if saveErr := r.persistFlows(); saveErr != nil {
		return errors.Join(err, saveErr)
	}
	if err == nil {
		r.flowsSent = now
	}
	return err
}

// sendFlows uploads pending flows in batches of nativeflow.MaxFlows; each receipt drops what the server took or
// refused. A failed POST keeps everything for the next try, like the usage report.
func (r *Recorder) sendFlows(ctx context.Context) error {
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
			// Refused flows are dropped: the evidence is lost, so this upload is no recovery.
			r.flowsRefused = true
			r.flowsReport.Fail(ctx, "delivery", errFlowsRefused)
		}
		r.flowsAck(token, rejected)
		if len(flows) == 0 {
			break // a dropped-only batch is sent once per upload
		}
	}
	return nil
}

// errFlowsRefused is an upload whose receipt refused some of its flows.
var errFlowsRefused = errors.New("native flows refused by the server")

// uploadFlows runs one flow upload from the flush loop; a failure is reported once until an upload gets through.
func (r *Recorder) uploadFlows(ctx context.Context, now time.Time) {
	r.flowsRefused = false
	request, stop := context.WithTimeout(ctx, 5*time.Second)
	err := r.flushFlows(request, now)
	stop()
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		r.flowsReport.Fail(ctx, stageOf(err), err)
	} else if !r.flowsRefused {
		r.flowsReport.Succeed(ctx)
	}
}

func stageOf(err error) string {
	var failure recorderFailure
	if errors.As(err, &failure) {
		return failure.stage
	}
	return "diagnostic_storage"
}

// flowStatePath names the flow log after its recorder's usage file: hostd and the carrier each have their own usage
// file in one directory, and a shared flow file would let one replace the other's pending rows.
func flowStatePath(usagePath string) string {
	return strings.TrimSuffix(usagePath, ".json") + "-flows.json"
}
