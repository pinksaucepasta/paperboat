package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
)

// Every command's failure keeps its cause beside the public message, not only pb install's: on Windows 2026-12-14
// the host child printed only "hostd initialization failed", and the diagnostics store that held the cause could not
// be written.
func TestFailureCauseIsKeptForEveryCommand(t *testing.T) {
	leaf := errors.New(`open C:\ProgramData\Paperboat\user\runtime\agent\token: Access is denied.`)
	hostd := fmt.Errorf("the host child's hostd failed: %w", hostruntimecmd.StillFinishingFailure("hostd initialization failed", leaf))
	if cause, _ := failureCause(commandOperational, hostd); !strings.Contains(cause, "Access is denied.") {
		t.Fatalf("host runtime cause = %q, want its leaf", cause)
	}
	unexpected := fmt.Errorf("publishing the sessions descriptor failed: %w", errors.New("session owner identity or custody is invalid"))
	if cause, _ := failureCause(commandUnexpected, unexpected); !strings.Contains(cause, "custody is invalid") {
		t.Fatalf("unexpected failure cause = %q, want its text", cause)
	}
	if cause, _ := failureCause(commandOperational, errors.New("machine not found")); cause != "" {
		t.Fatalf("an operational message that is its own cause got a cause line %q", cause)
	}
}
