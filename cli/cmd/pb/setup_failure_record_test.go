package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// pb doctor names the last failed pairing (probe + support reference) from local state.
func TestDoctorShowsTheLastSetupFailure(t *testing.T) {
	dir := t.TempDir()
	reference := "support_66b79296-81e3-482b-a2ac-a3d82a10b8c9"
	if err := recordSetupFailure(dir, errorreport.Fault{Operation: "login", ReadinessProbe: "system_service_scope", SupportReference: reference, Cause: "internal"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	writeLastSetupFailure(&out, readSetupFailure(dir))
	got := out.String()
	if !strings.HasPrefix(got, "Last setup failure: pb login at ") || !strings.Contains(got, "readiness probe system service scope never came up") || !strings.HasSuffix(got, "Support reference: "+reference+".\n") {
		t.Fatalf("doctor line = %q", got)
	}
	clearSetupFailure(dir)
	out.Reset()
	writeLastSetupFailure(&out, readSetupFailure(dir))
	if out.Len() != 0 {
		t.Fatalf("cleared record still shown: %q", out.String())
	}
}

// pb doctor --json carries the same record (probe, support reference, time) and still validates.
func TestDoctorJSONCarriesTheLastSetupFailure(t *testing.T) {
	dir := t.TempDir()
	reference := "support_66b79296-81e3-482b-a2ac-a3d82a10b8c9"
	if err := recordSetupFailure(dir, errorreport.Fault{Operation: "login", Stage: "command", ReadinessProbe: "updater_socket", SupportReference: reference}, time.Now()); err != nil {
		t.Fatal(err)
	}
	report := doctorpkg.Report{Schema: doctorpkg.SchemaV1, CorrelationID: "doctor_1", CheckedAt: time.Now(), Checks: []doctorpkg.Check{{Category: "service", Code: "daemon", Status: doctorpkg.StatusPass, Summary: "ok"}}}
	report.Finish()
	report.LastSetupFailure = readSetupFailure(dir)
	if err := report.Validate(); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"last_setup_failure":{"at":"`, `"operation":"login"`, `"readiness_probe":"updater_socket"`, `"support_reference":"` + reference + `"`} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("JSON %s lacks %s", body, want)
		}
	}
	if strings.Contains(string(body), `"stage"`) {
		t.Fatalf("placeholder stage leaked: %s", body)
	}
}

// e2e S5 doctor: a failed pb update recorded {update connection_refused} and later successful updates never cleared
// it, so pb doctor kept reporting it. Every operation whose failure is recorded clears the record when it succeeds.
func TestEveryRecordedOperationClearsItsFailureOnSuccess(t *testing.T) {
	for _, operation := range []string{"login", "pair", "setup", "install", "update"} {
		if !capturesSetupFailure(commandOperational, operation, nil) || !setupOperation(operation) {
			t.Fatalf("pb %s: recorded %v, cleared on success %v", operation, capturesSetupFailure(commandOperational, operation, nil), setupOperation(operation))
		}
	}
	if setupOperation("status") || setupOperation("command") {
		t.Fatal("a command that records no failure must not clear another command's record")
	}
}
