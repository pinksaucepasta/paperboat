//go:build darwin || linux || windows

package main

import (
	"context"
	"os"
	"runtime"
	"strings"
	"time"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
)

// probeDoctorGuardVersion reports whether the machine guard answers and whether browser HTTPS trust is pending. The
// guard runs inside the Paperboat service (machineguard.RunInProcess), so it always has the service's version.
func probeDoctorGuardVersion(ctx context.Context) doctorpkg.Check {
	check := doctorpkg.Check{Category: "local", Code: "machine_guard_version", Status: doctorpkg.StatusPass, Summary: "The machine guard in the Paperboat service answers."}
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
	if status.Protection != "" {
		// Another program removed the guard's firewall rules and the guard could not put them back: machine names do
		// not answer, and the fail-closed blocks are gone.
		check.Status = doctorpkg.StatusFail
		check.Summary = "The machine guard's firewall rules are missing (" + status.Protection + ")."
		if len(check.Summary) > 512 || strings.ContainsAny(check.Summary, "\r\n\x00") {
			check.Summary = "The machine guard's firewall rules are missing, and restoring them failed."
		}
		check.Recovery, check.Fix = "Run `pb service restart`; if another firewall or VPN app keeps removing the rules, check its settings.", "pb service restart"
		return check
	}
	if status.Ready && status.DefaultBrowserDomain != "" && !status.TrustReady {
		check.Status = doctorpkg.StatusWarning
		check.Summary = browserTrustPendingMessage(runtime.GOOS, status.DefaultBrowserDomain, trustNotTrusted)
		check.Recovery, check.Fix = "Run `pb trust` and approve the certificate prompt (on a Mac, at its screen).", "pb trust"
	}
	return check
}
