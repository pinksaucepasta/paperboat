package main

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

func TestSetupCommandFailuresAreCaptured(t *testing.T) {
	for _, operation := range []string{"login", "pair", "setup", "install", "update"} {
		for _, kind := range []commandFailureKind{commandOperational, commandDeadline, commandRejected} {
			if !capturesSetupFailure(kind, operation, nil) {
				t.Fatalf("%s kind %d not captured", operation, kind)
			}
		}
	}
	if capturesSetupFailure(commandRejected, "status", nil) || capturesSetupFailure(commandUsage, "login", nil) {
		t.Fatal("non-setup or usage failures must keep the observe-only path")
	}
}

// 2026.12.01.1 macOS rerun: the generic line named no step. A setup failure now names it.
func TestGenericSetupFailureNamesTheStepAndCause(t *testing.T) {
	generic := "Paperboat could not finish the command. Check the current state before retrying; run `pb doctor` if this continues."
	got := withGenericCause(generic, errorreport.Fault{Operation: "login", Stage: "service_readiness", Cause: "connection_refused"})
	want := "Paperboat could not finish the command: pb login failed at service readiness (connection refused). Check the current state before retrying; run `pb doctor` if this continues."
	if got != want {
		t.Fatalf("got %q", got)
	}
	if withGenericCause(generic, errorreport.Fault{}) != generic || withGenericCause("Other message.", errorreport.Fault{Operation: "login"}) != "Other message." {
		t.Fatal("only a setup failure's generic line changes")
	}
}
