package machineguard

import (
	"strings"
	"testing"
)

// launchd restarts the guard no sooner than every 10 s (its default; 2 s let a failing guard spin).
func TestGuardPlistThrottlesRestarts(t *testing.T) {
	plist, err := darwinGuardLaunchPlist("com.paperboat.test", []string{"/usr/local/bin/pb"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plist, "<key>ThrottleInterval</key><integer>10</integer>") {
		t.Fatalf("plist does not throttle restarts:\n%s", plist)
	}
}
