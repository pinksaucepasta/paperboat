//go:build darwin || linux

package hostruntimecmd

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

func fakeStray(t *testing.T, executable string) (*[]syscall.Signal, *bool) {
	t.Helper()
	var signals []syscall.Signal
	answers := true
	oldExe, oldSignal, oldAnswers, oldOwn, oldWait := strayExecutable, straySignal, strayAnswers, strayOwnExecutable, strayStopWait
	t.Cleanup(func() {
		strayUnit = processUnit
		strayExecutable, straySignal, strayAnswers, strayOwnExecutable, strayStopWait = oldExe, oldSignal, oldAnswers, oldOwn, oldWait
	})
	strayOwnExecutable = func() (string, error) { return "/opt/pb/users/u1000/bin/pb", nil }
	strayExecutable = func(int) (string, error) { return executable, nil }
	strayUnit = func(int) string { return "user@1000.service" }
	straySignal = func(_ int, signal syscall.Signal) error {
		signals = append(signals, signal)
		answers = signal != syscall.SIGKILL // the stray ignores SIGTERM
		return nil
	}
	strayAnswers = func(string) bool { return answers }
	strayStopWait = 20 * time.Millisecond
	return &signals, &answers
}

// pb-pair-us 2026-12-05: a hostd left outside its unit kept serving the fixed socket and every install failed readiness.
func TestStopStrayHostdStopsOwnAccountsInstalledHostd(t *testing.T) {
	signals, _ := fakeStray(t, "/opt/pb/users/u1000/releases/pins/abc/pb (deleted)")
	active := &hostdproto.ActiveSocketError{Path: "/run/hostd.sock", PID: 4242, UID: os.Geteuid()}
	if err := stopStrayHostd(active); err != nil {
		t.Fatal(err)
	}
	if len(*signals) != 2 || (*signals)[0] != syscall.SIGTERM || (*signals)[1] != syscall.SIGKILL {
		t.Fatalf("signals = %v, want SIGTERM then SIGKILL", *signals)
	}
}

func TestStopStrayHostdRefusesForeignProcess(t *testing.T) {
	for name, active := range map[string]*hostdproto.ActiveSocketError{
		"other executable": {Path: "/run/hostd.sock", PID: 4242, UID: os.Geteuid()},
		"other account":    {Path: "/run/hostd.sock", PID: 4242, UID: os.Geteuid() + 1},
	} {
		t.Run(name, func(t *testing.T) {
			exe := "/opt/pb/users/u1000/bin/pb"
			if name == "other executable" {
				exe = "/opt/pb/users/u10000/bin/pb" // a prefix of the folder name is not the folder
			}
			signals, _ := fakeStray(t, exe)
			err := stopStrayHostd(active)
			if err == nil || !strings.Contains(err.Error(), "process 4242") || !strings.Contains(err.Error(), exe) || !strings.Contains(err.Error(), "stop that process") {
				t.Fatalf("error = %v, want one naming process 4242, %s and what to do", err, exe)
			}
			if len(*signals) != 0 {
				t.Fatalf("signalled a foreign process: %v", *signals)
			}
		})
	}
}

func TestStopStrayHostdLeavesUnitOwnedHostdToItsUnit(t *testing.T) {
	signals, _ := fakeStray(t, "/opt/pb/users/u1000/bin/pb")
	strayUnit = func(int) string { return "paperboat-hostd-u1000-abc.service" }
	err := stopStrayHostd(&hostdproto.ActiveSocketError{Path: "/run/hostd.sock", PID: 4242, UID: os.Geteuid()})
	if err == nil || !strings.Contains(err.Error(), "paperboat-hostd-u1000-abc.service") || len(*signals) != 0 {
		t.Fatalf("error = %v, signals = %v; want a refusal naming the unit and no signal", err, *signals)
	}
}
