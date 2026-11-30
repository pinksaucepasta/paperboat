//go:build darwin || linux

package main

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
)

// a test VM F14-03: no hostd ran and the machine was offline, yet pb doctor reported healthy. G-25: its fix must be
// the command that brings hostd back.
func TestDoctorFailsWhenTheInstalledHostServiceDoesNotAnswer(t *testing.T) {
	for _, down := range []daemoncmd.HostdHealth{{Installed: true}, {Installed: true, Running: true}} {
		if got := doctorHostdCheck(down, nil); got.Status != doctorpkg.StatusFail || got.Fix != "pb doctor --repair" {
			t.Fatalf("%+v reported %+v", down, got)
		}
	}
	for _, fine := range []daemoncmd.HostdHealth{{}, {Installed: true, Running: true, Answering: true}} {
		if got := doctorHostdCheck(fine, nil); got.Status != doctorpkg.StatusPass {
			t.Fatalf("%+v reported %+v", fine, got)
		}
	}
	if got := doctorHostdCheck(daemoncmd.HostdHealth{}, errors.New("no layout")); got.Status != doctorpkg.StatusUnavailable {
		t.Fatalf("an unchecked host service reported %+v", got)
	}
}
