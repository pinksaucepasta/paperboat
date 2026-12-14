package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// A rolled-back update names the failed candidate's last output line (G-25: nothing said why it died).
func TestDoctorRolledBackNamesCandidateOutput(t *testing.T) {
	failed := failedUpdate{Version: "2026.12.01.1", Step: "activation", RolledBackAt: time.Now(), Output: "starting\nfatal: listener handover refused\n"}
	check := doctorUpdateRolledBack("candidate_failed", failed)
	if !strings.HasSuffix(check.Summary, "Its last output: fatal: listener handover refused") {
		t.Fatalf("summary = %q", check.Summary)
	}
	failed.Output = ""
	if plain := doctorUpdateRolledBack("candidate_failed", failed); strings.Contains(plain.Summary, "last output") {
		t.Fatalf("summary without output = %q", plain.Summary)
	}
}

// pb doctor reads paperboatd's update state: an update being confirmed is pending, a rolled-back one names its version
// and reason, and a service that does not answer is unavailable (not "no update").
func TestDoctorUpdateActivationReadsTheServiceUpdateState(t *testing.T) {
	original := adminDo
	t.Cleanup(func() { adminDo = original })
	answer, answerErr := `{}`, error(nil)
	adminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		if request.Op != adminapi.OpUpdateState {
			t.Fatalf("op = %s", request.Op)
		}
		return adminapi.Response{Result: json.RawMessage(answer)}, answerErr
	}
	if check := doctorUpdateActivationCheck(t.Context()); check.Status != doctorpkg.StatusPass {
		t.Fatalf("no update: %+v", check)
	}
	answer = `{"pending":{"from":"2026.12.9.1","to":"2026.12.10.1"}}`
	if check := doctorUpdateActivationCheck(t.Context()); check.Status != doctorpkg.StatusPending || !strings.Contains(check.Summary, "2026.12.10.1") {
		t.Fatalf("pending: %+v", check)
	}
	// win-diff-3 F4: the recorded deadline, and the rolled-back candidate's last output line, reach doctor.
	deadline := time.Now().Add(2 * time.Minute)
	answer = `{"pending":{"from":"2026.12.9.1","to":"2026.12.10.1","deadline":"` + deadline.UTC().Format(time.RFC3339) + `"}}`
	if check := doctorUpdateActivationCheck(t.Context()); !strings.Contains(check.Summary, "until "+deadline.Local().Format("15:04")) {
		t.Fatalf("pending with a deadline: %+v", check)
	}
	answer = `{"last":{"result":"rolled_back","to":"2026.12.10.1","at":"2026-12-10T04:00:00Z","error":"the host child stopped within the stability window","output":"starting\nfatal: listener refused\n"}}`
	if check := doctorUpdateActivationCheck(t.Context()); check.Status != doctorpkg.StatusWarning || !strings.Contains(check.Summary, "2026.12.10.1") ||
		!strings.Contains(check.Summary, "stability window") || !strings.HasSuffix(check.Summary, "Its last output: fatal: listener refused") {
		t.Fatalf("rolled back: %+v", check)
	}
	answerErr = errors.New("no service")
	if check := doctorUpdateActivationCheck(t.Context()); check.Status != doctorpkg.StatusUnavailable {
		t.Fatalf("no service: %+v", check)
	}
}
