package main

import (
	"errors"
	"strings"
	"testing"
)

// A failing `pb access machine` names the step, its cause and the next action.
func TestAccessMachineFailureNamesTheStepAndCause(t *testing.T) {
	err := errors.Join(&accessMachineStepError{step: "opening authorized access to laptop port 22", action: "Run `pb doctor` and retry.", cause: errors.New("native private grant refused: native_private_unavailable")}, nil)
	failure := classifyCommandFailure(err)
	message := commandFailureMessage(err, failure)
	for _, want := range []string{"opening authorized access to laptop port 22", "native_private_unavailable", "pb doctor"} {
		if !strings.Contains(message, want) {
			t.Fatalf("message %q lacks %q", message, want)
		}
	}
	if strings.Contains(message, "could not finish the command") {
		t.Fatalf("the generic message hid the cause: %q", message)
	}
}
