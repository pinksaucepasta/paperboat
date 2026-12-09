package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
)

// withDoctorRepair replaces paperboatd's repair (OpRepair + OpOnline) with repair.
func withDoctorRepair(ctx context.Context, _ bool, repair func(context.Context) error) context.Context {
	return withDoctorDependencies(ctx, func(d *doctorDependencies) { d.privilegedRepair = repair })
}

// Paired: the repair printed only the Windows dependency table and never ran the checks its help promises
// ("... then check"). It repairs once, then prints the same report as plain doctor with its exit code.
func TestDoctorRepairOnAPairedComputerRepairsOnceThenPrintsTheReport(t *testing.T) {
	repairs := 0
	ctx := withDoctorRepair(t.Context(), true, func(context.Context) error { repairs++; return nil })
	checkDoctorOwnerSocketJSON(t, ctx, "doctor", "--repair", "--json")
	if repairs != 1 {
		t.Fatalf("repairs = %d, want 1", repairs)
	}
}

// A repair that did not finish is the command's failure, as a failed daemon restart is on Linux: no report is
// printed over an installation the repair may have left half restored. The message names which step failed (the
// administrator prompt or the repair itself) and never the private cause.
func TestDoctorRepairFailureNamesTheStepAndNoReportFollows(t *testing.T) {
	for step, cause := range map[string]error{
		"administrator approval was not given":       fmt.Errorf("%w: private detail", elevation.ErrElevationDenied),
		"the repair did not finish":                  errors.New("private detail"),
		"this terminal runs inside a restricted job": fmt.Errorf("%w: private detail", elevation.ErrElevationRestrictedJob),
	} {
		ctx := withDoctorRepair(t.Context(), true, func(context.Context) error { return cause })
		code, stdout, stderr := doctorWithoutADaemon(t, ctx, "windows", "doctor", "--repair")
		if code == 0 || stdout != "" || !strings.Contains(stderr, "could not repair the installation: "+step) || !strings.Contains(stderr, "`pb doctor --repair`") ||
			strings.Contains(stderr, "could not finish the command") || strings.Contains(stderr, "private detail") {
			t.Fatalf("%s: code=%d stdout=%q stderr=%q", step, code, stdout, stderr)
		}
	}
}

// doctor --repair is two admin requests: repair, then online (which also undoes pb service stop).
func TestDoctorRepairAsksTheServiceToRepairThenGoOnline(t *testing.T) {
	original := adminDo
	t.Cleanup(func() { adminDo = original })
	var sent []adminapi.Op
	adminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		sent = append(sent, request.Op)
		return adminapi.Response{OK: true}, nil
	}
	if err := platformDoctorRepair(t.Context()); err != nil || len(sent) != 2 || sent[0] != adminapi.OpRepair || sent[1] != adminapi.OpOnline {
		t.Fatalf("err %v sent %v", err, sent)
	}
}

// P-14 (from L6): an administrator stopped the unit itself, so repair cannot start it as the login user; the answer
// names the exact command instead of timing out.
func TestDoctorRepairWithTheServiceStoppedNamesTheStartCommand(t *testing.T) {
	original := adminDo
	t.Cleanup(func() { adminDo = original })
	adminDo = adminclient.Escalator{Call: func(context.Context, adminapi.Request) (adminapi.Response, error) {
		return adminapi.Response{}, adminapi.ErrUnavailable
	}}.Do
	err := platformDoctorRepair(t.Context())
	var refusal *adminclient.Refusal
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "not running") || !strings.Contains(refusal.Message, "start") {
		t.Fatalf("got %v", err)
	}
}
