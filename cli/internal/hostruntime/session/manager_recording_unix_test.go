//go:build darwin || linux

package session

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
	"github.com/pinksaucepasta/paperboat/cli/internal/recording"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
)

func recordingManager(t *testing.T) (*Manager, string, string, hybridkemtest.Key) {
	t.Helper()
	manager, root, shell := realManager(t)
	recorder, err := recordings.Open(recordings.Config{Root: filepath.Join(t.TempDir(), "recordings"), SegmentBytes: 128})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { recorder.Shutdown() })
	manager.config.Recordings = recorder
	team, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return manager, root, shell, team
}

func decryptRecording(t *testing.T, manager *Manager, team hybridkemtest.Key, meta recordings.Meta) string {
	t.Helper()
	var text strings.Builder
	for index := uint32(0); index < meta.Segments; index++ {
		file, err := manager.RecordingSegment(meta.ID, index)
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
		text.Write(plaintext)
	}
	return text.String()
}

func TestRecordingStartsFromTheScreenAndFollowsOutputAndSize(t *testing.T) {
	manager, root, shell, team := recordingManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "rec", Command: shellCommand(shell, root, "printf '\\033]0;my title\\007before'; read line; printf after; read line")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	waitLatest(t, manager, created.ID, uint64(len("\x1b]0;my title\x07before")))
	owner := Participant{AttachmentID: "att_1", AccountID: "acct_1", ClientID: "client_1", Role: "owner", ConnectedAt: time.Now()}
	if _, err := manager.AttachParticipant(created.ID, owner, 0); err != nil {
		t.Fatal(err)
	}
	state, err := manager.StartRecording(created.ID, recordings.StartRequest{TeamID: "team_1", Trigger: recordings.TriggerManual, ActorAccountID: "acct_1", Key: recordings.Key{Generation: 1, Public: team.Public}, QuotaBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := manager.Snapshot(created.ID)
	if err != nil || snapshot.Recording == nil || snapshot.Recording.ID != state.ID || snapshot.Recording.StartedBy != "acct_1" {
		t.Fatalf("snapshot recording %+v %v", snapshot.Recording, err)
	}
	if err := manager.Resize(created.ID, "att_1", pty.Dimensions{Columns: 120, Rows: 35}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Write(created.ID, InputKey{ClientID: "client_1", AttachmentID: "att_1", Generation: created.Generation, InputID: "inp_0001"}, []byte("go\n")); err != nil {
		t.Fatal(err)
	}
	collectUntil(t, manager, created.ID, "att_1", "after")
	meta, err := manager.StopRecording(created.ID, "acct_1", recordings.ReasonStopped)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot, _ := manager.Snapshot(created.ID); snapshot.Recording != nil {
		t.Fatal("REC still set after stop")
	}
	text := decryptRecording(t, manager, team, meta)
	for _, want := range []string{`"height":24`, "before", `"r","120x35"`, "after"} {
		if !strings.Contains(text, want) {
			t.Fatalf("recording lacks %q:\n%s", want, text)
		}
	}
	if title, err := recording.OpenCommand(team.Private, meta.ID, 1, meta.CommandSealed); err != nil || title != "my title" {
		t.Fatalf("title %q %v", title, err)
	}
	if !strings.Contains(strings.Join(meta.Accounts, ","), "acct_1") {
		t.Fatalf("accounts %v", meta.Accounts)
	}
}

func TestRecordingEndsWithItsSession(t *testing.T) {
	manager, root, shell, team := recordingManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "rec", Command: shellCommand(shell, root, "read line")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.StartRecording(created.ID, recordings.StartRequest{TeamID: "team_1", Trigger: recordings.TriggerRule, Key: recordings.Key{Generation: 1, Public: team.Public}, QuotaBytes: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Close(context.Background(), created.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		metas, err := manager.Recordings()
		if err != nil {
			t.Fatal(err)
		}
		if len(metas) == 1 && metas[0].EndReason == recordings.ReasonSessionEnded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("recording did not end with its session: %+v", metas)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func startManualRecording(t *testing.T, manager *Manager, sessionID string, team hybridkemtest.Key) recordings.State {
	t.Helper()
	state, err := manager.StartRecording(sessionID, recordings.StartRequest{TeamID: "team_1", Trigger: recordings.TriggerManual, ActorAccountID: "acct_1", Key: recordings.Key{Generation: 1, Public: team.Public}, QuotaBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// A deleted session leaves no open recording: Delete finalizes it before it returns, so the machine never
// reports a recording of a session that is gone as still recording (X-23: records stayed "recording").
func TestDeletedSessionEndsItsRecordingBeforeDeleteReturns(t *testing.T) {
	manager, root, shell, team := recordingManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "rec", Command: shellCommand(shell, root, "read line")})
	if err != nil {
		t.Fatal(err)
	}
	startManualRecording(t, manager, created.ID, team)
	if _, err := manager.StopRecording(created.ID, "acct_1", recordings.ReasonStopped); err != nil {
		t.Fatal(err)
	}
	startManualRecording(t, manager, created.ID, team)
	if err := manager.Delete(created.ID); err != nil {
		t.Fatal(err)
	}
	if manager.config.Recordings.State(created.ID) != nil {
		t.Fatal("the deleted session still has an active recording")
	}
	metas, err := manager.Recordings()
	if err != nil || len(metas) != 2 {
		t.Fatalf("recordings %+v %v", metas, err)
	}
	for _, meta := range metas {
		if meta.EndedAt == nil {
			t.Fatalf("recording %s of the deleted session is still open", meta.ID)
		}
	}
}

// The machine closes a recording whose session is gone even if its recorder was left active.
func TestCloseInterruptedRecordingEndsARecorderOfAGoneSession(t *testing.T) {
	manager, root, shell, team := recordingManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "rec", Command: shellCommand(shell, root, "read line")})
	if err != nil {
		t.Fatal(err)
	}
	state := startManualRecording(t, manager, created.ID, team)
	gone, err := manager.get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	manager.mu.Lock()
	delete(manager.sessions, created.ID) // the session is gone from the manager; its recorder is not
	manager.mu.Unlock()
	t.Cleanup(func() { // hand the shell back so the manager's shutdown ends it
		manager.mu.Lock()
		manager.sessions[created.ID] = gone
		manager.mu.Unlock()
	})
	meta, err := manager.CloseInterruptedRecording(state.ID)
	if err != nil || meta.EndedAt == nil {
		t.Fatalf("close interrupted: %+v %v", meta, err)
	}
	if manager.config.Recordings.State(created.ID) != nil {
		t.Fatal("the recorder is still active")
	}
}

// A shell started with a recording request is recorded from its first output, a restarted one too, and one that cannot
// be recorded never starts.
func TestShellStartsRecordedOrNotAtAll(t *testing.T) {
	manager, root, shell, team := recordingManager(t)
	request := &recordings.StartRequest{TeamID: "team_1", Trigger: recordings.TriggerManual, ActorAccountID: "acct_1", Key: recordings.Key{Generation: 1, Public: team.Public}, QuotaBytes: 1 << 20}
	ctx := recordings.WithRequest(context.Background(), request)
	ended := func(want int) []recordings.Meta {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			metas, err := manager.Recordings()
			if err != nil {
				t.Fatal(err)
			}
			open := 0
			for _, meta := range metas {
				if meta.EndedAt == nil {
					open++
				}
			}
			if len(metas) == want && open == 0 {
				return metas
			}
			if time.Now().After(deadline) {
				t.Fatalf("recordings %+v, want %d ended", metas, want)
			}
		}
	}
	created, err := manager.Create(ctx, CreateRequest{ID: "ses_rec", Name: "rec", Command: shellCommand(shell, root, "printf first-output; exit 3")})
	if err != nil || created.Recording == nil || created.Recording.StartedBy != "acct_1" {
		t.Fatalf("created %+v %v", created.Recording, err)
	}
	ended(1)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if snapshot, err := manager.Snapshot("ses_rec"); err != nil || snapshot.State == Exited {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("state %s", snapshot.State)
		}
	}
	restarted, err := manager.RestartContext(ctx, "ses_rec")
	if err != nil || restarted.Recording == nil || restarted.Recording.ID == created.Recording.ID {
		t.Fatalf("restarted %+v %v", restarted.Recording, err)
	}
	for _, meta := range ended(2) {
		if text := decryptRecording(t, manager, team, meta); !strings.Contains(text, "first-output") {
			t.Fatalf("recording lacks the first output:\n%s", text)
		}
	}
	launch, launched := manager.config.Launch, 0
	manager.config.Launch = func(command pty.Command) (PTYProcess, error) { launched++; return launch(command) }
	bad := *request
	bad.QuotaBytes = 0 // refused by the recordings store
	if _, err := manager.Create(recordings.WithRequest(context.Background(), &bad), CreateRequest{Name: "refused", Command: shellCommand(shell, root, "exit")}); !errors.Is(err, recordings.ErrInvalid) {
		t.Fatalf("refused create: %v", err)
	}
	manager.config.Recordings = nil
	if _, err := manager.Create(ctx, CreateRequest{Name: "refused", Command: shellCommand(shell, root, "exit")}); !errors.Is(err, ErrRecordingUnavailable) {
		t.Fatalf("create on a host without recordings: %v", err)
	}
	if launched != 0 || len(manager.List()) != 1 {
		t.Fatalf("%d shells started, %d sessions", launched, len(manager.List()))
	}
}

// heldCloseIO holds the end of a shell's capture until released.
type heldCloseIO struct {
	PTYProcess
	release chan struct{}
}

func (p heldCloseIO) CloseIO() error {
	<-p.release
	return p.PTYProcess.CloseIO()
}

// A restart while the last shell's recording is still closing waits for it: it used to be refused as "already recorded".
func TestRestartWaitsForTheEndingRecording(t *testing.T) {
	manager, root, shell, team := recordingManager(t)
	ending, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	recorder, err := recordings.Open(recordings.Config{Root: filepath.Join(t.TempDir(), "held"), Now: func() time.Time {
		if calls.Add(1) == 2 { // the first is the start of the recording, the second its end
			close(ending)
			<-release
		}
		return time.Now()
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { recorder.Shutdown() })
	manager.config.Recordings = recorder
	ctx := recordings.WithRequest(context.Background(), &recordings.StartRequest{TeamID: "team_1", Trigger: recordings.TriggerManual, ActorAccountID: "acct_1", Key: recordings.Key{Generation: 1, Public: team.Public}, QuotaBytes: 1 << 20})
	created, err := manager.Create(ctx, CreateRequest{ID: "ses_rec", Name: "rec", Command: shellCommand(shell, root, "printf output-once; exit 3")})
	if err != nil {
		t.Fatal(err)
	}
	<-ending
	type answer struct {
		snapshot Snapshot
		err      error
	}
	restarted := make(chan answer, 1)
	go func() {
		snapshot, err := manager.RestartContext(ctx, "ses_rec")
		restarted <- answer{snapshot, err}
	}()
	select {
	case got := <-restarted:
		close(release)
		t.Fatalf("restart answered while the old recording was closing: %+v %v", got.snapshot.Recording, got.err)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	got := <-restarted
	if got.err != nil || got.snapshot.Recording == nil || got.snapshot.Recording.ID == created.Recording.ID {
		t.Fatalf("restarted %+v %v", got.snapshot.Recording, got.err)
	}
	for deadline := time.Now().Add(5 * time.Second); recorder.State("ses_rec") != nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the second recording did not end")
		}
	}
	metas, err := manager.Recordings()
	if err != nil || len(metas) != 2 {
		t.Fatalf("recordings %+v %v", metas, err)
	}
	for _, meta := range metas {
		if text := decryptRecording(t, manager, team, meta); strings.Count(text, "output-once") != 1 {
			t.Fatalf("a recording does not hold exactly its own shell's output:\n%s", text)
		}
	}
}

// A closed shell whose capture ends only after the restart leaves the new shell's recording alone.
func TestLateEndOfAClosedShellKeepsTheNewRecording(t *testing.T) {
	manager, root, shell, team := recordingManager(t)
	launch, release, first := manager.config.Launch, make(chan struct{}), true
	manager.config.Launch = func(command pty.Command) (PTYProcess, error) {
		process, err := launch(command)
		if err != nil || !first {
			return process, err
		}
		first = false
		return heldCloseIO{process, release}, nil
	}
	ctx := recordings.WithRequest(context.Background(), &recordings.StartRequest{TeamID: "team_1", Trigger: recordings.TriggerManual, ActorAccountID: "acct_1", Key: recordings.Key{Generation: 1, Public: team.Public}, QuotaBytes: 1 << 20})
	if _, err := manager.Create(ctx, CreateRequest{ID: "ses_rec", Name: "rec", Command: shellCommand(shell, root, "exec sleep 60")}); err != nil {
		t.Fatal(err)
	}
	_, err := manager.Close(context.Background(), "ses_rec")
	if err != nil {
		close(release)
		t.Fatal(err)
	}
	restarted, err := manager.RestartContext(ctx, "ses_rec")
	close(release)
	if err != nil || restarted.Recording == nil {
		t.Fatalf("restarted %+v %v", restarted.Recording, err)
	}
	for end := time.Now().Add(300 * time.Millisecond); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if state := manager.config.Recordings.State("ses_rec"); state == nil || state.ID != restarted.Recording.ID {
			t.Fatalf("the old shell's end stopped the new recording: %+v", state)
		}
	}
}
