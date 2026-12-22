package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
)

func TestExecStartedEventShowsOnePendingEnvironmentLine(t *testing.T) {
	event := tunnel.ExecEvent{OperationID: "operation_1", State: "started", Warnings: []string{"environment_pending"}}
	var out, errOut bytes.Buffer
	ctx := &command.Context{Reader: strings.NewReader(""), Writer: &out, ErrWriter: &errOut}
	if err := writeExecEvent(ctx, nil, event, false, false); err != nil {
		t.Fatal(err)
	}
	if strings.Count(errOut.String(), "\n") != 1 || !strings.Contains(errOut.String(), "pb env unlock") || out.Len() != 0 {
		t.Fatalf("stderr=%q stdout=%q", errOut.String(), out.String())
	}
	out.Reset()
	errOut.Reset()
	if err := writeExecEvent(ctx, json.NewEncoder(&out), event, false, true); err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Event    string          `json:"event"`
		Warnings []launchWarning `json:"warnings"`
	}
	if err := json.Unmarshal(out.Bytes(), &wire); err != nil || wire.Event != "started" || len(wire.Warnings) != 1 || wire.Warnings[0].Code != "environment_pending" || errOut.Len() != 0 {
		t.Fatalf("json=%s stderr=%q err=%v", out.String(), errOut.String(), err)
	}
}

func TestUndeliverableEnvironmentLaunchPointsAtHostShowNotVaultUnlock(t *testing.T) {
	pending := launchWarningLine([]string{"environment_pending"})
	failed := launchWarningLine([]string{"environment_undeliverable"})
	if !strings.Contains(pending, "pending") || !strings.Contains(pending, "pb env unlock") {
		t.Fatalf("pending line=%q", pending)
	}
	if !strings.Contains(failed, "failed") || !strings.Contains(failed, "pb env host show") || strings.Contains(failed, "pending") {
		t.Fatalf("undeliverable line=%q", failed)
	}
}

func TestOfflineEnvironmentLaunchSaysItNeedsPaperboatOnline(t *testing.T) {
	line := launchWarningLine([]string{"environment_offline"})
	if !strings.Contains(line, "needs Paperboat online") || !strings.Contains(line, "pb status") || strings.Contains(line, "\n") || strings.Contains(line, "pending") {
		t.Fatalf("offline line=%q", line)
	}
}

// A launch on the last known ENV is told once to a person, never in JSON output.
func TestHeldEnvironmentLaunchIsOneLineAndNotInJSON(t *testing.T) {
	event := tunnel.ExecEvent{OperationID: "operation_1", State: "started", Warnings: []string{"environment_held"}}
	var out, errOut bytes.Buffer
	ctx := &command.Context{Reader: strings.NewReader(""), Writer: &out, ErrWriter: &errOut}
	if err := writeExecEvent(ctx, nil, event, false, false); err != nil || errOut.String() != "Paperboat did not answer; using the last known ENV.\n" || out.Len() != 0 {
		t.Fatalf("stderr=%q stdout=%q err=%v", errOut.String(), out.String(), err)
	}
	errOut.Reset()
	if err := writeExecEvent(ctx, json.NewEncoder(&out), event, false, true); err != nil || strings.Contains(out.String(), "warnings") || errOut.Len() != 0 {
		t.Fatalf("json=%s stderr=%q err=%v", out.String(), errOut.String(), err)
	}
}
