package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

func TestExecRecordingIsAJSONFieldOnlyAndOnlyWhenRecorded(t *testing.T) {
	recorded := tunnel.ExecEvent{OperationID: "operation_1", State: "started",
		Recording: &wire.State{ID: "rec_00000000-0000-4000-8000-000000000001", Trigger: wire.TriggerRule, StartedAt: time.Now()}}
	for _, c := range []struct {
		event tunnel.ExecEvent
		want  string
	}{{recorded, `"recording":{"id":"rec_00000000-0000-4000-8000-000000000001","trigger":"rule"}`}, {tunnel.ExecEvent{OperationID: "operation_1", State: "started"}, ""}} {
		var out, errOut bytes.Buffer
		ctx := &command.Context{Reader: strings.NewReader(""), Writer: &out, ErrWriter: &errOut}
		if err := writeExecEvent(ctx, json.NewEncoder(&out), c.event, false, true); err != nil {
			t.Fatal(err)
		}
		if c.want != "" && !strings.Contains(out.String(), c.want) || c.want == "" && strings.Contains(out.String(), "recording") || errOut.Len() != 0 {
			t.Fatalf("json=%s stderr=%q", out.String(), errOut.String())
		}
		out.Reset()
		if err := writeExecEvent(ctx, nil, c.event, false, false); err != nil || out.Len() != 0 || errOut.Len() != 0 {
			t.Fatalf("without --json a recorded run printed stdout=%q stderr=%q (%v)", out.String(), errOut.String(), err)
		}
	}
}

func TestExecRecordRefusalUsesTheRecordingsStartWording(t *testing.T) {
	for _, code := range []string{wire.ErrorForbidden, wire.ErrorUnavailable} {
		if !execRecordingRefusal(code) || recordingRefusals[code] == "" {
			t.Fatalf("%s is not a --record refusal", code)
		}
	}
	if execRecordingRefusal("exec_failed") {
		t.Fatal("another failure counted as a --record refusal")
	}
}

// A refused --record is a refusal, never a usage error: exit 125, pb recordings start's wording, no command usage,
// with and without --json; a machine that cannot start an asked-for recording answers the same way (not exec_failed).
func TestExecRecordRefusalExits125WithItsWording(t *testing.T) {
	for _, code := range []string{wire.ErrorForbidden, wire.ErrorUnavailable} {
		want := sentence(recordingRefusals[code])
		remote := &localapi.RemoteError{Code: code, Message: "refused", StatusCode: 403}
		for _, presented := range []bool{false, true} {
			err := execCommandFailure{cause: remote, code: 125, presented: presented}
			failure := classifyCommandFailure(err)
			if failure.kind != commandRejected || presentedCommandExitCode(failure) != 125 || commandFailureMessage(err, failure) != want {
				t.Fatalf("%s presented=%v: kind %v exit %d message %q", code, presented, failure.kind, presentedCommandExitCode(failure), commandFailureMessage(err, failure))
			}
		}
		if got := safeExecError(remote); got != want {
			t.Fatalf("%s --json detail %q", code, got)
		}
	}
	if publicExecErrorCode(wire.ErrorUnavailable) != wire.ErrorUnavailable {
		t.Fatal("a recording that could not start is reported as exec_failed")
	}
	for _, jsonOutput := range []bool{false, true} {
		var stdout, stderr bytes.Buffer
		err := finishExecResult(&stdout, &stderr, "operation_1", jsonOutput, true, 0, &tunnel.RemoteExecError{Code: wire.ErrorUnavailable})
		var failure execCommandFailure
		if kind := classifyCommandFailure(err).kind; kind != commandRejected {
			t.Fatalf("json=%v: a recording that could not start is classified %v, not a refusal", jsonOutput, kind)
		}
		if !errors.As(err, &failure) || failure.code != 125 || !jsonOutput && !strings.Contains(stderr.String(), sentence(recordingRefusals[wire.ErrorUnavailable])) {
			t.Fatalf("json=%v: %v stderr=%q", jsonOutput, err, stderr.String())
		}
	}
}

// A Windows exit code past MaxInt32 travels as its int32 bits; the list prints the code Windows reported.
func TestRecordingListPrintsWindowsExitCodesUnsigned(t *testing.T) {
	for code, want := range map[int32]string{0: "exit 0", 3: "exit 3", -1073741819: "exit 3221225477"} {
		if got := execColumns(wire.Recording{ExitCode: &code}, "", false); !strings.Contains(got, want) {
			t.Errorf("exit %d printed %q, want %q", code, got, want)
		}
	}
}
