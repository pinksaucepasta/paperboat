package main

import (
	"strings"
	"testing"
)

func TestSSHOfflineMachineErrorNamesTheMachineAndTheStart(t *testing.T) {
	err := sshOfflineMachineError("box")
	if !strings.Contains(err.Error(), "box is offline") || !strings.Contains(err.Error(), "`pb service start`") {
		t.Fatalf("message %q", err)
	}
}
