//go:build darwin || linux

package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/history"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
)

func realManager(t *testing.T) (*Manager, string, string) {
	t.Helper()
	root := t.TempDir()
	adapter, err := pty.NewAdapter(root)
	if err != nil {
		t.Fatal(err)
	}
	randomBytes := make([]byte, 128)
	for i := range randomBytes {
		randomBytes[i] = byte(i)
	}
	manager, err := NewManager(ManagerConfig{
		Launch:             func(command pty.Command) (PTYProcess, error) { return adapter.Start(command) },
		Random:             bytes.NewReader(randomBytes),
		HistoryBytes:       1 << 20,
		AttachmentBytes:    1 << 20,
		TerminationTimeout: 3 * time.Second,
		TerminationGrace:   100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	shutdownAtEnd(t, manager)
	shell := "/bin/sh"
	if _, err := os.Stat(shell); err != nil {
		shell = "/usr/bin/sh"
	}
	return manager, root, shell
}

func shellCommand(shell, root, script string) pty.Command {
	return pty.Command{Path: shell, Args: []string{"-c", script}, Env: []string{"PATH=/usr/bin:/bin", "TERM=xterm"}, CWD: root, Dimensions: pty.Dimensions{Columns: 80, Rows: 24}}
}

func TestManagerMirrorsReplayAndDeduplicatesInput(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "default", Command: shellCommand(shell, root, "printf ready; read line; printf done; read line")})
	if err != nil {
		t.Fatal(err)
	}
	waitLatest(t, manager, created.ID, 5)
	first, err := manager.Attach(created.ID, "att_1", 0)
	if err != nil || first.Replay.ToSequence < 5 {
		t.Fatalf("attach=%#v err=%v", first, err)
	}
	second, err := manager.Attach(created.ID, "att_2", 0)
	if err != nil || second.Replay.ToSequence < 5 {
		t.Fatalf("attach=%#v err=%v", second, err)
	}
	key := InputKey{ClientID: "cli", AttachmentID: "att_1", Generation: created.Generation, InputID: "inp_0001"}
	decision, err := manager.Write(created.ID, key, []byte("go\n"))
	if err != nil || decision.Status != InputAccepted {
		t.Fatalf("decision=%#v err=%v", decision, err)
	}
	decision, err = manager.Write(created.ID, key, []byte("go\n"))
	if err != nil || decision.Status != InputDuplicate {
		t.Fatalf("duplicate=%#v err=%v", decision, err)
	}
	for _, attachmentID := range []string{"att_1", "att_2"} {
		output := collectUntil(t, manager, created.ID, attachmentID, "done")
		if !strings.Contains(output, "ready") || !strings.Contains(output, "done") {
			t.Fatalf("%s output=%q", attachmentID, output)
		}
	}
	if _, err := manager.Close(context.Background(), created.ID); err != nil {
		t.Fatal(err)
	}
}

func TestManagerSameClientTakesOverItsUndetachedAttachment(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "takeover", Command: shellCommand(shell, root, "read line")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	mine := Participant{AttachmentID: "att_1", AccountID: "acct_1", ClientID: "client_1", Role: "owner", ConnectedAt: time.Now()}
	if _, err := manager.AttachParticipant(created.ID, mine, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.AttachParticipant(created.ID, mine, 0); err != nil {
		t.Fatalf("same client reattach err=%v", err)
	}
	other := mine
	other.ClientID = "client_2"
	if _, err := manager.AttachParticipant(created.ID, other, 0); !errors.Is(err, ErrAttachmentExists) {
		t.Fatalf("other client err=%v", err)
	}
}

func TestManagerSharesResizeInOutputOrder(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "size", Command: shellCommand(shell, root, "read line")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	first, err := manager.AttachParticipant(created.ID, Participant{AttachmentID: "att_first", Role: "owner", ConnectedAt: time.Now()}, 0)
	if err != nil || !first.FirstAttachment {
		t.Fatalf("first attachment=%#v err=%v", first, err)
	}
	second, err := manager.AttachParticipant(created.ID, Participant{AttachmentID: "att_second", Role: "owner", ConnectedAt: time.Now()}, 0)
	if err != nil || second.FirstAttachment {
		t.Fatalf("second attachment=%#v err=%v", second, err)
	}
	if err := manager.Resize(created.ID, "att_first", pty.Dimensions{Columns: 120, Rows: 35}); err != nil {
		t.Fatal(err)
	}
	for _, attachmentID := range []string{"att_first", "att_second"} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		event, err := manager.WaitNext(ctx, created.ID, attachmentID, 0)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if event.Channel != 2 || string(event.Data) != "\x1b[8;35;120t" {
			t.Fatalf("%s resize output=%q", attachmentID, event.Data)
		}
		event.Release()
	}
}

