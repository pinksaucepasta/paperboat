package daemoncmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
)

// P-14: pb service start and pb doctor --repair start the installed unit an administrator stopped (systemctl stop,
// launchctl bootout, Stop-Service) and then ask paperboatd again. Only an unanswered request starts anything; starting
// as a non-root user escalates; a missing unit names the install; a container (nothing to start) keeps the refusal.
// Before, the unanswered request was the end: "an administrator can start it with sudo systemctl start paperboatd".
func TestAdminDoStartingStartsOnlyAStoppedService(t *testing.T) {
	originalDo, originalCall, originalStart, originalElevated := adminDo, adminCall, startStoppedUnit, runElevated
	t.Cleanup(func() {
		adminDo, adminCall, startStoppedUnit, runElevated = originalDo, originalCall, originalStart, originalElevated
	})
	adminCall = func(context.Context, adminapi.Request) (adminapi.Response, error) { // pb service start waits for the host
		result, _ := json.Marshal(adminapi.Status{Online: true, HostRunning: true, Sessions: true, HostReady: true})
		return adminapi.Response{OK: true, Result: result}, nil
	}
	serving, starts, escalations := false, 0, 0
	var startErr error
	adminDo = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		if !serving {
			return adminapi.Response{}, &adminclient.Refusal{Message: "not running", Cause: adminapi.ErrUnavailable}
		}
		return adminapi.Response{OK: true}, nil
	}
	startStoppedUnit = func(context.Context) error {
		starts++
		if startErr == nil {
			serving = true
		}
		return startErr
	}
	var elevated []string
	escalated := errors.New("sudo refused")
	runElevated = func(_ context.Context, args []string) error {
		escalations++
		elevated = args
		if escalations == 1 {
			serving = true // sudo pb service start started the unit
			return nil
		}
		return escalated
	}
	request := adminapi.Request{Op: adminapi.OpOnline}

	serving = true
	if _, err := AdminDoStarting(t.Context(), request); err != nil || starts != 0 {
		t.Fatalf("running service: starts=%d err=%v", starts, err)
	}
	serving = false
	if _, err := AdminDoStarting(t.Context(), request); err != nil || starts != 1 {
		t.Fatalf("stopped unit: starts=%d err=%v", starts, err)
	}
	serving, startErr = false, hostinstall.ErrNotPrivileged
	if _, err := AdminDoStarting(t.Context(), request); err != nil || escalations != 1 || strings.Join(elevated, " ") != "service start" {
		t.Fatalf("not root: escalations=%d elevated=%q err=%v", escalations, elevated, err)
	}
	serving = false
	if _, err := AdminDoStarting(t.Context(), request); !errors.Is(err, escalated) || escalations != 2 {
		t.Fatalf("not root, sudo refused: escalations=%d err=%v", escalations, err)
	}
	startErr = hostinstall.ErrNotInstalled
	var refusal *adminclient.Refusal
	if _, err := AdminDoStarting(t.Context(), request); !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "pb install") {
		t.Fatalf("missing unit: err=%v", err)
	}
	startStoppedUnit = func(context.Context) error { starts++; return nil } // a container: nothing to start
	if _, err := AdminDoStarting(t.Context(), request); !errors.Is(err, adminapi.ErrUnavailable) {
		t.Fatalf("container: err=%v", err)
	}

	// pb service start goes through it.
	serving, starts = false, 0
	startStoppedUnit = func(context.Context) error { starts++; serving = true; return nil }
	command := ServiceCommand()
	command.SetOut(new(bytes.Buffer))
	command.SetErr(new(bytes.Buffer))
	command.SetArgs([]string{"start"})
	if err := command.ExecuteContext(t.Context()); err != nil || starts != 1 {
		t.Fatalf("pb service start: starts=%d err=%v", starts, err)
	}
}
