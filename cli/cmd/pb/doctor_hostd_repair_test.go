package main

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
)

// G-25: --repair left a dead hostd dead on Linux and macOS. It repairs one that does not serve, and asks nobody
// for administrator approval otherwise.
func TestDoctorRepairRepairsOnlyADeadHostService(t *testing.T) {
	for _, test := range []struct {
		health daemoncmd.HostdHealth
		err    error
		want   int
	}{
		{health: daemoncmd.HostdHealth{Installed: true}, want: 1},
		{health: daemoncmd.HostdHealth{Installed: true, Running: true}, want: 1},
		{health: daemoncmd.HostdHealth{Installed: true, Running: true, Answering: true}},
		{health: daemoncmd.HostdHealth{}},
		{err: errors.New("could not be checked")},
	} {
		repairs := 0
		err := repairDownHostd(t.Context(), func(context.Context) (daemoncmd.HostdHealth, error) { return test.health, test.err },
			func(context.Context) error { repairs++; return nil })
		if err != nil || repairs != test.want {
			t.Fatalf("%+v %v: repairs=%d err=%v", test.health, test.err, repairs, err)
		}
	}
}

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