func TestBrowserScreenAttachmentRestoresCurrentScreenAtLiveBoundary(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "screen", Command: shellCommand(shell, root, "printf 'header\\r\\n\\033[38;2;126;58;242mpurple\\033[0m\\r\\n'; read line; printf 'tail'; read line")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	waitLatest(t, manager, created.ID, uint64(len("header\r\npurple\r\n")))
	participant := Participant{AttachmentID: "att_browser_screen", AccountID: "acc_owner", ClientID: "cli_browser", Role: "owner", ConnectedAt: time.Now()}
	if _, err := manager.AttachLiveParticipantAtGeneration(created.ID, participant, created.Generation); err != nil {
		t.Fatal(err)
	}
	if _, _, err := manager.BrowserScreenAttachment(created.ID, participant.AttachmentID, "acc_other", participant.ClientID, created.Generation); err == nil {
		t.Fatal("another account received the screen")
	}
	screen, boundary, err := manager.BrowserScreenAttachment(created.ID, participant.AttachmentID, participant.AccountID, participant.ClientID, created.Generation)
	if err != nil || !bytes.Contains(screen, []byte("header")) || !bytes.Contains(screen, []byte("purple")) {
		t.Fatalf("screen checkpoint missing current content: bytes=%d err=%v", len(screen), err)
	}
	snapshot, err := manager.Snapshot(created.ID)
	if err != nil || boundary != snapshot.LatestSequence {
		t.Fatalf("screen boundary=%d latest=%d err=%v", boundary, snapshot.LatestSequence, err)
	}
	if err := manager.WriteStream(created.ID, participant.AttachmentID, created.Generation, []byte("go\n")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	event, err := manager.WaitNext(ctx, created.ID, participant.AttachmentID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer event.Release()
	if event.StartSequence != boundary || event.Channel != 1 {
		t.Fatalf("live output began at %d on channel %d, want %d", event.StartSequence, event.Channel, boundary)
	}
}

func TestManagerTracksTerminalModesFromPTYOutput(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "modes", Command: shellCommand(shell, root, "printf '\\033[?1049h\\033[?1003h\\033[?1006h\\033[?2004h'; sleep 1")})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		snapshot, snapshotErr := manager.Snapshot(created.ID)
		if snapshotErr != nil {
			t.Fatal(snapshotErr)
		}
		modes := snapshot.TerminalModes
		if modes.AlternateScreen && modes.MouseMotion && modes.MouseSGR && modes.BracketedPaste {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("terminal modes were not tracked: %+v", modes)
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, _ = manager.Close(context.Background(), created.ID)
}

func TestManagerUpdateFenceRejectsLiveDetachedPTYAndOwnsRelease(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "update-live", Command: shellCommand(shell, root, "read line")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = manager.Attach(created.ID, "detached", 0); err != nil {
		t.Fatal(err)
	}
	if err = manager.Detach(created.ID, "detached"); err != nil {
		t.Fatal(err)
	}
	if err = manager.BeginUpdate("update_1"); !errors.Is(err, ErrUpdateBusy) {
		t.Fatalf("detached live PTY fence error=%v", err)
	}
	if _, err = manager.Close(context.Background(), created.ID); err != nil {
		t.Fatal(err)
	}
	if err = manager.BeginUpdate("update_1"); err != nil {
		t.Fatal(err)
	}
	if err = manager.BeginUpdate("update_1"); err != nil {
		t.Fatalf("same update was not idempotent: %v", err)
	}
	if err = manager.BeginUpdate("update_2"); !errors.Is(err, ErrUpdateInProgress) {
		t.Fatalf("competing update error=%v", err)
	}
	if err = manager.EndUpdate("update_2"); !errors.Is(err, ErrUpdateInProgress) {
		t.Fatalf("mismatched end error=%v", err)
	}
	if _, err = manager.Create(context.Background(), CreateRequest{Name: "fenced", Command: shellCommand(shell, root, "exit")}); !errors.Is(err, ErrUpdateInProgress) {
		t.Fatalf("create during update error=%v", err)
	}
	if _, err = manager.Restart(created.ID); !errors.Is(err, ErrUpdateInProgress) {
		t.Fatalf("restart during update error=%v", err)
	}
	if err = manager.EndUpdate("update_1"); err != nil {
		t.Fatal(err)
	}
	if _, err = manager.Restart(created.ID); err != nil {
		t.Fatalf("restart after release: %v", err)
	}
	_, _ = manager.Close(context.Background(), created.ID)
}

func TestManagerUpdateFenceSerializesConcurrentCreateAdmission(t *testing.T) {
	manager, root, shell := realManager(t)
	originalLaunch := manager.config.Launch
	entered := make(chan struct{})
	release := make(chan struct{})
	manager.config.Launch = func(command pty.Command) (PTYProcess, error) {
		close(entered)
		<-release
		return originalLaunch(command)
	}
	createDone := make(chan error, 1)
	go func() {
		_, err := manager.Create(context.Background(), CreateRequest{Name: "concurrent", Command: shellCommand(shell, root, "read line")})
		createDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("create did not enter launcher")
	}
	beginDone := make(chan error, 1)
	go func() { beginDone <- manager.BeginUpdate("update_concurrent") }()
	select {
	case err := <-beginDone:
		t.Fatalf("update crossed in-flight create: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-createDone; err != nil {
		t.Fatal(err)
	}
	if err := <-beginDone; !errors.Is(err, ErrUpdateBusy) {
		t.Fatalf("post-create update error=%v", err)
	}
	_ = manager.Shutdown(context.Background())
}

func TestManagerUpdateFenceSerializesConcurrentRestartAdmission(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "restart-race", Command: shellCommand(shell, root, "if test -f restart-started; then read line; else touch restart-started; exit; fi")})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		snapshot, snapshotErr := manager.Snapshot(created.ID)
		if snapshotErr != nil {
			t.Fatal(snapshotErr)
		}
		if snapshot.State == Exited {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("session did not exit: %+v", snapshot)
		}
		time.Sleep(time.Millisecond)
	}
	originalLaunch := manager.config.Launch
	entered := make(chan struct{})
	release := make(chan struct{})
	manager.config.Launch = func(command pty.Command) (PTYProcess, error) {
		close(entered)
		<-release
		return originalLaunch(command)
	}
	restartDone := make(chan error, 1)
	go func() {
		_, restartErr := manager.Restart(created.ID)
		restartDone <- restartErr
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("restart did not enter launcher")
	}
	beginDone := make(chan error, 1)
	go func() { beginDone <- manager.BeginUpdate("update_restart") }()
	select {
	case beginErr := <-beginDone:
		t.Fatalf("update crossed in-flight restart: %v", beginErr)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if restartErr := <-restartDone; restartErr != nil {
		t.Fatal(restartErr)
	}
	if beginErr := <-beginDone; !errors.Is(beginErr, ErrUpdateBusy) {
		t.Fatalf("post-restart update error=%v", beginErr)
	}
	_ = manager.Shutdown(context.Background())
}

func TestManagerStreamInputPreservesBytesWithoutIdempotencyRows(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "stream-input", Command: shellCommand(shell, root, "read line; printf 'got:%s' \"$line\"; read line")})
	if err != nil {
		t.Fatal(err)
	}
	_, err = manager.AttachLive(created.ID, "att_stream")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteStream(created.ID, "att_stream", created.Generation, []byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	output := collectUntil(t, manager, created.ID, "att_stream", "got:hello")
	if !strings.Contains(output, "got:hello") {
		t.Fatalf("output=%q", output)
	}
	session, err := manager.get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	session.inputs.mu.Lock()
	decisionCount := len(session.inputs.decisions)
	session.inputs.mu.Unlock()
	if decisionCount != 0 {
		t.Fatalf("stream input created %d idempotency decisions", decisionCount)
	}
	_, _ = manager.Close(context.Background(), created.ID)
}

func TestManagerStreamInputDoesNotWaitForLifecycleLock(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "unlocked-input", Command: shellCommand(shell, root, "read line; read line")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Attach(created.ID, "att", 0); err != nil {
		t.Fatal(err)
	}
	session, err := manager.get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	session.opMu.Lock()
	done := make(chan error, 1)
	go func() {
		done <- manager.WriteStream(created.ID, "att", created.Generation, []byte("one\n"))
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("stream input waited for lifecycle lock")
	}
	session.opMu.Unlock()
	if _, err := manager.Close(context.Background(), created.ID); err != nil {
		t.Fatal(err)
	}
}

func TestManagerAttachUsesLatestWindowWhenReplayExceedsQueue(t *testing.T) {
	manager, root, shell := realManager(t)
	manager.config.AttachmentBytes = 8
	created, err := manager.Create(context.Background(), CreateRequest{
		Name:    "bounded-replay",
		Command: shellCommand(shell, root, "printf 0123456789abcdef; read line"),
	})
	if err != nil {
		t.Fatal(err)
	}
	waitLatest(t, manager, created.ID, 16)

	attached, err := manager.Attach(created.ID, "att_tail", 0)
	if err != nil {
		t.Fatal(err)
	}
	if attached.Replay.FromSequence != attached.Replay.LatestSequence-4 || attached.Replay.ToSequence != attached.Replay.LatestSequence {
		t.Fatalf("attach=%#v", attached)
	}
	session, err := manager.get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if evictions, err := session.fanout.Publish(history.Event{Channel: 1, StartSequence: attached.Replay.LatestSequence, EndSequence: attached.Replay.LatestSequence + 4, Data: []byte("live")}); err != nil || len(evictions) != 0 {
		t.Fatalf("publish evictions=%#v err=%v", evictions, err)
	}
	if state, queued, err := session.fanout.Status("att_tail"); err != nil || state != Attached || queued != 8 {
		t.Fatalf("attachment state=%s queued=%d err=%v", state, queued, err)
	}
}

