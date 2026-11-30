package main

import (
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workerupdate"
)

// A rolled-back update names the failed candidate's last output line (G-25: nothing said why it died).
func TestDoctorRolledBackNamesCandidateOutput(t *testing.T) {
	state := workerupdate.TransactionState{FailedVersion: "2026.12.01.1", FailedStep: "activation", UpdatedAt: time.Now()}
	check := doctorUpdateRolledBack("candidate_failed", state, "starting\nfatal: listener handover refused\n")
	if !strings.HasSuffix(check.Summary, "Its last output: fatal: listener handover refused") {
		t.Fatalf("summary = %q", check.Summary)
	}
	if plain := doctorUpdateRolledBack("candidate_failed", state, ""); strings.Contains(plain.Summary, "last output") {
		t.Fatalf("summary without output = %q", plain.Summary)
	}
}
