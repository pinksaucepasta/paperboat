package main

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// Without a home folder the send screen cannot search it: the files here are still offered, and the failure is reported.
func TestHomeFileIndexConfigurationFailureIsObserved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", "")
	} else {
		t.Setenv("HOME", "")
	}
	const reference = "support_01234567-89ab-4def-8123-456789abcdef"
	faults := make(chan errorreport.Fault, 1)
	restore := errorreport.InstallFaultObserver(func(_ context.Context, fault errorreport.Fault) {
		faults <- fault
	})
	defer restore()
	script := &menuScript{t: t}
	command := script.command(supportref.WithContext(t.Context(), reference))
	if err := actionHomeSendToMachine(command, api.UserMachine{ID: "m_1", Alias: "studio"}); !errors.Is(err, selector.ErrCanceled) || len(script.menus) != 1 {
		t.Fatalf("err = %v over %v, want the files here still offered", err, script.titles)
	}
	select {
	case fault := <-faults:
		if fault.Component != "paperboat-cli" || fault.Operation != "send" || fault.Stage != "command" || fault.Code != "command_failed" || fault.SupportReference != reference {
			t.Fatalf("file-index setup failure lost its diagnostic ownership: %+v", fault)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("file-index setup failure was silently discarded")
	}
}
