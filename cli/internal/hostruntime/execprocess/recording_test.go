package execprocess

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
	"github.com/pinksaucepasta/paperboat/cli/internal/recording"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

// recordedManager is a command manager whose runs are recorded with a fresh team key, as in a session owner.
func recordedManager(t *testing.T) (*Manager, *recordings.Service, hybridkemtest.Key, string) {
	t.Helper()
	root := t.TempDir()
	service, err := recordings.Open(recordings.Config{Root: filepath.Join(t.TempDir(), "recordings")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Shutdown() })
	environment := []string{"PATH=/usr/bin:/bin", "LANG=C"}
	if runtime.GOOS == "windows" {
		environment = []string{"PATH=" + os.Getenv("PATH"), "PATHEXT=" + os.Getenv("PATHEXT"), "SystemRoot=" + os.Getenv("SystemRoot"),
			"TEMP=" + os.Getenv("TEMP"), "TMP=" + os.Getenv("TMP"), "WINDIR=" + os.Getenv("WINDIR")}
	}
	manager, err := NewPersistent(context.Background(), Config{WorkspaceRoot: root, BaseEnvironment: environment, MaximumActive: 4, ReplayBytes: 64 << 10,
		ChunkBytes: 1024, CancelGrace: 100 * time.Millisecond, Recordings: service})
	if err != nil {
		t.Fatal(err)
	}
	team, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return manager, service, team, root
}

func recordRequest(team hybridkemtest.Key) *recordings.StartRequest {
	return &recordings.StartRequest{TeamID: "team_1", Trigger: recordings.TriggerManual, ActorAccountID: "acct_a", Accounts: []string{"acct_a"},
		Key: recordings.Key{Generation: 1, Public: team.Public}, QuotaBytes: 1 << 20}
}

