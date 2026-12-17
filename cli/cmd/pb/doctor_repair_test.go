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
func withDoctorRepair(ctx context.Context, repair func(context.Context) error) context.Context {
	return withDoctorDependencies(ctx, func(d *doctorDependencies) { d.privilegedRepair = repair })
}

// The repair printed only the Windows dependency table and never ran the checks its help promises ("... then
// check"). It repairs once, then prints the same report as plain doctor with its exit code. The computer here has no
// enrollment (checkDoctorOwnerSocketJSON gives it an empty state root): paperboatd repairs a computer that awaits
// pairing too, so an unpaired computer is neither refused nor asked for approval (it was, as "Paperboat host
// runtime command failed", before repair went through the admin socket).
func TestDoctorRepairOnAPairedComputerRepairsOnceThenPrintsTheReport(t *testing.T) {
	repairs := 0
	ctx := withDoctorRepair(t.Context(), func(context.Context) error { repairs++; return nil })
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
		ctx := withDoctorRepair(t.Context(), func(context.Context) error { return cause })
		code, stdout, stderr := doctorWithoutADaemon(t, ctx, "windows", "doctor", "--repair")
		if code == 0 || stdout != "" || !strings.Contains(stderr, "could not repair the installation: "+step) || !strings.Contains(stderr, "`pb doctor --repair`") ||
			strings.Contains(stderr, "could not finish the command") || strings.Contains(stderr, "private detail") {
			t.Fatalf("%s: code=%d stdout=%q stderr=%q", step, code, stdout, stderr)
		}
	}
}

// paperboatd's own answer to the repair is named, not replaced: on a machine its owner stopped, going online again
// can fail on the login-user child paperboatd runs, and the user saw only "the repair did not finish" while the
// child's exit code was in hand. adminclient.Do hands that answer over as a Refusal wrapping *adminapi.Error.
// The repair itself (a running machine, not owner-stopped) failing on that child is worded the same: its Refusal was
// passed through raw ("pb: Pb daemon __userdir ensure exited with code 1 ... bugreport", golden G-09 2026-12-17).
func TestDoctorRepairFailureKeepsTheServiceAnswerAndExitCode(t *testing.T) {
	answer := &adminapi.Error{Code: adminapi.CodeFailed, Message: "pb daemon __userdir ensure exited with code 5"}
	refusal := func(context.Context) error {
		return &adminclient.Refusal{Message: "Pb daemon __userdir ensure exited with code 5.", Cause: answer}
	}
	for _, stopped := range []bool{true, false} {
		ctx := withDoctorDependencies(t.Context(), func(d *doctorDependencies) {
			d.ownerStopped = func(context.Context) bool { return stopped }
			d.undoOwnerStop = refusal
			d.privilegedRepair = refusal
			if stopped {
				d.privilegedRepair = func(context.Context) error { t.Fatal("repair ran after going online failed"); return nil }
			}
		})
		code, stdout, stderr := doctorWithoutADaemon(t, ctx, "windows", "doctor", "--repair")
		want := "Paperboat could not repair the installation: the Paperboat service answered: pb daemon __userdir ensure exited with code 5. Run `pb doctor`"
		if code == 0 || stdout != "" || !strings.Contains(stderr, want) || strings.Contains(stderr, "did not finish") {
			t.Fatalf("owner stopped %v: code=%d stdout=%q stderr=%q", stopped, code, stdout, stderr)
		}
	}
}

// doctor --repair is two admin requests: repair, then online (which also undoes pb service stop). Both go through
// the starting call, which starts a unit an administrator stopped (P-14; daemoncmd covers the start itself).
func TestDoctorRepairAsksTheServiceToRepairThenGoOnline(t *testing.T) {
	original := repairAdminDo
	t.Cleanup(func() { repairAdminDo = original })
	var sent []adminapi.Op
	repairAdminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		sent = append(sent, request.Op)
		return adminapi.Response{OK: true}, nil
	}
	installed := withDoctorDependencies(t.Context(), func(d *doctorDependencies) {
		d.serviceInstalled = func(context.Context) (bool, error) { return true, nil } // never the test host's own install
	})
	if err := platformDoctorRepair(installed); err != nil || len(sent) != 2 || sent[0] != adminapi.OpRepair || sent[1] != adminapi.OpOnline {
		t.Fatalf("err %v sent %v", err, sent)
	}
}

// win-diff-3 F3: on a computer without Paperboat installed (a fresh Windows Sandbox) `pb doctor --repair` printed only
// "Paperboat is not installed" and no report. Nothing is asked of paperboatd (nothing would start or elevate) and the
// normal report follows.
func TestDoctorRepairOnAnUninstalledComputerAsksNothingAndPrintsTheReport(t *testing.T) {
	original := repairAdminDo
	t.Cleanup(func() { repairAdminDo = original })
	calls := 0
	repairAdminDo = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		calls++
		return adminapi.Response{}, errors.New("Paperboat is not installed on this computer")
	}
	ctx := withDoctorDependencies(t.Context(), func(d *doctorDependencies) {
		d.serviceInstalled = func(context.Context) (bool, error) { return false, nil }
	})
	checkDoctorOwnerSocketJSON(t, ctx, "doctor", "--repair", "--json") // one JSON document: the normal report
	if calls != 0 {
		t.Fatalf("paperboatd was asked %d times on a computer without Paperboat", calls)
	}
}
