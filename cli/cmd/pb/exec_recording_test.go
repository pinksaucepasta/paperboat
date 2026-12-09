package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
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
