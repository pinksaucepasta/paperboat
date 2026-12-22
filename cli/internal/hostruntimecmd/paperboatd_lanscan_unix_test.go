//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	services "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

func startSleeper(t *testing.T, attr *syscall.SysProcAttr) *exec.Cmd {
	t.Helper()
	command := exec.Command("sleep", "60")
	command.SysProcAttr = attr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
	return command
}

// The host child and its worker share a process group; a command run for a person, another program and a stopped host do not.
func TestHostWorkerIsOnlyTheHostChildsOwnGroup(t *testing.T) {
	leader := startSleeper(t, &syscall.SysProcAttr{Setsid: true})
	other := startSleeper(t, &syscall.SysProcAttr{Setpgid: true})
	d := newPaperboatd(&unixPlatform{}, statedir.Install{LoginUser: "alice"}, io.Discard, io.Discard)
	if d.HostWorker(leader.Process.Pid) {
		t.Fatal("a process was taken for the worker while no host child runs")
	}
	d.host = &unixHost{command: leader}
	for name, tc := range map[string]struct {
		pid  int
		want bool
	}{
		"the host child": {leader.Process.Pid, true}, "a command in its own group": {other.Process.Pid, false},
		"this process": {os.Getpid(), false}, "unknown": {0, false},
	} {
		if got := d.HostWorker(tc.pid); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestLANScanRunsAsRootOnAMacOnlyAndOnceAtATime(t *testing.T) {
	previous := lanScan
	t.Cleanup(func() { lanScan = previous })
	root := newPaperboatd(&unixPlatform{root: true}, statedir.Install{LoginUser: "alice"}, io.Discard, io.Discard)
	lanScan = func(_ context.Context, warm bool) ([]services.Neighbor, error) {
		if _, err := root.LANScan(context.Background(), adminapi.LANScanArgs{}); err == nil || errors.Is(err, adminapi.ErrNotRoot) {
			t.Errorf("a second scan beside this one: %v", err)
		}
		return []services.Neighbor{{IP: "192.168.1.20"}}, nil
	}
	found, err := root.LANScan(context.Background(), adminapi.LANScanArgs{Warm: true})
	if runtime.GOOS == "darwin" && (err != nil || len(found.Items) != 1) || runtime.GOOS != "darwin" && !errors.Is(err, adminapi.ErrNotRoot) {
		t.Fatalf("as root: %+v, %v", found, err)
	}
	user := newPaperboatd(&unixPlatform{}, statedir.Install{LoginUser: "alice"}, io.Discard, io.Discard)
	if _, err := user.LANScan(context.Background(), adminapi.LANScanArgs{}); !errors.Is(err, adminapi.ErrNotRoot) {
		t.Fatalf("without root: %v", err)
	}
}
