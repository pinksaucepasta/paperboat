//go:build !windows

package service

import (
	"context"
	"errors"
	"testing"
)

// S10 (update matrix 12-05): a daemon the owner disabled is not started by an upgrade; Apply writes nothing to
// launchd after the bootout and says it stays disabled, instead of kickstarting until the 90 s bound.
func TestApplyLeavesADisabledDaemonDisabled(t *testing.T) {
	absent := errors.New("launchctl bootout: Could not find service in domain: No such process")
	for _, value := range []string{"disabled", "true"} {
		listing := "disabled services = {\n\t\"other\" => disabled\n\t\"" + DaemonLabel + "\" => " + value + "\n}\n"
		runner := &outputCommandRunner{outputs: []string{"", listing}, errors: []error{absent}}
		controller := LaunchdController{Runner: runner, UID: 502, Label: DaemonLabel}
		if err := controller.Apply(context.Background(), "/x/daemon.plist", true); !errors.Is(err, ErrServiceDisabled) {
			t.Fatalf("%s: err=%v calls=%v", value, err, runner.calls)
		}
		for _, call := range runner.calls {
			if call[1] == "bootstrap" || call[1] == "kickstart" {
				t.Fatalf("%s: disabled daemon was started: %v", value, runner.calls)
			}
		}
	}
	listing := "\"" + DaemonLabel + "\" => enabled\n\t\"other\" => disabled\n"
	runner := &outputCommandRunner{outputs: []string{"", listing}, errors: []error{absent}}
	controller := LaunchdController{Runner: runner, UID: 502, Label: DaemonLabel}
	if err := controller.Apply(context.Background(), "/x/daemon.plist", true); err != nil {
		t.Fatalf("enabled daemon: %v calls=%v", err, runner.calls)
	}
}
