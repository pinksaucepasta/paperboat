//go:build linux

package daemoncmd

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// G-35: with no enrolled machine and no token, pb daemon start reported success while the daemon could only exit.
func TestDaemonStartWithoutEnrollmentOrTokenFails(t *testing.T) {
	old := foregroundCannotEnroll
	foregroundCannotEnroll = func(func(string) string) bool { return true }
	t.Cleanup(func() { foregroundCannotEnroll = old })
	command := &cobra.Command{}
	command.Flags().String("config", "", "")
	err := runDetachedDaemonStart(command)
	if err == nil || !strings.Contains(err.Error(), "PAPERBOAT_ENROLLMENT_CREDENTIAL") {
		t.Fatalf("err = %v", err)
	}
}

func TestIsForegroundDaemonCmdline(t *testing.T) {
	for cmdline, want := range map[string]bool{
		"pb\x00daemon\x00--foreground\x00":                                  true,
		"/usr/local/bin/pb\x00--config\x00/c\x00daemon\x00--foreground\x00": true,
		"pb\x00daemon\x00start\x00":                                         false,
		"pb\x00env\x00run\x00--\x00daemon\x00--foreground\x00":              false,
		"node\x00daemon\x00--foreground\x00":                                false,
	} {
		if got := isForegroundDaemonCmdline([]byte(cmdline)); got != want {
			t.Fatalf("%q: %v", cmdline, got)
		}
	}
}
