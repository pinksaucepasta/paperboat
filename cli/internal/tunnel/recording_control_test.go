package tunnel

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

// Start and stop travel on the attachment and return the host's answer: the recording, or its refusal
// code for the CLI to explain.
func TestRecordingControlTravelsOnTheAttachment(t *testing.T) {
	message := newEarlyOutputMessageConnection()
	connection, err := newInitializedHelperTerminalConn(context.Background(), message, &resolver.TerminalTarget{SessionID: "ses_rec", CWD: "/workspace"}, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = message.Close(); connection.finish(0, nil) }()
	link := RecordingController(connection)
	if link.RecordingSessionID() != "ses_rec" {
		t.Fatalf("session %q", link.RecordingSessionID())
	}
	state, err := link.RecordingControl(context.Background(), wire.ActionStart)
	if err != nil || state == nil || state.ID != "rec_00000000-0000-4000-8000-000000000001" || state.StartedBy != "acct_1" {
		t.Fatalf("start %+v %v", state, err)
	}
	var refused *RecordingRefusedError
	if _, err := link.RecordingControl(context.Background(), wire.ActionStop); !errors.As(err, &refused) || refused.RemoteCode() != wire.ErrorForbidden {
		t.Fatalf("stop refusal %v", err)
	}
	if _, err := link.RecordingControl(context.Background(), "record-everything"); err == nil {
		t.Fatal("an unknown action was sent")
	}
}

// pb connect carries the native terminal as a cursorTerminal; the daemon registers what it dialed, so the
// wrapper has to be the controller too (it was not: `pb recordings start` found no attachment on a device).
func TestCursorTerminalControlsItsSessionsRecording(t *testing.T) {
	message := newEarlyOutputMessageConnection()
	helper, err := newInitializedHelperTerminalConn(context.Background(), message, &resolver.TerminalTarget{SessionID: "ses_rec", CWD: "/workspace"}, 4)
	if err != nil {
		t.Fatal(err)
	}
	terminal := newCursorTerminal(context.Background(), helper, &atomic.Int64{}, func(int) {})
	defer func() { _ = terminal.Close(); _ = message.Close(); helper.finish(0, nil) }()
	var link Conn = terminal // what Dial returns
	controller, ok := link.(RecordingController)
	if !ok {
		t.Fatal("the dialed terminal is not a RecordingController")
	}
	if controller.RecordingSessionID() != "ses_rec" {
		t.Fatalf("session %q", controller.RecordingSessionID())
	}
	state, err := controller.RecordingControl(context.Background(), wire.ActionStart)
	if err != nil || state == nil || state.StartedBy != "acct_1" {
		t.Fatalf("start %+v %v", state, err)
	}
}

// The REC state of a link reaches an observer synchronously, so the local API can send it before the first output
// (CHECKLIST F25-02). Through the reconnect supervisor it arrived after the first output on a device.
func TestCursorTerminalTellsARecordingObserverAtOnce(t *testing.T) {
	message := newEarlyOutputMessageConnection()
	helper, err := newInitializedHelperTerminalConn(context.Background(), message, &resolver.TerminalTarget{SessionID: "ses_rec", CWD: "/workspace"}, 4)
	if err != nil {
		t.Fatal(err)
	}
	terminal := newCursorTerminal(context.Background(), helper, &atomic.Int64{}, func(int) {})
	defer func() { _ = terminal.Close(); _ = message.Close(); helper.finish(0, nil) }()
	helper.recordingState.report("rec_a")
	var got []string
	terminal.ObserveRecording(func(id string) { got = append(got, id) })
	if len(got) != 1 || got[0] != "rec_a" {
		t.Fatalf("observer told %v at registration, want [rec_a]", got)
	}
	helper.recordingState.report("")
	if len(got) != 2 || got[1] != "" {
		t.Fatalf("a change was not delivered in order: %v", got)
	}
}