// stdinOutputExitArgv reads one stdin line, prints "out" and "err" on stdout and stderr, and exits 4.
func stdinOutputExitArgv() []string {
	if runtime.GOOS == "windows" {
		powershell := filepath.Join(os.Getenv("WINDIR"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		return []string{powershell, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command",
			"$null = [Console]::In.ReadLine(); [Console]::Out.Write(\"out`n\"); [Console]::Out.Flush(); [Console]::Error.Write(\"err`n\"); exit 4"}
	}
	return []string{"/bin/sh", "-c", "read line; echo out; echo err >&2; exit 4"}
}

// replayExec decrypts a recording's segments with the team key, as a viewer does.
func replayExec(t *testing.T, service *recordings.Service, team hybridkemtest.Key, meta recordings.Meta) string {
	t.Helper()
	var out strings.Builder
	for index := uint32(0); index < meta.Segments; index++ {
		file, err := service.ReadSegment(meta.ID, index)
		if err != nil {
			t.Fatal(err)
		}
		header, err := recording.ParseSegmentHeader(file)
		if err != nil {
			t.Fatal(err)
		}
		key, err := recording.OpenDataKey(team.Private, meta.ID, header.KeyGeneration, header.SealedKey)
		if err != nil {
			t.Fatal(err)
		}
		_, plaintext, err := recording.OpenSegment(file, key)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(plaintext)
	}
	return out.String()
}

// writeInput and closeInput retry until the process exists: it starts asynchronously.
func writeInput(t *testing.T, execution ExecutionService, data string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for _, err := execution.Write([]byte(data)); err != nil; _, err = execution.Write([]byte(data)) {
		if !errors.Is(err, ErrInvalid) || time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func closeInput(t *testing.T, execution ExecutionService) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for err := execution.CloseInput(); err != nil; err = execution.CloseInput() {
		if !errors.Is(err, ErrInvalid) || time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func onlyRecording(t *testing.T, service *recordings.Service) recordings.Meta {
	t.Helper()
	metas, err := service.List()
	if err != nil || len(metas) != 1 {
		t.Fatalf("recordings %+v, %v", metas, err)
	}
	return metas[0]
}

func TestRecordedExecHoldsOutputAndExitNeverInput(t *testing.T) {
	manager, service, team, root := recordedManager(t)
	request := Request{OperationID: "operation_recorded", Argv: stdinOutputExitArgv(), CWD: root}
	ctx := recordings.WithRequest(context.Background(), recordRequest(team))
	execution, replay, err := manager.Start(ctx, request)
	if err != nil || replay {
		t.Fatalf("start: replay=%v %v", replay, err)
	}
	state := execution.Snapshot().Recording
	if state == nil || state.Trigger != wire.TriggerManual || state.StartedBy != "acct_a" || !state.Valid() {
		t.Fatalf("snapshot recording %+v", state)
	}
	writeInput(t, execution, "SECRET-INPUT\n")
	closeInput(t, execution)
	waitCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	snapshot, err := execution.Wait(waitCtx)
	if err != nil || snapshot.Result == nil || snapshot.Result.Code != 4 {
		t.Fatalf("wait %+v, %v", snapshot, err)
	}
	// A replayed start (a client retry after a lost answer) opens no second recording.
	again, replay, err := manager.Start(ctx, request)
	if err != nil || !replay || again.Snapshot().Recording == nil || again.Snapshot().Recording.ID != state.ID {
		t.Fatalf("replayed start: replay=%v %v", replay, err)
	}
	meta := onlyRecording(t, service)
	if meta.ID != state.ID || meta.Kind != wire.KindExec || meta.EndedAt == nil || meta.EndReason != recordings.ReasonSessionEnded || meta.ExitCode == nil || *meta.ExitCode != 4 {
		t.Fatalf("index entry %+v", meta)
	}
	text := replayExec(t, service, team, meta)
	if !strings.Contains(text, `"out\r\n"`) || !strings.Contains(text, `"err\r\n"`) || !strings.Contains(text, `"m","exited 4"]`) || strings.Contains(text, "SECRET") {
		t.Fatalf("recording:\n%s", text)
	}
	if strings.Index(text, `"m","exited 4"]`) < strings.Index(text, "err") {
		t.Fatalf("the end marker is not last:\n%s", text)
	}
}

func TestUnrecordedExecMakesNoRecording(t *testing.T) {
	manager, service, _, root := recordedManager(t)
	execution, _, err := manager.Start(context.Background(), Request{OperationID: "operation_plain", Argv: stdinOutputExitArgv(), CWD: root})
	if err != nil {
		t.Fatal(err)
	}
	closeInput(t, execution)
	waitCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if snapshot, err := execution.Wait(waitCtx); err != nil || snapshot.Recording != nil {
		t.Fatalf("wait %+v, %v", snapshot, err)
	}
	if metas, err := service.List(); err != nil || len(metas) != 0 {
		t.Fatalf("recordings %+v, %v", metas, err)
	}
}

func TestAskedRecordingThatCannotStartDoesNotRunTheCommand(t *testing.T) {
	manager, _, _, root := recordedManager(t)
	request := &recordings.StartRequest{TeamID: "team_1", Trigger: recordings.TriggerManual, ActorAccountID: "acct_a", Key: recordings.Key{Generation: 1, Public: []byte("bad")}, QuotaBytes: 1 << 20}
	marker := filepath.Join(root, "ran")
	argv := []string{"/bin/sh", "-c", "touch " + marker}
	if runtime.GOOS == "windows" {
		argv = []string{filepath.Join(os.Getenv("WINDIR"), "System32", "cmd.exe"), "/c", "type nul > " + marker}
	}
	execution, _, err := manager.Start(recordings.WithRequest(context.Background(), request), Request{OperationID: "operation_bad", Argv: argv, CWD: root})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := execution.Wait(context.Background())
	if err != nil || snapshot.State != StateFailed || snapshot.ErrorCode != wire.ErrorUnavailable {
		t.Fatalf("snapshot %+v, %v", snapshot, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the command ran: %v", err)
	}
}
