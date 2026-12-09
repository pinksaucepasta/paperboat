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