func TestManagerAttachLiveCannotRaceContinuousCompaction(t *testing.T) {
	retained, err := history.New(64 << 10)
	if err != nil {
		t.Fatal(err)
	}
	lifecycle := NewLifecycle()
	if err := lifecycle.Transition(Running); err != nil {
		t.Fatal(err)
	}
	session := &managedSession{id: "ses_hot", name: "hot", lifecycle: lifecycle, history: retained, fanout: NewFanout(), sizes: newWindowSizes()}
	manager := &Manager{config: ManagerConfig{AttachmentBytes: 1 << 20, MaxAttachments: 16}, sessions: map[string]*managedSession{"ses_hot": session}, names: map[string]string{"hot": "ses_hot"}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		chunk := bytes.Repeat([]byte("x"), 32<<10)
		for i := 0; i < 500; i++ {
			session.opMu.Lock()
			_, _ = session.history.Append(1, chunk)
			session.opMu.Unlock()
		}
	}()
	for i := 0; i < 200; i++ {
		attachmentID := fmt.Sprintf("att_%d", i)
		attached, err := manager.AttachLive("ses_hot", attachmentID)
		if err != nil {
			t.Fatalf("attach %d: %v", i, err)
		}
		if attached.Replay.FromSequence != attached.Replay.LatestSequence || attached.Replay.ToSequence != attached.Replay.LatestSequence || len(attached.Replay.Events) != 0 {
			t.Fatalf("attach %d replay=%#v", i, attached.Replay)
		}
		if err := manager.Detach("ses_hot", attachmentID); err != nil {
			t.Fatal(err)
		}
	}
	<-done
}

func TestManagerClearRestartCloseAndDeleteRemainDistinct(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "named", Command: shellCommand(shell, root, "printf abc; read line")})
	if err != nil {
		t.Fatal(err)
	}
	waitLatest(t, manager, created.ID, 3)
	before, err := manager.Snapshot(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	next, err := manager.Clear(created.ID)
	if err != nil || next != before.LatestSequence {
		t.Fatalf("clear=%d before=%#v err=%v", next, before, err)
	}
	after, _ := manager.Snapshot(created.ID)
	if after.State != Running || after.EarliestSequence != next || after.LatestSequence != next {
		t.Fatalf("after clear=%#v", after)
	}
	closed, err := manager.Close(context.Background(), created.ID)
	if err != nil || closed.State != Closed {
		t.Fatalf("closed=%#v err=%v", closed, err)
	}
	restarted, err := manager.Restart(created.ID)
	if err != nil || restarted.ID != created.ID || restarted.Generation != created.Generation+1 || restarted.State != Running {
		t.Fatalf("restarted=%#v err=%v", restarted, err)
	}
	if err := manager.Delete(created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Snapshot(created.ID); !errors.Is(err, ErrSessionUnknown) {
		t.Fatalf("deleted lookup err=%v", err)
	}
}

func TestManagerReportsNaturalExit(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "exit", Command: shellCommand(shell, root, "exit 7")})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := waitState(t, manager, created.ID, Exited)
	if snapshot.Exit == nil || snapshot.Exit.Code != 7 {
		t.Fatalf("snapshot=%#v", snapshot)
	}
}

func TestCloseHonorsCanceledOperationBeforeMutation(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "cancel-close", Command: shellCommand(shell, root, "read line")})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := manager.Close(ctx, created.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("close err=%v", err)
	}
	snapshot, err := manager.Snapshot(created.ID)
	if err != nil || snapshot.State != Running {
		t.Fatalf("snapshot=%#v err=%v", snapshot, err)
	}
	if _, err := manager.Close(context.Background(), created.ID); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserLifecycleMutationsFenceRestartedGeneration(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "generation-fence", Command: shellCommand(shell, root, "read line")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Attach(created.ID, "att_generation_fence", 0); err != nil {
		t.Fatal(err)
	}
	if err := manager.AcknowledgeAtGeneration(created.ID, "att_generation_fence", 0, created.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.CloseAtGeneration(context.Background(), created.ID, created.Generation); err != nil {
		t.Fatal(err)
	}
	restarted, err := manager.RestartAtGeneration(created.ID, created.Generation)
	if err != nil || restarted.Generation != created.Generation+1 || restarted.State != Running {
		t.Fatalf("restarted=%#v err=%v", restarted, err)
	}
	if _, err := manager.ClearAtGeneration(created.ID, created.Generation); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("stale clear err=%v", err)
	}
	if err := manager.AcknowledgeAtGeneration(created.ID, "att_generation_fence", 0, created.Generation); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("stale ACK err=%v", err)
	}
	if _, err := manager.CloseAtGeneration(context.Background(), created.ID, created.Generation); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("stale close err=%v", err)
	}
	if _, err := manager.RestartAtGeneration(created.ID, created.Generation); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("stale restart err=%v", err)
	}
	if err := manager.DeleteAtGeneration(created.ID, created.Generation); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("stale delete err=%v", err)
	}
	current, err := manager.Snapshot(created.ID)
	if err != nil || current.State != Running || current.Generation != restarted.Generation {
		t.Fatalf("current=%#v err=%v", current, err)
	}
	if err := manager.DeleteAtGeneration(created.ID, restarted.Generation); !errors.Is(err, ErrSessionRunning) {
		t.Fatalf("live delete err=%v", err)
	}
	if _, err := manager.CloseAtGeneration(context.Background(), created.ID, restarted.Generation); err != nil {
		t.Fatal(err)
	}
	if err := manager.DeleteAtGeneration(created.ID, restarted.Generation); err != nil {
		t.Fatal(err)
	}
}

func TestCloseDeadlineRetainsProcessOwnershipUntilCleanup(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "deadline-close", Command: shellCommand(shell, root, "trap '' TERM HUP; echo ready; while :; do sleep 1; done")})
	if err != nil {
		t.Fatal(err)
	}
	waitLatest(t, manager, created.ID, 5)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	snapshot, err := manager.Close(ctx, created.ID)
	if !errors.Is(err, context.DeadlineExceeded) || snapshot.State != Closing {
		t.Fatalf("snapshot=%#v err=%v", snapshot, err)
	}
	closed := waitState(t, manager, created.ID, Closed)
	if closed.Exit == nil {
		t.Fatalf("cleanup lost exit result: %#v", closed)
	}
}

