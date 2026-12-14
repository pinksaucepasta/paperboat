package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
)

// A service child's failure keeps its cause in its own log (its stderr), beside the public message: on Windows
// 2026-12-14 the host child printed only "hostd initialization failed", and the diagnostics store that held the cause
// could not be written. pb install keeps its cause too. Commands a person runs keep causes out of their output, which
// may carry private paths and payloads.
func TestFailureCauseIsKeptForServiceChildrenAndInstall(t *testing.T) {
	leaf := errors.New(`open C:\ProgramData\Paperboat\user\runtime\agent\token: Access is denied.`)
	hostd := fmt.Errorf("the host child's hostd failed: %w", hostruntimecmd.StillFinishingFailure("hostd initialization failed", leaf))
	if cause, _ := failureCause(commandOperational, "daemon", true, hostd); !strings.Contains(cause, "Access is denied.") {
		t.Fatalf("host child cause = %q, want its leaf", cause)
	}
	if cause, _ := failureCause(commandOperational, "install", false, hostd); !strings.Contains(cause, "Access is denied.") {
		t.Fatalf("install cause = %q, want its leaf", cause)
	}
	unexpected := fmt.Errorf("publishing the sessions descriptor failed: %w", errors.New("session owner identity or custody is invalid"))
	if cause, _ := failureCause(commandUnexpected, "daemon", true, unexpected); !strings.Contains(cause, "custody is invalid") {
		t.Fatalf("service child's unexpected failure cause = %q, want its text", cause)
	}
	for _, kind := range []commandFailureKind{commandOperational, commandUnexpected} {
		if cause, _ := failureCause(kind, "doctor", false, hostd); cause != "" {
			t.Fatalf("a person's command printed its private cause %q", cause)
		}
	}
	child := &cobra.Command{Use: "__host"}
	parent := &cobra.Command{Use: "daemon"}
	root := &cobra.Command{Use: "pb"}
	root.AddCommand(parent)
	parent.AddCommand(child)
	if !internalCommand(child) || internalCommand(parent) {
		t.Fatal("internalCommand must name `pb daemon __host`, not `pb daemon`")
	}
}
