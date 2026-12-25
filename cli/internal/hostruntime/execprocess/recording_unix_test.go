//go:build darwin || linux

package execprocess

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
)

func TestRecordedPTYExecHasItsSizeAndKeepsLineEnds(t *testing.T) {
	manager, service, team, root := recordedManager(t)
	execution, _, err := manager.Start(recordings.WithRequest(context.Background(), recordRequest(team)), Request{OperationID: "operation_pty", Argv: []string{"/bin/sh", "-c", "printf 'tty\\n'; exit 0"}, CWD: root, PTY: true, Dimensions: pty.Dimensions{Columns: 100, Rows: 30}})
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := execution.Wait(waitCtx); err != nil {
		t.Fatal(err)
	}
	text := replayExec(t, service, team, onlyRecording(t, service))
	if !strings.Contains(text, `"width":100,"height":30`) || !strings.Contains(text, `tty\r\n`) || strings.Contains(text, `\r\r\n`) || !strings.Contains(text, `"m","exited 0"]`) {
		t.Fatalf("recording:\n%s", text)
	}
}

func TestStoppedExecRecordingLeavesTheCommandRunning(t *testing.T) {
	manager, service, team, root := recordedManager(t)
	execution, _, err := manager.Start(recordings.WithRequest(context.Background(), recordRequest(team)), Request{OperationID: "operation_long", Argv: []string{"/bin/sh", "-c", "echo before; read line; echo after"}, CWD: root})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for execution.Snapshot().State != StateRunning && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if err := manager.StopRecording("operation_long"); err != nil {
		t.Fatal(err)
	}
	meta := onlyRecording(t, service)
	if meta.EndedAt == nil || meta.EndReason != recordings.ReasonPolicy {
		t.Fatalf("index entry %+v", meta)
	}
	if state := execution.Snapshot().State; state != StateRunning {
		t.Fatalf("the command is %s", state)
	}
	writeInput(t, execution, "go\n")
	waitCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if snapshot, err := execution.Wait(waitCtx); err != nil || snapshot.Result == nil || snapshot.Result.Code != 0 {
		t.Fatalf("wait %+v, %v", snapshot, err)
	}
	if text := replayExec(t, service, team, onlyRecording(t, service)); strings.Contains(text, `"o","after`) || strings.Contains(text, `"m","exited`) {
		t.Fatalf("recorded after its stop:\n%s", text)
	}
	if err := manager.StopRecording("operation_long"); err != recordings.ErrNotRecording {
		t.Fatalf("second stop: %v", err)
	}
}
