//go:build darwin || linux

package main

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
)

// doctorHostdProbes checks that the native host supervisor answers, with the probe pb service status uses.
func doctorHostdProbes() []doctorpkg.Probe {
	return []doctorpkg.Probe{{Code: "hostd", Run: func(ctx context.Context) doctorpkg.Check {
		return doctorHostdCheck(daemoncmd.ProbeHostd(ctx))
	}}}
}

// doctorHostdCheck: a computer without the native installation has no host service to check. The local daemon
// reports itself ready without hostd (a test VM F14-03: a failed update's rollback left no hostd, the machine was
// offline, and doctor said healthy).
func doctorHostdCheck(health daemoncmd.HostdHealth, err error) doctorpkg.Check {
	check := doctorpkg.Check{Category: "local", Code: "hostd"}
	switch {
	case err != nil:
		check.Status, check.Summary = doctorpkg.StatusUnavailable, "Whether the host service answers could not be checked."
	case !health.Installed:
		check.Status, check.Summary = doctorpkg.StatusPass, "This computer runs no Paperboat host service."
	case health.Answering:
		check.Status, check.Summary = doctorpkg.StatusPass, hostdAnswersSummary
	default:
		failure := "is not running"
		if health.Running {
			failure = "does not answer"
		}
		check.Status, check.Summary = doctorpkg.StatusFail, "The Paperboat host service "+failure+", so this computer is offline for exec, files and terminals."
		check.Recovery, check.Fix = "Run `pb doctor --repair`.", "pb doctor --repair"
	}
	return check
}
