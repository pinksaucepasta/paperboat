package daemoncmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

func stubServiceLifecycle(t *testing.T, calls *[]string) {
	t.Helper()
	oldStart, oldStop, oldReady, oldStopped, oldSet, oldNow, oldInspect := startDaemonService, stopDaemonService, awaitDaemonReady, awaitDaemonStopped, setOwnerStopped, ownerStoppedNow, inspectDaemonService
	oldHostd := probeHostdNow
	probeHostdNow = func(context.Context) (HostdHealth, error) { return HostdHealth{}, nil }
	t.Cleanup(func() {
		probeHostdNow = oldHostd
		startDaemonService, stopDaemonService, awaitDaemonReady, awaitDaemonStopped, setOwnerStopped, ownerStoppedNow, inspectDaemonService = oldStart, oldStop, oldReady, oldStopped, oldSet, oldNow, oldInspect
	})
	startDaemonService = func(context.Context, string) error { *calls = append(*calls, "daemon-start"); return nil }
	stopDaemonService = func(context.Context, string) error { *calls = append(*calls, "daemon-stop"); return nil }
	awaitDaemonReady = func(context.Context) error { return nil }
	awaitDaemonStopped = func(context.Context, string) error { return nil }
	setOwnerStopped = func(_ context.Context, stopped bool) error {
		*calls = append(*calls, map[bool]string{true: "hostd-stop", false: "hostd-start"}[stopped])
		return nil
	}
}

func runServiceCommand(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := serviceCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(context.Background())
	return out.String(), err
}

func TestServiceStopStopsTheDaemonAndTakesTheMachineOffline(t *testing.T) {
	var calls []string
	stubServiceLifecycle(t, &calls)
	out, err := runServiceCommand(t, "stop")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "daemon-stop,hostd-stop" {
		t.Fatalf("calls = %v; stop must stop the daemon and park hostd", calls)
	}
	if !strings.Contains(out, "offline until `pb service start`") {
		t.Fatalf("output %q does not say the machine is offline", out)
	}
}

func TestServiceStartBringsTheMachineServiceBackBeforeTheDaemon(t *testing.T) {
	var calls []string
	stubServiceLifecycle(t, &calls)
	if _, err := runServiceCommand(t, "start"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "hostd-start,daemon-start" {
		t.Fatalf("calls = %v", calls)
	}
}

func TestServiceStopAndStartWithoutAMachineServiceOnlyTouchTheDaemon(t *testing.T) {
	var calls []string
	stubServiceLifecycle(t, &calls)
	setOwnerStopped = func(context.Context, bool) error { return errNoHostd }
	out, err := runServiceCommand(t, "stop")
	if err != nil || strings.Contains(out, "offline") {
		t.Fatalf("stop without hostd: %q, %v", out, err)
	}
	if _, err := runServiceCommand(t, "start"); err != nil {
		t.Fatal(err)
	}
}

func TestServiceStopReportsAMachineServiceThatDidNotStop(t *testing.T) {
	var calls []string
	stubServiceLifecycle(t, &calls)
	setOwnerStopped = func(context.Context, bool) error { return errors.New("refused") }
	if _, err := runServiceCommand(t, "stop"); err == nil {
		t.Fatal("stop claimed success while hostd kept serving")
	}
}

func TestServiceStatusSaysStoppedByOwner(t *testing.T) {
	var calls []string
	stubServiceLifecycle(t, &calls)
	inspectDaemonService = func(context.Context, string) (localdaemon.ServiceState, error) {
		return localdaemon.ServiceState{Installed: true}, nil
	}
	ownerStoppedNow = func(context.Context) bool { return true }
	out, err := runServiceCommand(t, "status", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &envelope); err != nil {
		t.Fatalf("%q: %v", out, err)
	}
	result := envelope.Data
	if result["status"] != OwnerStoppedStatus || result["stopped_by_owner"] != true || result["host_services_running"] != false {
		t.Fatalf("status = %v", result)
	}
}

func TestSetHostdOwnerStoppedWaitsForTheRestartedHostd(t *testing.T) {
	old, oldPoll := hostdOwnerControl, ownerPollInterval
	t.Cleanup(func() { hostdOwnerControl, ownerPollInterval = old, oldPoll })
	ownerPollInterval = time.Millisecond
	answers := 0
	var sent []string
	hostdOwnerControl = func(_ context.Context, operation string) (bool, error) {
		sent = append(sent, operation)
		if operation == hostdproto.OwnerState {
			answers++
			if answers < 3 {
				return false, errors.New("restarting")
			}
		}
		return true, nil
	}
	if err := setHostdOwnerStopped(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if sent[0] != hostdproto.OwnerStop || answers != 3 {
		t.Fatalf("sent %v", sent)
	}
	hostdOwnerControl = func(context.Context, string) (bool, error) { return false, errNoHostd }
	if err := setHostdOwnerStopped(context.Background(), false); !errors.Is(err, errNoHostd) {
		t.Fatalf("no hostd: %v", err)
	}
}

// A `pb service start` that lands while an update swaps hostd generations (the old parked one stopped, the new one
// not yet on the socket) is retried until the new hostd takes it, not lost.
func TestServiceStartDuringHostdSwitchIsRetried(t *testing.T) {
	old, oldPoll := hostdOwnerControl, ownerPollInterval
	t.Cleanup(func() { hostdOwnerControl, ownerPollInterval = old, oldPoll })
	ownerPollInterval = time.Millisecond
	refused, started := 0, false
	hostdOwnerControl = func(_ context.Context, operation string) (bool, error) {
		if refused < 3 {
			refused++
			return false, errors.New("dial hostd socket: connection refused")
		}
		if operation == hostdproto.OwnerStart {
			started = true
		}
		return !started, nil
	}
	if err := setHostdOwnerStopped(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if !started {
		t.Fatal("owner_start was never delivered")
	}
}
