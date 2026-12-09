package main

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
)

// With both services down there is one command to run: pb service start asks the host service first, so it cannot
// work while that one is dead.
func TestDoctorNamesTheRepairWhenBothServicesAreDown(t *testing.T) {
	checks := []doctorpkg.Check{
		{Category: "local", Code: "daemon", Status: doctorpkg.StatusFail, Summary: doctorNotRunningSummary, Recovery: "Run `pb service start`.", Fix: "pb service start"},
		{Category: "local", Code: "hostd", Status: doctorpkg.StatusFail, Summary: "The Paperboat host service is not running, so this computer is offline for exec, files and terminals.", Recovery: "Run `pb doctor --repair`.", Fix: "pb doctor --repair"},
	}
	doctorOneCauseEach(checks)
	for _, check := range checks {
		if check.Status != doctorpkg.StatusFail || check.Fix != "pb doctor --repair" || check.Recovery != "Run `pb doctor --repair`." {
			t.Fatalf("%+v", check)
		}
	}
}
