package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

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
	writeLastSetupFailure(&out, dir)
	got := out.String()
	if !strings.HasPrefix(got, "Last setup failure: pb login at ") || !strings.Contains(got, "readiness probe system service scope never came up") || !strings.HasSuffix(got, "Support reference: "+reference+".\n") {
		t.Fatalf("doctor line = %q", got)
	}
	clearSetupFailure(dir)
	out.Reset()
	writeLastSetupFailure(&out, dir)
	if out.Len() != 0 {
		t.Fatalf("cleared record still shown: %q", out.String())
	}
}
