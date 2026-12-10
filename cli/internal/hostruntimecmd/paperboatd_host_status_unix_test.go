//go:build darwin || linux

package hostruntimecmd

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Main 15fc66e584 TestSuperviseHostdExitsWithHostdsOwnStatus (foreground_linux_test.go:109). superviseHostd is gone:
// paperboatd is the one supervisor, and it starts the host child through unixPlatform.StartHost. What the test
// guarded survives there: the host child's own exit status is the status paperboatd logs and acts on, not a flat 1.
// Adapted: a fake `pb daemon __host` that exits 7, run through StartHost; the child's status reaches HostChild.ExitCode
// (paperboatd_unix.go:354, host.exitCode = exitStatus(err)).
func TestStartHostReportsTheHostChildsOwnExitStatus(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "pb")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	platform := &unixPlatform{executable: script, stdout: io.Discard, stderr: io.Discard,
		account: func(statedir.Install) (childAccount, error) {
			return childAccount{Name: "self", UID: uint32(os.Geteuid()), GID: uint32(os.Getegid()), Home: dir}, nil
		}}
	host, err := platform.StartHost(t.Context(), statedir.Install{LoginUser: "self", Home: dir}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if code := host.ExitCode(); code != -1 && code != 7 {
		t.Fatalf("a host child that has not been waited for yet reported %d", code)
	}
	select {
	case <-host.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the host child's end was not reported")
	}
	if code := host.ExitCode(); code != 7 {
		t.Fatalf("host child exit status = %d, want its own status 7", code)
	}
}
