//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

// On macOS launchd keeps running the plist it bootstrapped: a unit file recovery puts back must be booted out and
// bootstrapped again to run now, not at the next boot. paperboatd's own job cannot do that (the bootout ends it),
// so recovery starts the detached reload step. systemd reads the restored unit after daemon-reload instead.
func TestRecoveredLaunchdUnitIsReloadedNow(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			h, _ := testHost(t, platform)
			reloads := 0
			h.startReload = func() error { reloads++; return nil }
			useHost(t, h)
			if err := h.install(context.Background(), ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}, loginAccount, nil); err != nil {
				t.Fatal(err)
			}
			simulateKilledInstall(t, h, []byte("#!/bin/sh\necho candidate\n"), "2")
			markPending(t)
			if restored, err := RecoverInterrupted(context.Background()); err != nil || !restored {
				t.Fatalf("recovery: restored %v, %v", restored, err)
			}
			if want := map[string]int{"darwin": 1, "linux": 0}[platform]; reloads != want {
				t.Fatalf("reloads = %d, want %d", reloads, want)
			}
		})
	}
}

// The reload step boots the job out and waits until launchd has removed it before the bootstrap: a bootstrap while
// the old job is still there fails (exit status 5), the same wait the install's restart makes.
func TestReloadServiceBootstrapsOnlyAfterTheOldJobIsGone(t *testing.T) {
	h, commands := testHost(t, "darwin")
	h.launchdGoneWait = 5 * time.Second
	present := 2
	record := h.run
	h.run = func(ctx context.Context, name string, args ...string) error {
		err := record(ctx, name, args...)
		if args[0] == "print" {
			if present == 0 {
				return errors.New("Could not find service")
			}
			present--
		}
		return err
	}
	useHost(t, h)
	if err := os.WriteFile(h.unitPath, h.unitText(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ReloadService(context.Background()); err != nil {
		t.Fatal(err)
	}
	target := h.launchdTarget()
	want := []string{"/bin/launchctl bootout " + target, "/bin/launchctl print " + target, "/bin/launchctl print " + target, "/bin/launchctl print " + target, "/bin/launchctl enable " + target, "/bin/launchctl bootstrap system " + h.unitPath}
	if strings.Join(*commands, "\n") != strings.Join(want, "\n") {
		t.Fatalf("commands:\n%s\nwant:\n%s", strings.Join(*commands, "\n"), strings.Join(want, "\n"))
	}
}

// The reload step runs `pb __runtime-service reload` in its own session (the bootout of paperboatd's job does not
// end it) and is not waited for.
func TestDetachedReloadRunsInItsOwnSession(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	binary := filepath.Join(dir, "pb")
	script := "#!/bin/sh\necho \"$* $(ps -o pgid= -p $$ | tr -d ' ') $$\" > " + out + ".tmp && mv " + out + ".tmp " + out + "\n"
	if err := os.WriteFile(binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := startDetachedReload(binary)(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		body, err := os.ReadFile(out)
		if err == nil {
			fields := strings.Fields(string(body))
			if len(fields) != 4 || fields[0] != "__runtime-service" || fields[1] != "reload" || fields[2] != fields[3] {
				t.Fatalf("the step ran as %q (want __runtime-service reload, leading its own process group)", body)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the detached reload step did not run")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