func TestManagerListsDeterministicallyAndShutdownStopsAdmission(t *testing.T) {
	manager, root, shell := realManager(t)
	for _, name := range []string{"zeta", "alpha"} {
		if _, err := manager.Create(context.Background(), CreateRequest{Name: name, Command: shellCommand(shell, root, "read line")}); err != nil {
			t.Fatal(err)
		}
	}
	listed := manager.List()
	if len(listed) != 2 || listed[0].Name != "alpha" || listed[1].Name != "zeta" {
		t.Fatalf("listed=%#v", listed)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := manager.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	for _, snapshot := range manager.List() {
		if snapshot.State != Closed {
			t.Fatalf("snapshot=%#v", snapshot)
		}
	}
	if _, err := manager.Create(context.Background(), CreateRequest{Name: "later", Command: shellCommand(shell, root, "exit")}); !errors.Is(err, ErrManagerStopped) {
		t.Fatalf("create after shutdown err=%v", err)
	}
}

func TestManagerAttachmentLimitRejectsAndDetachReleasesCapacity(t *testing.T) {
	root := t.TempDir()
	adapter, err := pty.NewAdapter(root)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(ManagerConfig{Launch: func(command pty.Command) (PTYProcess, error) { return adapter.Start(command) }, MaxAttachments: 1, MaxInputDecisions: 1})
	if err != nil {
		t.Fatal(err)
	}
	shutdownAtEnd(t, manager)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "bounded", Command: shellCommand("/bin/sh", root, "read line")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Attach(created.ID, "att_1", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Attach(created.ID, "att_2", 0); !errors.Is(err, ErrResourceLimit) {
		t.Fatalf("limit err=%v", err)
	}
	if err := manager.Detach(created.ID, "att_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Attach(created.ID, "att_2", 0); err != nil {
		t.Fatalf("post-detach attach=%v", err)
	}
	if _, err := manager.Close(context.Background(), created.ID); err != nil {
		t.Fatal(err)
	}
}

func waitLatest(t *testing.T, manager *Manager, sessionID string, minimum uint64) Snapshot {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		snapshot, err := manager.Snapshot(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		if snapshot.LatestSequence >= minimum {
			return snapshot
		}
		select {
		case <-deadline.C:
			t.Fatalf("latest sequence remained below %d", minimum)
		case <-ticker.C:
		}
	}
}

func waitState(t *testing.T, manager *Manager, sessionID string, wanted State) Snapshot {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		snapshot, err := manager.Snapshot(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		if snapshot.State == wanted {
			return snapshot
		}
		select {
		case <-deadline.C:
			t.Fatalf("state=%s want=%s", snapshot.State, wanted)
		case <-ticker.C:
		}
	}
}

func collectUntil(t *testing.T, manager *Manager, sessionID, attachmentID, marker string) string {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	var output strings.Builder
	for {
		event, ok, err := manager.Next(sessionID, attachmentID)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			output.Write(event.Data)
			if strings.Contains(output.String(), marker) {
				return output.String()
			}
			continue
		}
		select {
		case <-deadline.C:
			t.Fatalf("output=%q missing %q", output.String(), marker)
		case <-ticker.C:
		}
	}
}

// Ctrl-C under an output flood. Output capture takes opMu for every PTY chunk, so under `yes` the
// mutex is effectively always held; keyed input used to try-lock it every 5 ms and the interrupt
// never reached the PTY (round-31 device repro). Input must not need opMu at all: hold it here
// for the whole write, as a flooding capture loop does, and the Ctrl-C must still land.
func TestInputReachesThePTYWhileOutputHoldsTheSessionLock(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "flood", Command: shellCommand(shell, root, "exec sleep 30")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	if _, err := manager.Attach(created.ID, "att_flood", 0); err != nil {
		t.Fatal(err)
	}
	session, err := manager.get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	session.opMu.Lock()
	inputCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	started := time.Now()
	key := InputKey{ClientID: "cli", AttachmentID: "att_flood", Generation: created.Generation, InputSequence: 1}
	decision, err := manager.WriteContext(inputCtx, created.ID, key, []byte{3})
	elapsed := time.Since(started)
	session.opMu.Unlock()
	if err != nil || decision.Status != InputAccepted {
		t.Fatalf("Ctrl-C while output holds the session lock: decision=%#v err=%v after %s", decision, err, elapsed)
	}
	if elapsed > time.Second {
		t.Fatalf("Ctrl-C took %s to reach the PTY", elapsed)
	}
	waitState(t, manager, created.ID, Exited)
}

// F3-17: with several windows attached the PTY has the size of the controller window that was last active. Typing
// moves control, a reconnect never takes it, and a viewer never resizes.
func TestPTYSizeFollowsTheLatestActiveWindow(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "windows", Command: shellCommand(shell, root, "cat")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	leases := map[string]uint64{}
	attach := func(attachment string, size pty.Dimensions) {
		t.Helper()
		participant := Participant{AttachmentID: attachment, AccountID: "acc_owner", ClientID: "cli_" + attachment, Role: "owner", ConnectedAt: time.Now(), Dimensions: size}
		attached, err := manager.AttachParticipantAtGeneration(created.ID, participant, 0, created.Generation)
		if err != nil {
			t.Fatal(err)
		}
		leases[attachment] = attached.AttachmentLease
	}
	size := func() pty.Dimensions {
		snapshot, err := manager.Snapshot(created.ID)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot.Dimensions
	}
	wantSize := func(want pty.Dimensions, why string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if size() == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("%s: PTY is %v, want %v", why, size(), want)
	}
	var sequence uint64
	type_ := func(attachment string) {
		t.Helper()
		sequence++
		key := InputKey{ClientID: "cli_" + attachment, AttachmentID: attachment, Generation: created.Generation, InputSequence: sequence}
		if _, err := manager.Write(created.ID, key, []byte("x")); err != nil {
			t.Fatal(err)
		}
	}

	attach("att_a", pty.Dimensions{Columns: 100, Rows: 30})
	attach("att_b", pty.Dimensions{Columns: 80, Rows: 24})
	wantSize(pty.Dimensions{Columns: 100, Rows: 30}, "no activity yet: the first window controls")

	type_("att_b")
	wantSize(pty.Dimensions{Columns: 80, Rows: 24}, "typing in window b")
	type_("att_a")
	wantSize(pty.Dimensions{Columns: 100, Rows: 30}, "typing in window a")

	// A resize from the window that is not active is stored, not applied; the active one applies at once.
	if err := manager.ResizeParticipantAtGeneration(created.ID, "att_b", "acc_owner", "cli_att_b", created.Generation, pty.Dimensions{Columns: 70, Rows: 20}); err != nil {
		t.Fatal(err)
	}
	if got := size(); got != (pty.Dimensions{Columns: 100, Rows: 30}) {
		t.Fatalf("a resize from the inactive window changed the PTY to %v", got)
	}
	if err := manager.ResizeParticipantAtGeneration(created.ID, "att_a", "acc_owner", "cli_att_a", created.Generation, pty.Dimensions{Columns: 110, Rows: 33}); err != nil {
		t.Fatal(err)
	}
	wantSize(pty.Dimensions{Columns: 110, Rows: 33}, "the active window resized")

	// Focus counts like typing, and its stored size applies.
	if err := manager.ActivateParticipantAtGeneration(created.ID, "att_b", "acc_owner", "cli_att_b", created.Generation); err != nil {
		t.Fatal(err)
	}
	wantSize(pty.Dimensions{Columns: 70, Rows: 20}, "window b was clicked")

	// Window a reconnects (its connection drops and the same attachment id comes back with a new size): it does not
	// take control, because attaching is not activity.
	if err := manager.DetachParticipantAtGeneration(created.ID, "att_a", "acc_owner", "cli_att_a", created.Generation, leases["att_a"]); err != nil {
		t.Fatal(err)
	}
	attach("att_a", pty.Dimensions{Columns: 90, Rows: 28})
	if got := size(); got != (pty.Dimensions{Columns: 70, Rows: 20}) {
		t.Fatalf("a reconnect of window a took control: PTY is %v", got)
	}

	// A viewer attaches and resizes: nothing changes.
	viewer := Participant{AttachmentID: "att_v", AccountID: "acc_view", ClientID: "cli_v", Role: "viewer", ConnectedAt: time.Now(), Dimensions: pty.Dimensions{Columns: 40, Rows: 10}}
	if _, err := manager.AttachParticipantAtGeneration(created.ID, viewer, 0, created.Generation); err != nil {
		t.Fatal(err)
	}
	_ = manager.ResizeParticipantAtGeneration(created.ID, "att_v", "acc_view", "cli_v", created.Generation, pty.Dimensions{Columns: 30, Rows: 8})
	_ = manager.ActivateParticipantAtGeneration(created.ID, "att_v", "acc_view", "cli_v", created.Generation)
	if got := size(); got != (pty.Dimensions{Columns: 70, Rows: 20}) {
		t.Fatalf("a viewer changed the PTY to %v", got)
	}

	// The controller leaves: the next most recently active window takes over.
	if err := manager.DetachParticipantAtGeneration(created.ID, "att_b", "acc_owner", "cli_att_b", created.Generation, leases["att_b"]); err != nil {
		t.Fatal(err)
	}
	wantSize(pty.Dimensions{Columns: 90, Rows: 28}, "the controller left")
}

// Two open windows of different size, and a program that asks the terminal something after each size change (Claude Code
// asks for the cell size and the device attributes): both windows answer, and neither answer may take the size. It flipped
// 91 times in 4 s, a full redraw each time.
func TestAnswersOfTwoWindowsDoNotFlipThePTYSize(t *testing.T) {
	manager, root, shell := realManager(t)
	program := `stty raw -echo; trap 'printf "\033[c"' WINCH; while :; do printf ready; sleep 0.02; done`
	created, err := manager.Create(context.Background(), CreateRequest{Name: "answers", Command: shellCommand(shell, root, program)})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	ctx, cancel := context.WithCancel(context.Background())
	var windows sync.WaitGroup
	defer func() { cancel(); windows.Wait() }()
	ready := make(chan struct{}, 2)
	var sizes, questions atomic.Int32
	var writing sync.Mutex
	sequences := map[string]uint64{}
	write := func(attachment, data string) {
		writing.Lock()
		defer writing.Unlock()
		sequences[attachment]++
		key := InputKey{ClientID: "cli_" + attachment, AttachmentID: attachment, Generation: created.Generation, InputSequence: sequences[attachment]}
		if _, err := manager.Write(created.ID, key, []byte(data)); err != nil && ctx.Err() == nil {
			t.Errorf("%s: %v", attachment, err)
		}
	}
	for i, size := range []pty.Dimensions{{Columns: 130, Rows: 43}, {Columns: 54, Rows: 36}} {
		attachment := fmt.Sprintf("att_%d", i)
		participant := Participant{AttachmentID: attachment, AccountID: "acc_owner", ClientID: "cli_" + attachment, Role: "owner", ConnectedAt: time.Now(), Dimensions: size}
		if _, err := manager.AttachParticipantAtGeneration(created.ID, participant, 0, created.Generation); err != nil {
			t.Fatal(err)
		}
		windows.Go(func() {
			var next uint64
			var early []byte
			waiting := true
			for {
				event, err := manager.WaitNext(ctx, created.ID, attachment, next)
				if err != nil {
					return
				}
				next = event.EndSequence
				if waiting {
					early = append(early, event.Data...)
					// The first window is ready once it has seen the size its own attaching gave: read later, that would
					// count as a change the key made.
					_, after, sized := bytes.Cut(early, []byte("\x1b[8;43;130t"))
					if i == 0 && sized && bytes.Contains(after, []byte("ready")) || i == 1 && bytes.Contains(early, []byte("ready")) {
						waiting = false
						ready <- struct{}{}
					}
				}
				if i == 0 {
					sizes.Add(int32(bytes.Count(event.Data, []byte("\x1b[8;"))))
					questions.Add(int32(bytes.Count(event.Data, []byte("\x1b[c"))))
				}
				for range bytes.Count(event.Data, []byte("\x1b[c")) {
					time.Sleep(time.Duration(1+i) * 40 * time.Millisecond) // the phone is further away
					write(attachment, "\x1b[?1;2c")
				}
			}
		})
	}
	for range 2 {
		select {
		case <-ready:
		case <-time.After(5 * time.Second):
			t.Fatal("the program did not start in both windows")
		}
	}
	sizes.Store(0) // attaching gave the PTY the first window's size
	questions.Store(0)
	write("att_1", "x") // the phone is used
	time.Sleep(1500 * time.Millisecond)
	if sizes.Load() != 1 || questions.Load() == 0 {
		t.Fatalf("one key in the other window made %d size changes and %d questions, want 1 change and its question", sizes.Load(), questions.Load())
	}
}

// Every window answers what a program asks its terminal; the program must read one answer to each question, and an answer
// even when no window gives one. Before, two windows meant two answers, and no window none.
func TestProgramGetsOneAnswerToEachQuestion(t *testing.T) {
	const ask = `stty raw -echo min 0 time 25; sleep 0.5; printf '\033[c\033]11;?\007\033[6n'; cat > out; mv out answers`
	for name, test := range map[string]struct {
		windows int
		answers string // what each window sends, with its number for %d
		want    string
	}{
		"no window":           {want: "\x1b[?1;2c\x1b[1;1R"},
		"a window that slept": {windows: 1, want: "\x1b[?1;2c\x1b[1;1R"},
		"one window":          {windows: 1, answers: "\x1b[?62;22c\x1b]11;rgb:0%d/00/00\a\x1b[1;1R", want: "\x1b[?62;22c\x1b]11;rgb:00/00/00\a\x1b[1;1R"},
		"two windows":         {windows: 2, answers: "\x1b[?62;22c\x1b]11;rgb:0%d/00/00\a\x1b[1;1R", want: "\x1b[?62;22c\x1b]11;rgb:00/00/00\a\x1b[1;1R"},
		"keys and focus":      {windows: 1, answers: "\x1b[24;3R\x1b[24;3R\x1b[1;2R\x1b[O", want: "\x1b[24;3R\x1b[1;2R\x1b[O\x1b[?1;2c"},
	} {
		t.Run(name, func(t *testing.T) {
			manager, root, shell := realManager(t)
			created, err := manager.Create(context.Background(), CreateRequest{Name: "questions", Command: shellCommand(shell, root, ask)})
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close(context.Background(), created.ID)
			for i := range test.windows {
				id := fmt.Sprintf("att_%d", i)
				participant := Participant{AttachmentID: id, AccountID: "acc_owner", ClientID: "cli_" + id, Role: "owner", ConnectedAt: time.Now(), Dimensions: pty.Dimensions{Columns: 80, Rows: 24}}
				if _, err := manager.AttachParticipantAtGeneration(created.ID, participant, 0, created.Generation); err != nil {
					t.Fatal(err)
				}
			}
			session, err := manager.get(created.ID)
			if err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(5 * time.Second); test.answers != "" && !session.questions.asked(3); time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the program's questions were not seen")
				}
			}
			for i := 0; test.answers != "" && i < test.windows; i++ {
				id := fmt.Sprintf("att_%d", i)
				answers := []byte(strings.ReplaceAll(test.answers, "%d", fmt.Sprint(i)))
				key := InputKey{ClientID: "cli_" + id, AttachmentID: id, Generation: created.Generation, InputSequence: 1}
				if decision, err := manager.Write(created.ID, key, answers); err != nil || decision.BytesWritten != len(answers) {
					t.Fatalf("window %d: %+v, %v", i, decision, err)
				}
			}
			var got []byte
			for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if got, err = os.ReadFile(filepath.Join(root, "answers")); err == nil {
					break
				} else if time.Now().After(deadline) {
					t.Fatal(err)
				}
			}
			if string(got) != test.want {
				t.Fatalf("the program read %q, want %q", got, test.want)
			}
		})
	}
}

