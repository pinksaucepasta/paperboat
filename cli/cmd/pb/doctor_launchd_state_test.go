package main

import "testing"

// pb doctor on macOS: a loaded job is active only while it runs and is not disabled.
func TestLaunchdConfigStateNeedsARunningEnabledJob(t *testing.T) {
	running := "system/com.example = {\n\tstate = running\n\tpid = 412\n}\n"
	exited := "system/com.example = {\n\tstate = not running\n}\n"
	for _, test := range []struct {
		printed  string
		disabled bool
		want     string
	}{
		{running, false, "active"},
		{running, true, "installed_inactive"},
		{exited, false, "installed_inactive"},
	} {
		if got := launchdConfigState(test.printed, test.disabled); got != test.want {
			t.Fatalf("launchdConfigState(%q, %v) = %q, want %q", test.printed, test.disabled, got, test.want)
		}
	}
}
