//go:build darwin || linux || windows

package main

import (
	"context"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// lowPortsRefused reports whether this container's kernel keeps the https port from users other than root; tests replace it.
var lowPortsRefused = func() bool {
	data, err := os.ReadFile("/proc/sys/net/ipv4/ip_unprivileged_port_start")
	start, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
	return err == nil && parseErr == nil && start > 443
}

// probeDoctorGuardVersion reports whether the machine guard answers and whether browser HTTPS trust is pending. The
// guard runs inside the Paperboat service (machineguard.RunInProcess), so it always has the service's version.
func probeDoctorGuardVersion(ctx context.Context) doctorpkg.Check {
	check := doctorpkg.Check{Category: "local", Code: "machine_guard_version", Status: doctorpkg.StatusPass, Summary: "The machine guard in the Paperboat service answers."}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	status, err := doctorDependenciesOf(ctx).guardStatus(ctx)
	if err != nil && doctorDependenciesOf(ctx).guardNotExpected() {
		check.Summary = "This computer runs no machine guard: Paperboat's service is not installed here."
		return check
	}
	if err != nil {
		check.Status, check.Summary = doctorpkg.StatusWarning, "The machine guard could not be asked for its version."
		if reason := doctorDependenciesOf(ctx).guardStartFailure(); reason != "" {
			check.Summary = "The machine guard did not start: " + reason
		}
		check.Recovery, check.Fix = "Run `pb daemon restart`; the machine guard runs inside the Paperboat service.", "pb daemon restart"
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
		check.Recovery, check.Fix = "Run `pb daemon restart`; if another firewall or VPN app keeps removing the rules, check its settings.", "pb daemon restart"
		return check
	}
	if status.Refused != "" {
		check.Status, check.Summary = doctorpkg.StatusWarning, "Local access: "+status.Refused+"."
		check.Recovery = "Run that program as the user Paperboat runs as, in this container; or nothing, if it has no business there."
		return check
	}
	if status.CABundle != "" && lowPortsRefused() {
		check.Status, check.Summary = doctorpkg.StatusWarning, "Local access: "+machineguard.LowPortsRefused+"."
		check.Recovery = "Until then use the 127.100 address `pb resolve <machine>` prints, or `pb access`."
		return check
	}
	if status.CABundle != "" && !status.TrustReady {
		check.Summary = trustPendingMessage(status, "")
		return check
	}
	if status.Ready && status.DefaultBrowserDomain != "" && !status.TrustReady {
		check.Status = doctorpkg.StatusWarning
		check.Summary = browserTrustPendingMessage(runtime.GOOS, status.DefaultBrowserDomain, trustNotTrusted)
		check.Recovery, check.Fix = "Run `pb trust` and approve the certificate prompt (on a Mac, at its screen).", "pb trust"
	}
	return check
}
