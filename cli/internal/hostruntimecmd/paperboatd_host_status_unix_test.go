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

// The host child's own exit status is what paperboatd logs and acts on, not a flat 1.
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
