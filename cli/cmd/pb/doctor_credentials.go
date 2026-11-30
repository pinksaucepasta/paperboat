package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
)

// credentialRefusalWindow and credentialRefusalThreshold decide when refusals are a pattern, not one blip.
const (
	credentialRefusalWindow    = time.Hour
	credentialRefusalThreshold = 3
)

// probeDoctorCredentials reads this machine's recent diagnostics events: a steady stream of machine-control
// requests refused with 401 meant the server no longer accepted this machine's credentials, while doctor said
// healthy (test-r26b, ~28 an hour all day, 2026-10-25).
func probeDoctorCredentials(ctx context.Context) doctorpkg.Check {
	check := doctorpkg.Check{Category: "local", Code: "machine_credentials", Status: doctorpkg.StatusUnavailable, Summary: "There is no record of this machine's recent server requests to check."}
	if doctorDependenciesOf(ctx).renewalRefused() {
		check.Status = doctorpkg.StatusFail
		check.Summary = machineSignInSummary
		check.Recovery, check.Fix = machineSignInRecovery, "pb pair"
		return check
	}
	recorder := diagnostics.FromContext(ctx)
	if recorder == nil {
		return check
	}
	tail, err := recorder.ReadDiskTail(ctx, 1<<20)
	if err != nil {
		return check
	}
	check.Status, check.Summary = doctorpkg.StatusPass, "The server refused none of this machine's recent requests."
	refused := countCredentialRefusals(tail, time.Now().Add(-credentialRefusalWindow))
	if refused >= credentialRefusalThreshold {
		check.Status = doctorpkg.StatusWarning
		check.Summary = fmt.Sprintf("The Paperboat server refused this machine's credentials %d times in the last hour.", refused)
		check.Recovery, check.Fix = "Paperboat renews them on its own; if this continues, run `pb login --reauth`.", "pb login --reauth"
	}
	return check
}

// countCredentialRefusals counts machine-control requests refused with 401 since the given time.
func countCredentialRefusals(events []byte, since time.Time) int {
	count := 0
	scanner := bufio.NewScanner(bytes.NewReader(events))
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		var event diagnostics.Event
		if json.Unmarshal(scanner.Bytes(), &event) != nil || event.At.Before(since) || event.Code != "control_request_failed" {
			continue
		}
		if event.Fields["operation"] == "machine_control" && (event.Fields["http_status"] == "401" || event.Fields["cause"] == "permission_denied") {
			count++
		}
	}
	return count
}

// The one wording pb doctor and pb status use for a machine whose credential the server refused: no process renews
// it any more (enrollment.RenewalRefused), so it stays signed out until it signs in again.
const (
	machineSignInSummary  = "This machine needs to sign in again: the Paperboat server no longer accepts its credentials (it was removed or they were revoked), and Paperboat has stopped retrying."
	machineSignInRecovery = "Run `pb pair` with a new enrollment token to sign this machine in again."
)

// machineSignInNotice is the line pb status prints for such a machine, or "" when its credential is not refused.
func machineSignInNotice(ctx context.Context) string {
	if !doctorDependenciesOf(ctx).renewalRefused() {
		return ""
	}
	return machineSignInSummary + " " + machineSignInRecovery
}
