//go:build linux || darwin

package hostinstall

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"testing"
	"time"

	documentation "github.com/pinksaucepasta/paperboat/cli/docs"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Restored from main (purge_halfinstall_unix_test.go). F1-09 (a test Mac): a failed pair left a half-installed Mac
// that uninstall could not clear. Here the install stopped before registering the launchd job: the binary, the
// record, the state, a stale socket file and a running pb are there, no job. Uninstall clears all of it, stops only
// the installed pb, and a second run over the clean machine is a no-op that still succeeds.
func TestDarwinPurgeClearsAHalfInstallAndIsIdempotent(t *testing.T) {
	h, commands := testHost(t, "darwin")
	h.unitPath = filepath.Join(filepath.Dir(h.unitPath), "com.pinksaucepasta.paperboatd.plist")
	h.manDir = filepath.Join(t.TempDir(), "man")
	if err := documentation.Install(h.manDir); err != nil {
		t.Fatal(err)
	}
	plantHalfInstall(t, h)
	alive := true
	var signals []syscall.Signal
	h.processes = func(_ context.Context, binary string, _ int) ([]int, error) {
		if binary != h.binary {
			t.Errorf("process scan for %s", binary)
		}
		if alive {
			return []int{900}, nil
		}
		return nil, nil
	}
	h.signal = func(pid int, sig syscall.Signal) error {
		if pid != 900 {
			t.Errorf("signalled pid %d", pid)
		}
		signals = append(signals, sig)
		alive = alive && sig != syscall.SIGTERM
		return nil
	}
	if err := h.uninstall(context.Background()); err != nil {
		t.Fatalf("half-install uninstall: %v", err)
	}
	for _, path := range []string{h.binary, statedir.Base(), statedir.RunDir(), filepath.Join(h.manDir, "man1", "pb.1")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s survived the half-install uninstall: %v", path, err)
		}
	}
	if !slices.Equal(signals, []syscall.Signal{syscall.SIGTERM}) || alive {
		t.Fatalf("signals %v, installed pb still running %v", signals, alive)
	}
	if len(*commands) != 0 {
		t.Fatalf("commands for a job that was never registered: %q", *commands)
	}

	signals = nil
	if err := h.uninstall(context.Background()); err != nil {
		t.Fatalf("second uninstall: %v", err)
	}
	if len(*commands) != 0 || len(signals) != 0 {
		t.Fatalf("second uninstall acted: commands %q, signals %v", *commands, signals)
	}

	// The process scan the uninstall stops by names only the installed binary's processes: a foreign program of
	// the same account keeps running.
	if runtime.GOOS == "linux" {
		ours, foreign := startSleeper(t, filepath.Join(t.TempDir(), "pb")), startSleeper(t, "")
		binary, err := filepath.EvalSymlinks(ours.Path) // /proc/<pid>/exe is the resolved path
		if err != nil {
			t.Fatal(err)
		}
		pids, err := installedProcesses(context.Background(), binary, os.Getuid())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(pids, ours.Process.Pid) || slices.Contains(pids, foreign.Process.Pid) {
			t.Fatalf("scan %v: installed %d, foreign %d", pids, ours.Process.Pid, foreign.Process.Pid)
		}
	}
}

func plantHalfInstall(t *testing.T, h unixHost) {
	t.Helper()
	if err := os.WriteFile(h.binary, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{statedir.RootDir(), statedir.ConfigDir(), filepath.Dir(statedir.WorkSocket())} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	record, err := json.Marshal(statedir.Install{LoginUser: loginAccount.Name, UID: loginAccount.UID, GID: loginAccount.GID, Home: loginAccount.Home})
	if err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string][]byte{statedir.InstallFile(): record, filepath.Join(statedir.ConfigDir(), "identity.json"): []byte("{}"), statedir.WorkSocket(): nil} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// startSleeper runs a process for the test's lifetime from a copy of this test binary at copyTo, or from the test
// binary itself when copyTo is empty (a different executable path). It is not the system sleep: uutils coreutils
// (Ubuntu 26.04) picks the applet from the file's own name, so a copy named pb exits at once ("unknown program
// 'pb'") and the scan finds nothing to stop.
func startSleeper(t *testing.T, copyTo string) *exec.Cmd {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if copyTo != "" {
		data, err := os.ReadFile(self)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(copyTo, data, 0o755); err != nil {
			t.Fatal(err)
		}
		self = copyTo
	}
	command := exec.Command(self, "-test.run=^TestSleeperHelper$")
	command.Env = append(os.Environ(), "PB_TEST_SLEEPER=1")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
	return command
}

// TestSleeperHelper is the process startSleeper runs: it sleeps until the test kills it, and does nothing otherwise.
func TestSleeperHelper(t *testing.T) {
	if os.Getenv("PB_TEST_SLEEPER") == "1" {
		time.Sleep(time.Minute)
	}
}
