//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/spf13/cobra"
)

// `pb update --from` whose install fails the update gate reports a failure (ok:false) with the not-ready reason and
// writes no result. A regression guard for the CLI side: main already classifies this error; the gate itself is
// covered by TestUnixInstallGateRefusesStoppedCandidateHostd and the live broken-candidate check.
func TestUpdateFromGateFailureIsNotOK(t *testing.T) {
	ctx := withUpdateDependencies(t.Context(), func(deps *updateDependencies) {
		deps.install = func(context.Context, string, installsource.Source, string, bool, string, string) (string, error) {
			// What the privileged step's exit 79 becomes in the CLI (the gate failed and the previous version is back).
			return "", &hostinstall.UpdateNotReadyError{Step: "hostd"}
		}
	})
	bundle := filepath.Join(t.TempDir(), "release.pb-update")
	if err := os.WriteFile(bundle, []byte("bundle"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := &cobra.Command{Use: "update"}
	command.Flags().Bool("json", true, "")
	var output bytes.Buffer
	command.SetOut(&output)
	// force skips the open-connections refusal, which would answer before the install runs.
	err := installStagedUpdateSource(command, ctx, bundle, true)
	if err == nil || output.Len() != 0 {
		t.Fatalf("err=%v output=%q", err, output.String())
	}
	encoded := classifyCLIJSONFailure(err, classifyCommandFailure(err))
	if encoded.Code == "" || encoded.Code == "operation_failed" || !errors.Is(err, hostinstall.ErrUpdateNotReady) || encoded.StateChanged == true {
		t.Fatalf("code = %q state_changed=%v err=%v", encoded.Code, encoded.StateChanged, err)
	}
}

// Update status names a stopped or unchecked host service even when the daemon reports ready.
func TestUpdateStatusNamesStoppedHostService(t *testing.T) {
	for state, want := range map[string]string{"not_running": "Host service: not running", "unknown": "Host service: unknown"} {
		result := updateStatusResult{RuntimeState: "ready", HostService: state}
		command := &cobra.Command{Use: "status"}
		command.Flags().Bool("json", false, "")
		var output bytes.Buffer
		command.SetOut(&output)
		if err := writeUpdateStatusResult(command, result); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(output.String(), want) {
			t.Fatalf("%s: status = %q", state, output.String())
		}
	}
}
