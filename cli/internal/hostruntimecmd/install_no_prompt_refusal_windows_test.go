//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// A standard user in a session that cannot show the UAC prompt (SSH, a scheduled task) is refused at once with what
// to do, instead of a re-run through UAC that waits for an answer nobody can give. Pairing takes the same path.
func TestInstallWithoutAnApprovalPromptRefusesWithTheAuthoredMessage(t *testing.T) {
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	elevated, prompt, requireAdmin, readInstall := windowsProcessElevated, windowsPromptAvailable, windowsRequireAdmin, windowsReadInstall
	t.Cleanup(func() {
		windowsProcessElevated, windowsPromptAvailable, windowsRequireAdmin, windowsReadInstall = elevated, prompt, requireAdmin, readInstall
	})
	windowsProcessElevated = func() bool { return false }
	windowsPromptAvailable = func() bool { return false }
	windowsReadInstall = func() (statedir.Install, error) { return statedir.Install{}, statedir.ErrNotInstalled }
	windowsRequireAdmin = func(context.Context) error {
		t.Fatal("asked for a UAC prompt that cannot appear")
		return nil
	}
	executable, source, err := installsource.Current()
	if err != nil {
		t.Fatal(err)
	}
	_, installErr := InstallRunningBinary(t.Context(), executable, source, "")
	pairErr := runWindowsPairInstall(t.Context(), windowsPairRequest{ServerURL: "https://api.example.test", Token: "pbe_token"}, io.Discard, io.Discard)
	for command, err := range map[string]error{"`pb install`": installErr, "`pb pair`": pairErr} {
		var failure *CommandFailure
		if err == nil || !errors.As(err, &failure) {
			t.Fatalf("%s: want an authored refusal, got %v", command, err)
		}
		for _, phrase := range []string{"administrator", command} {
			if !strings.Contains(failure.Error(), phrase) {
				t.Fatalf("refusal %q lacks %q", failure.Error(), phrase)
			}
		}
	}
}
