//go:build darwin || linux

package hostruntimecmd

import (
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// The root step keeps the machine's recorded server unless the caller chose one: only a --server is marked
// selected; the configured server (the build default included) is sent unselected.
func TestInstallServiceMarksOnlyAGivenServerAsSelected(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	length, sum, err := installsource.Digest(executable)
	if err != nil {
		t.Fatal(err)
	}
	source := installsource.Source{Version: "test", Platform: runtime.GOOS, Architecture: runtime.GOARCH, Distribution: installsource.Custom, SHA256: sum, Length: length}
	t.Setenv(config.EnvConfigPath, "")
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	path, err := config.DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"server_url":"https://configured.example"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	umask := syscall.Umask(0o022) // installServiceAsRoot sets it
	t.Cleanup(func() { syscall.Umask(umask) })
	previousRoot := runningAsRoot
	runningAsRoot = func() bool { return true }
	t.Cleanup(func() { runningAsRoot = previousRoot })
	recorder := &covHostCmdInstallRecorder{}
	covHostCmdSwapInstallSeams(t, recorder)
	for _, test := range []struct {
		given, want string
		selected    bool
	}{{"", "https://configured.example", false}, {"https://chosen.example", "https://chosen.example", true}} {
		if _, err := installService(t.Context(), executable, source, test.given); err != nil {
			t.Fatalf("--server %q: %v", test.given, err)
		}
		if got := recorder.request; got.ControlURL != test.want || got.ServerSelected != test.selected {
			t.Fatalf("--server %q: request server %q selected %t, want %q %t", test.given, got.ControlURL, got.ServerSelected, test.want, test.selected)
		}
	}
}
