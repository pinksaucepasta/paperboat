//go:build darwin || linux || windows

package main

import (
	"context"
	"os"
	"runtime"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// probeDoctorGuardVersion reports a machine guard older than pb: the guard ships with pb and every installation,
// update and rollback brings it along. It judges by the installer's own rule (development builds of the same guard
// revision keep their guard), so a dev update that rightly kept the guard is not reported degraded.
func probeDoctorGuardVersion(ctx context.Context) doctorpkg.Check {
	check := doctorpkg.Check{Category: "local", Code: "machine_guard_version", Status: doctorpkg.StatusPass, Summary: "The machine guard runs this pb's version."}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	status, err := doctorDependenciesOf(ctx).guardStatus(ctx)
	if err != nil && doctorDependenciesOf(ctx).guardNotExpected() {
		check.Summary = "This computer runs no machine guard: pb runs in the foreground (container) mode."
		if os.Geteuid() > 0 {
			check.Summary = "This computer runs no machine guard: pb runs in the foreground (container) mode as a non-root user, so local access is unavailable (pb runs as root)."
		}
		return check
	}
	if err != nil {
		check.Status, check.Summary = doctorpkg.StatusWarning, "The machine guard could not be asked for its version."
		if reason := doctorDependenciesOf(ctx).guardStartFailure(); reason != "" {
			check.Summary = "The machine guard did not start: " + reason
		}
		check.Recovery, check.Fix = "Run `pb service restart`; the machine guard runs inside the Paperboat service.", "pb service restart"
		return check
	}
	if !hostinstall.MachineGuardNotOlder(status, buildinfo.Version, machineguard.Revision) {
		check.Status = doctorpkg.StatusWarning
		check.Summary = "The machine guard runs " + status.Version + ", pb is " + buildinfo.Version + "."
		check.Recovery, check.Fix = "Run `pb service restart` to run the matching machine guard.", "pb service restart"
	} else if status.Ready && status.DefaultBrowserDomain != "" && !status.TrustReady {
		check.Status = doctorpkg.StatusWarning
		check.Summary = browserTrustPendingMessage(runtime.GOOS, status.DefaultBrowserDomain)
		check.Recovery, check.Fix = "Run `pb trust` and approve the certificate prompt (on a Mac, at its screen).", "pb trust"
	}
	return check
}
