//go:build windows

package hostruntimecmd

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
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

// With no --server and no readable install record, pb install's server comes from the configuration; when that cannot
// be read either, the install says so instead of only "needs the server address".
func TestWindowsInstallNamesAnUnreadableConfiguration(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	length, sum, err := installsource.Digest(executable)
	if err != nil {
		t.Fatal(err)
	}
	source := installsource.Source{Version: "test", Platform: "windows", Architecture: runtime.GOARCH, Distribution: installsource.Custom, SHA256: sum, Length: length}
	t.Setenv(config.EnvConfigPath, "")
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	path, err := config.DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	read, elevated := windowsReadInstall, windowsProcessElevated
	t.Cleanup(func() { windowsReadInstall, windowsProcessElevated = read, elevated })
	windowsReadInstall = func() (statedir.Install, error) { return statedir.Install{}, errors.New("access is denied") }
	windowsProcessElevated = func() bool { return true }
	_, err = installWindows(t.Context(), executable, source, "")
	if err == nil || !strings.Contains(err.Error(), "config file is invalid") || strings.Contains(err.Error(), "needs the server address") {
		t.Fatalf("install with an unreadable configuration: %v", err)
	}
}
