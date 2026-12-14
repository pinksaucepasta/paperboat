//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// An unelevated pb install or pb pair asks for administrator rights only through adminclient's escalation, which
// refuses at once where no approval prompt can appear (TestInstallWithoutAnApprovalPromptRefusesWithTheAuthoredMessage
// in adminclient), and installs nothing itself.
func TestWindowsInstallAndPairEscalateThroughAdminclient(t *testing.T) {
	t.Setenv(localtestroot.EnvName, t.TempDir())
	elevated, requireAdmin, readInstall, installService := windowsProcessElevated, windowsRequireAdmin, windowsReadInstall, windowsInstallService
	t.Cleanup(func() {
		windowsProcessElevated, windowsRequireAdmin, windowsReadInstall, windowsInstallService = elevated, requireAdmin, readInstall, installService
	})
	windowsProcessElevated = func() bool { return false }
	windowsReadInstall = func() (statedir.Install, error) { return statedir.Install{}, statedir.ErrNotInstalled }
	windowsInstallService = func(context.Context, hostinstall.InstallRequest) error {
		t.Fatal("installed without administrator rights")
		return nil
	}
	refused := errors.New("refused by adminclient")
	asked := 0
	windowsRequireAdmin = func(context.Context) error { asked++; return refused }
	executable, source, err := installsource.Current()
	if err != nil {
		t.Fatal(err)
	}
	_, installErr := InstallRunningBinary(t.Context(), executable, source, "")
	pairErr := runWindowsPairInstall(t.Context(), windowsPairRequest{ServerURL: "https://api.example.test", Token: "pbe_token"}, io.Discard, io.Discard)
	if !errors.Is(installErr, refused) || !errors.Is(pairErr, refused) || asked != 2 {
		t.Fatalf("install=%v pair=%v escalations=%d", installErr, pairErr, asked)
	}
}