// The reconnect supervisor and the local API both observe one link; neither may replace the other's registration.
func TestRecordingStateTellsEveryObserver(t *testing.T) {
	var state recordingState
	var first, second []string
	state.observe(func(id string) { first = append(first, id) })
	state.report("rec_a")
	state.observe(func(id string) { second = append(second, id) })
	state.report("")
	if fmt.Sprint(first) != "[rec_a ]" || fmt.Sprint(second) != "[rec_a ]" {
		t.Fatalf("first %v second %v", first, second)
	}
}

// A stop answered right before the link closed or the ctx was canceled has both ready: the answer that was
// received must win every time (a random pick refused a delivered stop as transport lost or canceled).
func TestRecordingOutcomeKeepsAnAnswerThatArrivedBeforeDoneOrCancel(t *testing.T) {
	connection := &helperTerminalConn{done: make(chan struct{})}
	close(connection.done)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 200; i++ {
		response := make(chan helperFrame, 1)
		response <- helperFrame{Type: "response", Payload: []byte(`{"result":{"recording":null}}`)}
		if state, err := connection.recordingOutcome(ctx, wire.ActionStop, response); err != nil || state != nil {
			t.Fatalf("draw %d: a received answer was reported as %+v %v", i, state, err)
		}
	}
}

// --record on the first attach: the host is asked with the create, a terminal that already ran says the recording
// starts there, a refusal keeps its code, and an answer without a recording never becomes an unrecorded terminal.
func TestRecordAttachesOnlyToARecordedTerminal(t *testing.T) {
	open := func(create, attach string) ([]string, *helperTerminalConn, map[string]any, error) {
		message := newEarlyOutputMessageConnection()
		message.answers = map[string]string{"create": create, "attach": attach}
		t.Cleanup(func() { _ = message.Close() })
		var notices []string
		target := &resolver.TerminalTarget{SessionID: "ses_rec", CWD: "/workspace", RestartIfNotRunning: true, Record: true, LaunchWarningSink: func(codes []string) { notices = append(notices, codes...) }}
		link, err := newInitializedHelperTerminalConn(context.Background(), message, target, 4)
		return notices, link, message.asked["create"], err
	}
	const recorded = `{"result":{"stream_id":7,"attachment_lease":1,"attachment_id":"att_1","session":{"snapshot":{"generation":1,"recording":{"id":"rec_00000000-0000-4000-8000-000000000001","trigger":"manual","started_at":"2026-11-11T00:00:00Z"}}}}}`
	const unrecorded = `{"result":{"stream_id":7,"attachment_lease":1,"attachment_id":"att_1","session":{"snapshot":{"generation":1}}}}`
	for name, c := range map[string]struct {
		create, attach string
		notices        []string
		refusal        string
	}{
		"fresh":            {`{"result":{"generation":1}}`, recorded, nil, ""},
		"already running":  {`{"result":{"generation":1,"state":"running","existing":true,"recording_started":true}}`, recorded, []string{resolver.TerminalRecordingFromHere}, ""},
		"already recorded": {`{"result":{"generation":1,"state":"running","existing":true}}`, recorded, nil, ""},
		"refused":          {`{"code":"recording_owner_only","retryable":false}`, recorded, nil, wire.ErrorOwnerOnly},
		"not recorded":     {`{"result":{"generation":1}}`, unrecorded, nil, wire.ErrorUnavailable},
	} {
		notices, link, asked, err := open(c.create, c.attach)
		if asked["record"] != true || fmt.Sprint(notices) != fmt.Sprint(c.notices) {
			t.Errorf("%s: asked %v, notices %v", name, asked["record"], notices)
		}
		var refused *helperRemoteError
		if c.refusal != "" {
			if !errors.As(err, &refused) || refused.LocalAPICode() != c.refusal {
				t.Errorf("%s: %v, want %s", name, err, c.refusal)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var id string
		link.ObserveRecording(func(current string) { id = current })
		if id != "rec_00000000-0000-4000-8000-000000000001" {
			t.Errorf("%s: recording %q", name, id)
		}
		link.finish(0, nil)
	}
}