func (q *terminalQuestions) asked(count int) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.open) == count
}

// F3-11: a paste into a program that never reads stdin holds the input lock on a blocked PTY write, with more of it
// queued. Ctrl-C must overtake both, stop the program within a second, and every key keeps a final journal entry.
func TestCtrlCOvertakesAPasteTheProgramNeverReads(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "paste", Command: shellCommand(shell, root, "exec sleep 30")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	if _, err := manager.Attach(created.ID, "att_paste", 0); err != nil {
		t.Fatal(err)
	}
	key := func(sequence uint64) InputKey {
		return InputKey{ClientID: "cli", AttachmentID: "att_paste", Generation: created.Generation, InputSequence: sequence}
	}
	chunk := bytes.Repeat([]byte("x\n"), 64<<10)
	decisions := make(chan InputDecision, 2)
	go func() {
		decision, _ := manager.WriteContext(context.Background(), created.ID, key(1), chunk)
		decisions <- decision
		decision, _ = manager.WriteContext(context.Background(), created.ID, key(2), chunk)
		decisions <- decision
	}()
	time.Sleep(300 * time.Millisecond)
	started := time.Now()
	if !manager.Interrupt(created.ID, key(3), 3) {
		t.Fatal("Ctrl-C was not taken as the terminal's interrupt")
	}
	// The stream worker writes in order: the stuck chunk ends, the queued one, then the Ctrl-C itself.
	stuck, queued := <-decisions, <-decisions
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	interrupt, err := manager.WriteContext(ctx, created.ID, key(3), []byte{3})
	if err != nil || interrupt.Status != InputAccepted || time.Since(started) > time.Second {
		t.Fatalf("Ctrl-C behind a stuck paste: decision=%#v err=%v after %s", interrupt, err, time.Since(started))
	}
	// Final, so the client never resends a paste the user interrupted; nothing of the queued chunk was written.
	if stuck.Status != InputAccepted || stuck.WriteError != "interrupted" || queued.Status != InputAccepted || queued.WriteError != "interrupted" || queued.BytesWritten != 0 {
		t.Fatalf("interrupted paste decisions: %#v %#v", stuck, queued)
	}
	waitState(t, manager, created.ID, Exited)
}

