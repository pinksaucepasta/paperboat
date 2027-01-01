//go:build windows

package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

func TestNewServiceLogIsProtected(t *testing.T) {
	log := filepath.Join(t.TempDir(), "owner.log")
	handle, err := openServiceLog(log)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)
	if !windowssecurity.ProtectedDACLMatches(log, serviceLogSecurity) {
		t.Fatal("a new service log must be readable by SYSTEM and Administrators only")
	}
}

// A workload's log that grew past serviceLogLimit starts over, and both output streams of the child go to it.
func TestEnrolledProcessOutputGoesToItsServiceLog(t *testing.T) {
	log := filepath.Join(t.TempDir(), "owner.log")
	if err := os.WriteFile(log, []byte(strings.Repeat("x", serviceLogLimit+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	cio, err := prepareChildIO(UserChildSpec{LogPath: log}, supervisorPipeSDDL)
	if err != nil {
		t.Fatal(err)
	}
	for handle, line := range map[windows.Handle]string{cio.stdout: "stdout-line\n", cio.stderr: "stderr-line\n"} {
		var written uint32
		if err := windows.WriteFile(handle, []byte(line), &written, nil); err != nil {
			t.Fatal(err)
		}
	}
	cio.closeAll()
	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if text := string(got); len(text) != len("stdout-line\nstderr-line\n") || !strings.Contains(text, "stdout-line\n") || !strings.Contains(text, "stderr-line\n") {
		t.Fatalf("service log is %d bytes, ends %q; want exactly both streams, the oversized log started over", len(text), text[max(0, len(text)-40):])
	}
}
