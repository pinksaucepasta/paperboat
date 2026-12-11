//go:build windows

package hostruntimecmd

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// A pb install without --server keeps the server the machine was paired with: install.json is the only place that
// records it, and the configuration always has the build's default, which used to win (2026-11-13 on macOS, the
// same order on Windows) and moved a self-hosted machine to the default server.
func TestInheritedInstallServerPrefersTheRecordedServer(t *testing.T) {
	t.Setenv(config.EnvConfigPath, "")
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	read, server := windowsReadInstall, buildinfo.DefaultServerURL
	t.Cleanup(func() { windowsReadInstall, buildinfo.DefaultServerURL = read, server })
	buildinfo.DefaultServerURL = "https://default.example"
	windowsReadInstall = func() (statedir.Install, error) {
		return statedir.Install{ControlURL: "https://self-hosted.example"}, nil
	}
	if got, known := InheritedInstallServer(); !known || got != "https://self-hosted.example" || recordedServer() != got {
		t.Fatalf("installed machine: server %q known %t recorded %q", got, known, recordedServer())
	}
	windowsReadInstall = func() (statedir.Install, error) { return statedir.Install{}, statedir.ErrNotInstalled }
	if got, known := InheritedInstallServer(); !known || got != "https://default.example" || recordedServer() != "" {
		t.Fatalf("fresh computer: server %q known %t recorded %q", got, known, recordedServer())
	}
}