// The Ctrl-C that stops a program can reach WriteContext after the program is gone (Interrupt killed it, capture
// cleared the live process). Its own write is answered "delivered", not rejected as stale; any other key still is.
func TestCtrlCWriteAfterItKilledTheProgramIsDelivered(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "late", Command: shellCommand(shell, root, "exec sleep 30")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	if _, err := manager.Attach(created.ID, "att_late", 0); err != nil {
		t.Fatal(err)
	}
	key := func(sequence uint64) InputKey {
		return InputKey{ClientID: "cli", AttachmentID: "att_late", Generation: created.Generation, InputSequence: sequence}
	}
	if !manager.Interrupt(created.ID, key(1), 3) {
		t.Fatal("Ctrl-C was not taken as the terminal's interrupt")
	}
	waitState(t, manager, created.ID, Exited)
	decision, err := manager.Write(created.ID, key(1), []byte{3})
	if err != nil || decision.Status != InputAccepted {
		t.Fatalf("the Ctrl-C that ended the program: decision=%#v err=%v", decision, err)
	}
	if _, err := manager.Write(created.ID, key(2), []byte("x")); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("a later key after the program ended: %v", err)
	}
}

// A flood with a slow owner and a viewer that does not read (F3-11, F3-13): the owner paces the program and
// receives every byte in order, never evicted; the viewer is never evicted either, it is told it lagged.
func TestSlowOwnerGetsEveryByteAndAStalledViewerLags(t *testing.T) {
	manager, root, shell := realManager(t)
	const total = 4_000_000 // four times the attachment queue and the history
	created, err := manager.Create(context.Background(), CreateRequest{Name: "flood", Command: shellCommand(shell, root, "head -c 4000000 /dev/zero | tr '\\0' x; exec sleep 30")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	owner := Participant{AttachmentID: "att_owner", AccountID: "acct", ClientID: "cli_owner", Role: "owner", ConnectedAt: time.Now(), Dimensions: pty.Dimensions{Columns: 80, Rows: 24}}
	viewer := Participant{AttachmentID: "att_viewer", AccountID: "acct_2", ClientID: "cli_viewer", Role: "viewer", ConnectedAt: time.Now()}
	if _, err := manager.AttachParticipantAtGeneration(created.ID, owner, 0, created.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.AttachParticipantAtGeneration(created.ID, viewer, 0, created.Generation); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var received, next uint64
	var waitFrom uint64 // the end of what this reader holds
	for received < total {
		event, err := manager.WaitNext(ctx, created.ID, owner.AttachmentID, waitFrom)
		if err == nil {
			waitFrom = event.EndSequence
		}
		if err != nil {
			t.Fatalf("owner after %d of %d bytes: %v", received, total, err)
		}
		if next != 0 && event.StartSequence != next {
			t.Fatalf("owner output jumped from %d to %d", next, event.StartSequence)
		}
		next = event.EndSequence
		received += uint64(bytes.Count(event.Data, []byte("x")))
		time.Sleep(time.Millisecond)                                                                   // a slow link
		if err := manager.Acknowledge(created.ID, owner.AttachmentID, event.EndSequence); err != nil { // the owner paces the PTY by these
			t.Fatal(err)
		}
	}
	if _, err := manager.WaitNext(ctx, created.ID, viewer.AttachmentID, 0); !errors.Is(err, ErrAttachmentLagged) {
		t.Fatalf("stalled viewer: %v, want lagged (never evicted)", err)
	}
}

// A browser's screen (its in-band resync) works every time under a flood, not only the first: a control-only
// attachment queues no output, so its end used to stay at the first screen's boundary (F3-13).
func TestBrowserScreenRepeatsUnderAFlood(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "flood", Command: shellCommand(shell, root, "yes 0123456789abcdefghijklmnopqrstuvwxyz")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	participant := Participant{AttachmentID: "att_browser", AccountID: "acc", ClientID: "cli", Role: "owner", ConnectedAt: time.Now(), Browser: true}
	if _, err := manager.AttachLiveParticipantAtGeneration(created.ID, participant, created.Generation); err != nil {
		t.Fatal(err)
	}
	var previous uint64
	for i := 0; i < 5; i++ {
		time.Sleep(100 * time.Millisecond)
		_, boundary, err := manager.BrowserScreenAttachment(created.ID, "att_browser", "acc", "cli", created.Generation)
		if err != nil {
			t.Fatalf("screen %d under a flood: %v", i+1, err)
		}
		if boundary < previous {
			t.Fatalf("screen %d boundary %d went back from %d", i+1, boundary, previous)
		}
		previous = boundary
	}
	// An acknowledgement the browser sent before the last screen arrives after it: stale, and the stream lives on.
	if err := manager.AcknowledgeAtGeneration(created.ID, "att_browser", previous/2, created.Generation); err != nil {
		t.Fatalf("an acknowledgement from before the screen: %v", err)
	}
}

// N6: a window whose size the host does not know yet still paces a flood (an unsized controller cleared all pacing,
// so a 50 MB flood ran free and Ctrl-C waited for the backlog), and typing moves pacing at once.
func TestAWindowWithoutASizePacesAndTypingMovesPacingAtOnce(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "pacing", Command: shellCommand(shell, root, "cat")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	for _, attachment := range []string{"first", "second"} {
		participant := Participant{AttachmentID: attachment, AccountID: "acc_owner", ClientID: "cli_" + attachment, Role: "owner", ConnectedAt: time.Now()}
		if _, err := manager.AttachParticipantAtGeneration(created.ID, participant, 0, created.Generation); err != nil {
			t.Fatal(err)
		}
	}
	session, err := manager.get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	pacer := func() string {
		session.fanout.mu.Lock()
		defer session.fanout.mu.Unlock()
		for id, cursor := range session.fanout.attachments {
			if cursor.backpressure {
				return id
			}
		}
		return ""
	}
	if got := pacer(); got != "first" {
		t.Fatalf("with no sizes and no typing, %q paces; want the first window", got)
	}
	key := InputKey{ClientID: "cli_second", AttachmentID: "second", Generation: created.Generation, InputSequence: 1}
	if _, err := manager.Write(created.ID, key, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if got := pacer(); got != "second" {
		t.Fatalf("right after the second window typed, %q paces; want the second", got)
	}
}

// F3-11: Ctrl-C drops the output already queued for a viewer, as a tty flushes its output on VINTR.
func TestCtrlCDiscardsOutputQueuedForAViewer(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "discard", Command: shellCommand(shell, root, "head -c 300000 /dev/zero | tr '\\0' x; exec sleep 30")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	if _, err := manager.Attach(created.ID, "att_discard", 0); err != nil {
		t.Fatal(err)
	}
	queued := func() uint64 {
		_, bytes, _ := manager.AttachmentStatus(created.ID, "att_discard")
		return bytes
	}
	waitCond(t, manager, created.ID, "att_discard", "the flood queued", func() bool { return queued() >= 300000 })
	key := InputKey{ClientID: "cli", AttachmentID: "att_discard", Generation: created.Generation, InputSequence: 1}
	if !manager.Interrupt(created.ID, key, 3) {
		t.Fatal("Ctrl-C was not taken as the terminal's interrupt")
	}
	if got := queued(); got > 4096 {
		t.Fatalf("%d bytes of flood still queued after Ctrl-C", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := manager.WaitNext(ctx, created.ID, "att_discard", 0); !errors.Is(err, ErrAttachmentLagged) {
		t.Fatalf("after Ctrl-C over a flood the viewer got %v, want ErrAttachmentLagged (a fresh screen)", err)
	}
}

// F3-11: the screen a viewer is resynced to after Ctrl-C already holds what the shell printed in answer to it.
func TestCtrlCResyncScreenHoldsTheAnswer(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "prompt", Command: shellCommand(shell, root, "trap 'echo ANSWER' INT; head -c 300000 /dev/zero | tr '\\0' x; while :; do sleep 0.1; done")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	viewer := Participant{AttachmentID: "att_prompt", AccountID: "acct", ClientID: "cli", Role: "owner", ConnectedAt: time.Now(), Dimensions: pty.Dimensions{Columns: 80, Rows: 24}}
	if _, err := manager.AttachParticipantAtGeneration(created.ID, viewer, 0, created.Generation); err != nil {
		t.Fatal(err)
	}
	waitCond(t, manager, created.ID, "att_prompt", "the flood queued", func() bool {
		_, queued, _ := manager.AttachmentStatus(created.ID, "att_prompt")
		return queued >= 300000
	})
	key := InputKey{ClientID: "cli", AttachmentID: "att_prompt", Generation: created.Generation, InputSequence: 1}
	if !manager.Interrupt(created.ID, key, 3) {
		t.Fatal("Ctrl-C was not taken as the terminal's interrupt")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := manager.WaitNext(ctx, created.ID, "att_prompt", 0); !errors.Is(err, ErrAttachmentLagged) {
		t.Fatalf("after Ctrl-C over a flood the viewer got %v, want ErrAttachmentLagged", err)
	}
	waitCond(t, manager, created.ID, "att_prompt", "the resync screen holding the answer to Ctrl-C", func() bool {
		checkpoint, _, err := manager.BrowserScreenAttachment(created.ID, "att_prompt", "acct", "cli", created.Generation)
		return err == nil && bytes.Contains(checkpoint, []byte("ANSWER"))
	})
}

// F3-11: a lone Ctrl-C is always answered with the cut the host made for it, whatever the terminal mode, so the
// client's hold ends on it: through is the end of the output that predates the key, discarded says the sender's
// queued output up to there was dropped for a screen.
// The shells ignore SIGINT (trap ” INT, inherited by the sleep they exec into): the test interrupts and then writes
// the key, and a program that died of the SIGINT would make that write fail with a stale generation, as it did in CI
// under -race.
func TestLoneCtrlCIsAnsweredWithTheCut(t *testing.T) {
	flood := "trap '' INT; head -c 300000 /dev/zero | tr '\\0' x; exec sleep 30"
	cases := []struct {
		name          string
		script        string
		queued        uint64 // wait for this much queued for the sender before the key
		overtake      bool   // Interrupt first (the read-loop path), else the key is only written
		wantDiscarded bool
		wantThrough   bool
	}{
		{"flood, overtaken", flood, 300000, true, true, true},
		{"small backlog, overtaken", "trap '' INT; printf small; exec sleep 30", 5, true, false, true},
		{"idle, written without the overtake", "trap '' INT; printf prompt; exec sleep 30", 6, false, false, true},
		{"raw mode: the key is data", "stty -isig; printf raw; exec sleep 30", 3, true, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			manager, root, shell := realManager(t)
			created, err := manager.Create(context.Background(), CreateRequest{Name: "answer", Command: shellCommand(shell, root, c.script)})
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close(context.Background(), created.ID)
			if _, err := manager.Attach(created.ID, "att_answer", 0); err != nil {
				t.Fatal(err)
			}
			// The scripts print exactly c.queued bytes, so the output is complete once that much is queued.
			waitCond(t, manager, created.ID, "att_answer", "the output queued", func() bool {
				_, queued, _ := manager.AttachmentStatus(created.ID, "att_answer")
				return queued >= c.queued
			})
			key := InputKey{ClientID: "cli", AttachmentID: "att_answer", Generation: created.Generation, InputSequence: 1}
			if c.overtake {
				handled := manager.Interrupt(created.ID, key, 3)
				if handled != (c.name != "raw mode: the key is data") {
					t.Fatalf("Interrupt handled=%v", handled)
				}
			}
			decision, err := manager.WriteContext(context.Background(), created.ID, key, []byte{3})
			if err != nil || decision.Status != InputAccepted {
				t.Fatalf("Write of the key: %#v, %v", decision, err)
			}
			if decision.InterruptDiscarded != c.wantDiscarded {
				t.Fatalf("discarded=%v, want %v", decision.InterruptDiscarded, c.wantDiscarded)
			}
			if c.wantThrough && decision.InterruptThrough == 0 {
				t.Fatal("the answer carries no cut")
			}
			// Another key is not answered as an interrupt.
			next := key
			next.InputSequence = 2
			other, err := manager.WriteContext(context.Background(), created.ID, next, []byte("x"))
			if err != nil || other.InterruptThrough != 0 || other.InterruptDiscarded {
				t.Fatalf("an ordinary key was answered as an interrupt: %#v, %v", other, err)
			}
		})
	}
}

// Two viewers pressing Ctrl-C almost together each get their own answer: the second Interrupt must not replace the
// first's record, and the viewer the first resynced is resynced for the second key too (its screen is still pending).
func TestTwoViewersPressingCtrlCTogetherAreBothAnswered(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "two", Command: shellCommand(shell, root, "trap '' INT; head -c 300000 /dev/zero | tr '\\0' x; exec sleep 30")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	for _, id := range []string{"att_a", "att_b"} {
		if _, err := manager.Attach(created.ID, id, 0); err != nil {
			t.Fatal(err)
		}
	}
	waitCond(t, manager, created.ID, "att_a", "the flood queued for both viewers", func() bool {
		_, a, _ := manager.AttachmentStatus(created.ID, "att_a")
		_, b, _ := manager.AttachmentStatus(created.ID, "att_b")
		return a >= 300000 && b >= 300000
	})
	keyA := InputKey{ClientID: "cli_a", AttachmentID: "att_a", Generation: created.Generation, InputSequence: 1}
	keyB := InputKey{ClientID: "cli_b", AttachmentID: "att_b", Generation: created.Generation, InputSequence: 1}
	if !manager.Interrupt(created.ID, keyA, 3) || !manager.Interrupt(created.ID, keyB, 3) {
		t.Fatal("a Ctrl-C was not taken as the interrupt")
	}
	for _, key := range []InputKey{keyA, keyB} {
		decision, err := manager.WriteContext(context.Background(), created.ID, key, []byte{3})
		if err != nil || decision.Status != InputAccepted {
			t.Fatalf("%s: write %#v, %v", key.AttachmentID, decision, err)
		}
		if !decision.InterruptDiscarded || decision.InterruptThrough == 0 {
			t.Fatalf("%s: answered discarded=%v through=%d, want its own discarded answer", key.AttachmentID, decision.InterruptDiscarded, decision.InterruptThrough)
		}
	}
}

// An attachment's Ctrl-C record goes with the attachment: it does not pile up per session, and a viewer that attaches
// again under the same ids and starts its input numbering over is not handed the old cut.
func TestInterruptRecordIsDroppedWhenTheAttachmentDetaches(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "record", Command: shellCommand(shell, root, "trap '' INT; head -c 300000 /dev/zero | tr '\\0' x; exec sleep 30")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	session, err := manager.get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Attach(created.ID, "att_rec", 0); err != nil {
		t.Fatal(err)
	}
	waitCond(t, manager, created.ID, "att_rec", "the flood queued", func() bool {
		_, queued, _ := manager.AttachmentStatus(created.ID, "att_rec")
		return queued >= 300000
	})
	key := InputKey{ClientID: "cli", AttachmentID: "att_rec", Generation: created.Generation, InputSequence: 1}
	if !manager.Interrupt(created.ID, key, 3) {
		t.Fatal("Ctrl-C was not taken as the interrupt")
	}
	count := func() int {
		session.interruptMu.Lock()
		defer session.interruptMu.Unlock()
		return len(session.interrupts)
	}
	if count() != 1 {
		t.Fatalf("%d records after the interrupt, want 1", count())
	}
	if err := manager.Detach(created.ID, "att_rec"); err != nil {
		t.Fatal(err)
	}
	if count() != 0 {
		t.Fatalf("%d records after the detach, want 0", count())
	}
	if _, err := manager.Attach(created.ID, "att_rec", 0); err != nil {
		t.Fatal(err)
	}
	// The replay backlog would be cut by any Ctrl-C now (a flooded viewer's answer): drain it, so only a stale record can say discarded.
	for {
		if _, ok, err := manager.Next(created.ID, "att_rec"); err != nil {
			t.Fatal(err)
		} else if !ok {
			break
		}
	}
	decision, err := manager.WriteContext(context.Background(), created.ID, key, []byte{3}) // same ids, numbering over
	if err != nil || decision.Status != InputAccepted {
		t.Fatalf("write: %#v, %v", decision, err)
	}
	if decision.InterruptDiscarded {
		t.Fatal("the reattached viewer was handed the old attachment's discarded answer")
	}
}

// waitCond blocks until cond holds, woken by the attachment's own output notification, not by a timer: the tests that
// wait for a flood to be queued no longer depend on how slow the host is (-race on a shared runner).
func waitCond(t *testing.T, manager *Manager, sessionID, attachmentID, what string, cond func() bool) {
	t.Helper()
	session, err := manager.get(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	session.fanout.mu.Lock()
	cursor := session.fanout.attachments[attachmentID]
	session.fanout.mu.Unlock()
	if cursor == nil {
		t.Fatalf("%s: attachment %s is unknown", what, attachmentID)
	}
	timeout := time.After(60 * time.Second) // only a bound against a hang, never a pace
	for !cond() {
		select {
		case <-cursor.notify:
		case <-timeout:
			t.Fatalf("%s: timed out", what)
		}
	}
}

// A browser resume replays only what this session retains and one attachment can hold, and never for a viewer: the
// caller then sends a screen with the gap marker.
func TestBrowserReplayAttachmentRefusesWhatItCannotReplayExactly(t *testing.T) {
	root := t.TempDir()
	adapter, err := pty.NewAdapter(root)
	if err != nil {
		t.Fatal(err)
	}
	// History drops whole PTY reads, each up to one read buffer: only a limit above that buffer always keeps a
	// tail (here over 8192 bytes), however the kernel splits the output. seq writes more than the limit.
	manager, err := NewManager(ManagerConfig{Launch: func(command pty.Command) (PTYProcess, error) { return adapter.Start(command) }, Random: bytes.NewReader(make([]byte, 128)), HistoryBytes: history.PooledBufferSize + 8192, AttachmentBytes: 128, TerminationTimeout: 3 * time.Second, TerminationGrace: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	shutdownAtEnd(t, manager)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "replay", Command: shellCommand("/bin/sh", root, "seq 1 10000; read line")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	settled := waitLatest(t, manager, created.ID, 58894) // all of seq 1 10000
	earliest, latest := settled.EarliestSequence, settled.LatestSequence
	if latest-earliest <= 64 {
		t.Fatalf("history kept only [%d,%d)", earliest, latest)
	}
	owner := Participant{AttachmentID: "att_owner", AccountID: "acc", ClientID: "cli_owner", Role: "owner", ConnectedAt: time.Now(), Browser: true}
	viewer := Participant{AttachmentID: "att_viewer", AccountID: "acc_v", ClientID: "cli_viewer", Role: "viewer", ConnectedAt: time.Now(), Browser: true}
	interactive := Participant{AttachmentID: "att_interactive", AccountID: "acc_i", ClientID: "cli_interactive", Role: "interactive", ConnectedAt: time.Now(), Browser: true}
	for _, p := range []Participant{owner, viewer, interactive} {
		if _, err := manager.AttachLiveParticipantAtGeneration(created.ID, p, created.Generation); err != nil {
			t.Fatal(err)
		}
	}
	var gap *history.GapError
	if _, _, err := manager.BrowserReplayAttachment(created.ID, owner.AttachmentID, owner.AccountID, owner.ClientID, created.Generation, 1); !errors.As(err, &gap) {
		t.Fatalf("resume past compaction err=%v, want a gap", err)
	}
	if _, _, err := manager.BrowserReplayAttachment(created.ID, owner.AttachmentID, owner.AccountID, owner.ClientID, created.Generation, earliest); !errors.Is(err, ErrResourceLimit) { // more than 128/2 bytes
		t.Fatalf("resume past one attachment's replay err=%v, want the resource limit", err)
	}
	for _, p := range []Participant{viewer, interactive} { // only the owner's page resumes
		if _, _, err := manager.BrowserReplayAttachment(created.ID, p.AttachmentID, p.AccountID, p.ClientID, created.Generation, latest-10); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("%s resume err=%v", p.Role, err)
		}
	}
	events, boundary, err := manager.BrowserReplayAttachment(created.ID, owner.AttachmentID, owner.AccountID, owner.ClientID, created.Generation, latest-10)
	if err != nil || boundary < latest || len(events) == 0 || events[0].StartSequence != latest-10 || events[len(events)-1].EndSequence != boundary {
		t.Fatalf("resume of the last 10 bytes: %d events to %d err=%v", len(events), boundary, err)
	}
}
