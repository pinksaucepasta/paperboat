//go:build darwin || linux || windows

package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

func withGuardStatus(status machineguard.RuntimeStatus, err error) context.Context {
	return withDoctorDependencies(context.Background(), func(d *doctorDependencies) {
		d.guardStatus = func(context.Context) (machineguard.RuntimeStatus, error) { return status, err }
	})
}

// A guard that never started says why in pb doctor instead of only "could not be asked".
func TestDoctorNamesWhyTheMachineGuardDidNotStart(t *testing.T) {
	ctx := withDoctorDependencies(t.Context(), func(d *doctorDependencies) {
		d.guardStatus = func(context.Context) (machineguard.RuntimeStatus, error) {
			return machineguard.RuntimeStatus{}, errors.New("connect: no such file")
		}
		d.guardStartFailure = func() string { return "machine guard could not enable PF: pfctl failed: Operation not permitted" }
	})
	check := probeDoctorGuardVersion(ctx)
	if check.Status != doctorpkg.StatusWarning || !strings.Contains(check.Summary, "could not enable PF: pfctl failed: Operation not permitted") {
		t.Fatalf("start failure not named: %+v", check)
	}
}

// A headless Mac's unanswered keychain prompt leaves trust pending; pb doctor says so and names the retry.
func TestDoctorReportsPendingBrowserTrust(t *testing.T) {
	pending := withGuardStatus(machineguard.RuntimeStatus{Version: buildinfo.Version, Ready: true, DefaultBrowserDomain: "example.test"}, nil)
	check := probeDoctorGuardVersion(pending)
	if check.Status != doctorpkg.StatusWarning || !strings.Contains(check.Recovery, "pb trust") || check.Fix != "pb trust" {
		t.Fatalf("pending trust: %+v", check)
	}
	trusted := withGuardStatus(machineguard.RuntimeStatus{Version: buildinfo.Version, Ready: true, DefaultBrowserDomain: "example.test", TrustReady: true}, nil)
	if check := probeDoctorGuardVersion(trusted); check.Status != doctorpkg.StatusPass {
		t.Fatalf("trusted: %+v", check)
	}
}

// A container running pb daemon --foreground has no machine guard by design: pb doctor passes the check instead of
// telling the owner to run pb install (G-12 Linux containers, build 68e3551afe).
func TestDoctorPassesTheGuardCheckInContainerMode(t *testing.T) {
	ctx := withDoctorDependencies(t.Context(), func(d *doctorDependencies) {
		d.guardStatus = func(context.Context) (machineguard.RuntimeStatus, error) {
			return machineguard.RuntimeStatus{}, errors.New("connect: no such file")
		}
		d.guardNotExpected = func() bool { return true }
	})
	check := probeDoctorGuardVersion(ctx)
	if check.Status != doctorpkg.StatusPass || check.Fix != "" || !strings.Contains(check.Summary, "container") {
		t.Fatalf("container mode check: %+v", check)
	}
}

// Another program removed the guard's firewall rules and the guard could not put them back: pb doctor fails the check
// with the guard's reason, and a reason that cannot be shown on one line still fails it.
func TestDoctorFailsWhileGuardProtectionIsMissing(t *testing.T) {
	for _, reason := range []string{"protection rules missing, restore failed: pfctl failed", "restore failed:\npfctl output"} {
		status := machineguard.RuntimeStatus{Version: buildinfo.Version, Ready: true, TrustReady: true, DefaultBrowserDomain: "example.test", Protection: reason}
		check := probeDoctorGuardVersion(withGuardStatus(status, nil))
		if check.Status != doctorpkg.StatusFail || !strings.Contains(check.Summary, "firewall rules are missing") || check.Fix != "pb daemon restart" || strings.Contains(check.Summary, "\n") {
			t.Fatalf("missing protection %q: %+v", reason, check)
		}
		if !strings.Contains(reason, "\n") && !strings.Contains(check.Summary, reason) {
			t.Fatalf("summary %q does not name %q", check.Summary, reason)
		}
	}
}

// A container without root: pb doctor names a caller the guard refused, a kernel that keeps the https port from it, and
// how other programs trust the certificate, instead of advising a retry that cannot work.
func TestDoctorExplainsAGuardWithoutRoot(t *testing.T) {
	previous := lowPortsRefused
	t.Cleanup(func() { lowPortsRefused = previous })
	lowPortsRefused = func() bool { return false }
	status := machineguard.RuntimeStatus{Version: buildinfo.Version, Ready: true, DefaultBrowserDomain: "example.test", CABundle: "/state/ca-certificates.crt"}
	check := probeDoctorGuardVersion(withGuardStatus(status, nil))
	if check.Status != doctorpkg.StatusPass || !strings.Contains(check.Summary, "SSL_CERT_FILE=/state/ca-certificates.crt") {
		t.Fatalf("trust: %+v", check)
	}
	lowPortsRefused = func() bool { return true }
	if check := probeDoctorGuardVersion(withGuardStatus(status, nil)); check.Status != doctorpkg.StatusWarning || !strings.Contains(check.Summary, "ip_unprivileged_port_start=0") {
		t.Fatalf("low ports: %+v", check)
	}
	status.Refused = "a program of user id 33 was kept from 127.100.1.2:443: because"
	if check := probeDoctorGuardVersion(withGuardStatus(status, nil)); check.Status != doctorpkg.StatusWarning || !strings.Contains(check.Summary, "user id 33") {
		t.Fatalf("refused caller: %+v", check)
	}
}
