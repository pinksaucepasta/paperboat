//go:build darwin || linux

package hostdproto

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

func TestSocketAnswersHostdAndWorkerDiagnostics(t *testing.T) {
	config := testSocketConfig(t)
	config.WorkerDiagnostics = func(_ context.Context, item string) (procdiag.Answer, error) {
		return procdiag.Answer{Drops: &procdiag.Drops{ErrorsFloodLimited: 4}}, nil
	}
	_, cancel, done := startSocketServer(t, config)
	defer stopSocketServer(t, cancel, done)
	// Heap collection under -race outlasts the 1 s of testSocketClient; 10 s is only a hang guard.
	client, err := NewClient(config.SocketPath, config.Token, 10*time.Second, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range procdiag.Profiles {
		answer, err := Diagnostics(t.Context(), client, procdiag.ProcessHostd, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if profile, err := procdiag.Unpack(name, answer); err != nil || name == "goroutine" && !strings.Contains(string(profile.Text), "goroutine ") {
			t.Fatalf("%s: err=%v", name, err)
		}
	}
	answer, err := Diagnostics(t.Context(), client, procdiag.ProcessWorker, procdiag.ItemDrops)
	if err != nil || answer.Drops == nil || answer.Drops.ErrorsFloodLimited != 4 {
		t.Fatalf("answer=%+v err=%v", answer, err)
	}
}

func TestDiagnosticsRequestNamesOnlyKnownProcessesAndItems(t *testing.T) {
	good := WorkerControlRequest{Operation: "diagnostics", Process: procdiag.ProcessWorker, Item: "heap"}
	if err := good.validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []WorkerControlRequest{
		{Operation: "diagnostics", Process: "daemon", Item: "heap"},
		{Operation: "diagnostics", Process: procdiag.ProcessHostd, Item: "allocs"},
		{Operation: "diagnostics", Process: procdiag.ProcessHostd, Item: "heap", WorkerID: "runtime-1"},
		{Operation: "open_ssh", Process: procdiag.ProcessHostd},
		{Operation: "stop_active", Item: "heap"},
	} {
		if bad.validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}
