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

// `pb update --from` whose new hostd fails the update gate reports a failure (ok:false) with the not-ready reason,
// never an ok result (a test Mac 12-01 printed ok:true with the machine unreachable).
func TestUpdateFromGateFailureIsNotOK(t *testing.T) {
	ctx := withUpdateDependencies(t.Context(), func(deps *updateDependencies) {
		deps.install = func(context.Context, string, installsource.Source, string, bool, string, string) (string, error) {
			return "", hostinstall.UpdateNotReady(errors.New("the new version's hostd did not keep running"))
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
	err := installStagedUpdateSource(command, ctx, bundle, false)
	if err == nil || output.Len() != 0 {
		t.Fatalf("err=%v output=%q", err, output.String())
	}
	encoded := classifyCLIJSONFailure(err, classifyCommandFailure(err))
	var notReady *hostinstall.UpdateNotReadyError
	if encoded.Code == "" || !errors.As(err, &notReady) || encoded.StateChanged {
		t.Fatalf("code = %q state_changed=%v err=%v", encoded.Code, encoded.StateChanged, err)
	}
}

// Update status names a stopped host service even when the daemon reports ready.
func TestUpdateStatusNamesStoppedHostService(t *testing.T) {
	result := updateStatusResult{RuntimeState: "ready", HostService: "not_running"}
	command := &cobra.Command{Use: "status"}
	command.Flags().Bool("json", false, "")
	var output bytes.Buffer
	command.SetOut(&output)
	if err := writeUpdateStatusResult(command, result); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Host service: not running") {
		t.Fatalf("status = %q", output.String())
	}
}
