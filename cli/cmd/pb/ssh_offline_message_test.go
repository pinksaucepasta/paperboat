package main

import (
	"strings"
	"testing"
)

func TestOfflineMachineErrorNamesTheMachineAndTheStart(t *testing.T) {
	err := offlineMachineError("box")
	if !strings.Contains(err.Error(), "box is offline") || !strings.Contains(err.Error(), "`pb service start`") {
		t.Fatalf("message %q", err)
	}
}
