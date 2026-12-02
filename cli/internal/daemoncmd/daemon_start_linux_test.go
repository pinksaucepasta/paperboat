//go:build linux

package daemoncmd

import "testing"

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
