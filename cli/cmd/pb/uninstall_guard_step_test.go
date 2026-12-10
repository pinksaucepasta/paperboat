package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

type guardStepFixture struct{ step string }

func (e guardStepFixture) Error() string     { return "PRIVATE " + e.step }
func (e guardStepFixture) PurgeStep() string { return e.step }

// A failed machine guard purge was reported only as "machine_guard": the report names the guard's failing step and
// carries none of its text, which stays with the user.
func TestPurgeResultNamesTheFailingMachineGuardStep(t *testing.T) {
	uninstall := func(context.Context) error { t.Fatal("uninstall ran after a failed guard purge"); return nil }
	for _, step := range []string{"stop", "files", "addresses", "proxy", "trust", "firewall", "account", ""} {
		failing := func(context.Context) error { return errors.Join(guardStepFixture{step}) }
		err := uninstallGuardFirst(t.Context(), failing, uninstall)
		stage := "machine_guard"
		if step != "" {
			stage += "_" + step
		}
		projected := errorreport.ProjectFault(t.Context(), "paperboat-cli", "uninstall", "command", "command_failed", err)
		if projected.Stage != stage || projected.Code != "purge_"+stage+"_failed" {
			t.Fatalf("%q: projected=%+v", step, projected)
		}
		if !strings.Contains(err.Error(), "PRIVATE "+step) {
			t.Fatalf("%q: the user lost the cause: %v", step, err)
		}
		for _, text := range []string{projected.Stage, projected.Code, projected.Cause, projected.ErrorType} {
			if strings.Contains(text, "PRIVATE") {
				t.Fatalf("%q: private text in the report: %+v", step, projected)
			}
		}
	}
}
